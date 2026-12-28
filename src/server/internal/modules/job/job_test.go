package job

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func handler(t *testing.T, d *db.DB, engine string) http.Handler {
	r := httpapi.NewRegistry()
	r.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
	check(t, Register(r, d))
	_, err := r.OpenAPI31(httpapi.OpenAPIInfo{})
	check(t, err)
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	h, err := build(r.Routes())
	check(t, err)
	return h
}

func request(t *testing.T, h http.Handler, tid uint64, path string, status int, out any) {
	t.Helper()
	method := "GET"
	if strings.HasSuffix(path, "/replay") {
		method = "POST"
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(db.WithTenant(t.Context(), tid), method, "/api/v1/jobs"+path, nil))
	var body struct {
		Code string
		Data json.RawMessage
	}
	check(t, json.Unmarshal(w.Body.Bytes(), &body))
	if w.Code != status || body.Code != map[int]string{200: "OK", 400: "BAD_REQUEST", 401: "UNAUTHORIZED", 404: "NOT_FOUND", 409: "CONFLICT"}[status] {
		t.Fatalf("%s %s 预期 %d，实际 %d %s", method, path, status, w.Code, w.Body)
	}
	if out != nil {
		check(t, json.Unmarshal(body.Data, out))
	}
}

// TestValidation 检查两种引擎的路由契约和数据库访问前的参数校验。
func TestValidation(t *testing.T) {
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			h := handler(t, nil, engine)
			for _, p := range []string{"/invalid", "/invalid/replay", "?status=other", "?pageSize=101"} {
				request(t, h, 1, p, 400, nil)
			}
			for _, p := range []string{"", "/" + uuid.NewString(), "/" + uuid.NewString() + "/replay"} {
				request(t, h, 0, p, 401, nil)
			}
		})
	}
}

// 仅在随机新建的数据库中迁移，连接池统一切换到无行级安全旁路权限的非所有者角色。
func database(t *testing.T) (*db.DB, *sql.DB) {
	raw := os.Getenv("TEST_PG_ADMIN_DSN")
	if raw == "" {
		t.Skip("需要 TEST_PG_ADMIN_DSN")
	}
	u, err := url.Parse(raw)
	check(t, err)
	admin, err := sql.Open("pgx", raw)
	check(t, err)
	t.Cleanup(func() { admin.Close() })
	name := "jobs_" + strings.ToLower(rand.Text())
	role := name + "_app"
	exec := func(q string) {
		_, err := admin.Exec(q)
		if err != nil {
			t.Error(err)
		}
	}
	_, err = admin.Exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	check(t, err)
	t.Cleanup(func() { exec("DROP ROLE " + role) })
	_, err = admin.Exec("CREATE DATABASE " + name)
	check(t, err)
	t.Cleanup(func() { exec("DROP DATABASE " + name) })
	u.Path = "/" + name
	q := u.Query()
	q.Del("database")
	q.Del("dbname")
	u.RawQuery = q.Encode()
	ctx := t.Context()
	check(t, db.Migrate(ctx, u.String(), "up"))
	root, err := sql.Open("pgx", u.String())
	check(t, err)
	t.Cleanup(func() { root.Close() })
	_, err = root.Exec("GRANT USAGE ON SCHEMA public TO " + role + "; GRANT SELECT,INSERT,UPDATE ON sys_notifications,sys_async_jobs,sys_outbox_events,sys_users,sys_files,sys_tenants,sys_inbox_events TO " + role + "; INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','A'),(2,'b','B'),(3,'c','C')")
	check(t, err)
	q.Set("role", role)
	u.RawQuery = q.Encode()
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: u.String(), EnableRLS: true, MaxOpenConnections: 1, MaxIdleConnections: 1}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	t.Cleanup(func() { d.Close() })
	var limited bool
	check(t, d.WithPrimary(ctx).Raw(`SELECT NOT rolsuper AND NOT rolbypassrls AND relowner <> r.oid AND relforcerowsecurity FROM pg_roles r,pg_class WHERE rolname=current_user AND relname='sys_async_jobs'`).Row().Scan(&limited))
	if !limited {
		t.Fatal("测试连接未启用租户隔离")
	}
	return d, root
}

// TestJobsPostgres 验证租户隔离、分页、重放状态机和事务发件箱。
func TestJobsPostgres(t *testing.T) {
	d, root := database(t)
	for i, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			h := handler(t, d, engine)
			tid := uint64(i + 1)
			ctx := db.WithTenant(t.Context(), tid)
			ids := map[string]string{}
			for i, status := range []string{"pending", "running", "succeeded", "failed", "dead_letter"} {
				id := uuid.NewString()
				ids[status] = id
				kind := "export"
				if status == "running" {
					kind = "notify"
				}
				_, err := root.Exec(`INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status,payload,last_error,created_at) VALUES($1,$2,$3,$4,$5,'{"n":1}', $6,to_timestamp($7))`, id, tid, kind, "biz#replay:"+status, status, "reason-"+status, i)
				check(t, err)
			}
			list := func(tenant uint64, path string, total int64, n int) system.Page[JobItem] {
				t.Helper()
				var page system.Page[JobItem]
				request(t, h, tenant, path, 200, &page)
				if page.Total != total || len(page.Items) != n {
					t.Fatalf("%s %+v", path, page)
				}
				return page
			}
			page := list(tid, "", 5, 5)
			if page.Page != 1 || page.PageSize != 20 || page.Items[0].ID != ids["dead_letter"] {
				t.Fatal(page)
			}
			list(tid, "?kind=export", 4, 4)
			list(tid, "?keyword=REASON-failed", 1, 1)
			list(tid, "?keyword=biz", 5, 5)
			list(tid, "?status=running&kind=export", 0, 0)
			list(tid, "?status=running", 1, 1)
			if list(tid, "?page=2&pageSize=2", 5, 2).Items[0].ID != ids["succeeded"] {
				t.Fatal("分页排序错误")
			}
			list(3, "", 0, 0)
			for _, suffix := range []string{"", "/replay"} {
				request(t, h, 3, "/"+ids["failed"]+suffix, 404, nil)
				request(t, h, tid, "/"+uuid.NewString()+suffix, 404, nil)
			}
			for _, status := range []string{"pending", "running", "succeeded"} {
				request(t, h, tid, "/"+ids[status]+"/replay", 409, nil)
			}
			list(tid, "", 5, 5)
			for _, status := range []string{"failed", "dead_letter"} {
				src := ids[status]
				var orig JobItem
				request(t, h, tid, "/"+src, 200, &orig)
				if orig.ID != src || orig.Status != status || orig.TenantID != tid || orig.ReplayOf != nil || orig.CreatedAt.IsZero() {
					t.Fatal(orig)
				}
				for round := 0; round < 2; round++ {
					var item JobItem
					request(t, h, tid, "/"+src+"/replay", 200, &item)
					check(t, uuid.Validate(item.ID))
					if item.ID == src || item.ReplayOf == nil || *item.ReplayOf != src || item.Status != "pending" || item.TenantID != tid || item.IdemKey != orig.IdemKey+"#replay:"+item.ID[:8] || string(item.Payload) != string(orig.Payload) {
						t.Fatal(item)
					}
					// 创建事务编号相同，证明任务行和消息在同一次提交中落库。
					var count int
					check(t, root.QueryRow(`SELECT count(*) FROM sys_outbox_events e JOIN sys_async_jobs j ON e.xmin=j.xmin AND e.tenant_id=j.tenant_id AND e.payload=j.payload
 WHERE j.id=$1 AND j.replay_of=$2 AND j.status='pending' AND e.subject='jobs.ready.export' AND e.id<>j.id
 AND e.headers->>'X-Job-ID'=j.id::text AND e.headers->>'X-Replay-Of'=j.replay_of::text
 AND e.headers->>'X-Idem-Key'=$3 AND e.headers->>'Nats-Msg-Id'=e.id::text AND e.headers->>'X-Tenant-ID'=j.tenant_id::text`, item.ID, src, orig.IdemKey).Scan(&count))
					if count != 1 {
						t.Fatal("发件箱事件不匹配", item)
					}
					request(t, h, tid, "/"+src+"/replay", 409, nil)
					if round == 1 {
						_, err := root.Exec(`INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status,replay_of)
 VALUES(gen_random_uuid(),$1,'export',$2,'pending',$3)`, tid, uuid.NewString(), src)
						var pg *pgconn.PgError
						if !errors.As(err, &pg) || pg.Code != "23505" || pg.ConstraintName != "uq_sys_async_jobs_active_replay" {
							t.Fatal("重复重放未触发唯一约束", err)
						}

						for _, state := range []string{"running", "succeeded"} {
							_, err := root.Exec("UPDATE sys_async_jobs SET status=$1 WHERE id=$2", state, item.ID)
							check(t, err)
							request(t, h, tid, "/"+src+"/replay", 409, nil)
						}
					}
					if round == 0 {
						src = item.ID
						_, err := root.Exec("UPDATE sys_async_jobs SET status='dead_letter' WHERE id=$1", src)
						check(t, err)
					}
				}
			}
			testEnqueue(t, ctx, d, root, tid)
			jobID := uuid.MustParse(ids["succeeded"])
			if err := SetResult(ctx, d, 3, jobID, struct{}{}); !errors.Is(err, db.ErrTenantMismatch) {
				t.Fatal("未拒绝租户不匹配", err)
			}
			check(t, SetResult(ctx, d, tid, jobID, map[string]int{"count": 42}))
			var completed JobItem
			request(t, h, tid, "/"+jobID.String(), 200, &completed)
			var result map[string]int
			check(t, json.Unmarshal(completed.Result, &result))
			if result["count"] != 42 {
				t.Fatal("未返回任务结果")
			}
		})
	}
}

func testEnqueue(t *testing.T, ctx context.Context, d *db.DB, root *sql.DB, tid uint64) {
	rollback := errors.New("模拟业务回滚")
	err := d.WithTx(ctx, func(tx *gorm.DB) error {
		if _, err := EnqueueJob(ctx, tx, 3, "export", "foreign", nil); !errors.Is(err, db.ErrTenantMismatch) {
			t.Fatal(err)
		}
		item, err := EnqueueJob(ctx, tx, tid, "export", "atomic", map[string]int{"value": 42})
		if err != nil {
			return err
		}
		if item.IdemKey != "atomic" || item.ReplayOf != nil || item.Status != "pending" {
			t.Fatal(item)
		}
		var n int
		if err := tx.Raw("SELECT count(*) FROM sys_outbox_events WHERE headers->>'X-Job-ID' = ?", item.ID).Row().Scan(&n); err != nil {
			return err
		}
		if n != 1 {
			t.Fatal("缺少发件箱事件")
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var count int
	check(t, root.QueryRow("SELECT (SELECT count(*) FROM sys_async_jobs WHERE idem_key='atomic')+(SELECT count(*) FROM sys_outbox_events WHERE headers->>'X-Idem-Key'='atomic')").Scan(&count))
	if count != 0 {
		t.Fatal("任务或发件箱未回滚")
	}
}

// TestSafeCell 验证公式前缀转义，普通文本保持原样。
func TestSafeCell(t *testing.T) {
	for _, v := range []string{"=1", "+1", "-1", "@函数", "\t1", "\r1", "\n1"} {
		if safeCell(v) != "'"+v {
			t.Fatal(v)
		}
	}
	if safeCell("名称") != "名称" || safeCell("") != "" {
		t.Fatal("普通文本被修改")
	}
}

type trackedStorage struct {
	storage.Provider
	removed chan storage.Ref
}

func (p trackedStorage) Delete(ctx context.Context, ref storage.Ref) error {
	if err := p.Provider.Delete(ctx, ref); err != nil {
		return err
	}
	p.removed <- ref
	return nil
}

// TestExportUsers 验证真实消息投递、文件写入与提交后丢失确认时的重复消费。
func TestExportUsers(t *testing.T) {
	addr, endpoint := os.Getenv("TEST_FILE_NATS"), os.Getenv("TEST_FILE_ENDPOINT")
	if addr == "" || endpoint == "" {
		t.Skip("需要独立的 TEST_FILE_NATS 和 TEST_FILE_ENDPOINT")
	}
	d, root := database(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := config.Storage{Endpoint: endpoint, Region: "us-east-1", Bucket: "job-export", UsePathStyle: true, AccessKey: "minioadmin", SecretKey: "minioadmin"}
	provider, err := storage.NewS3Provider(cfg)
	check(t, err)
	check(t, provider.EnsureBucket(ctx))
	tracked := trackedStorage{provider, make(chan storage.Ref, 10)}
	ids, err := idgen.NewStatic(125)
	check(t, err)
	defer ids.Close(ctx)
	n := config.NATS{URL: addr, StreamReplicas: 1, StreamMaxAge: time.Hour, AckWait: 5 * time.Second, MaxDeliver: 3, OutboxBatchSize: 64, OutboxPollInterval: 25 * time.Millisecond, OutboxLeaseTTL: 5 * time.Second}
	client, err := queue.Connect(ctx, n, nil)
	check(t, err)
	check(t, client.EnsureTopology(ctx))
	w := queue.NewWorker(client, d.WithPrimary(ctx))
	check(t, RegisterExportUsersHandler(w, d, ids, tracked, cfg))
	relay := queue.NewOutboxRelay(d.WithPrimary(ctx), client, n, nil)
	done := make(chan error, 2)
	go func() { done <- w.Run(ctx) }()
	go func() { done <- relay.Run(ctx) }()
	defer func() { cancel(); check(t, errors.Join(<-done, <-done, client.Drain())) }()
	_, err = root.Exec(`INSERT INTO sys_users(id,tenant_id,username,display_name,password_hash,phone,status)
 VALUES(1,1,'=one','@测试','x','+100',1),(2,2,'=two','@测试','x','+100',1),(3,1,'other','','x','',1),(4,1,'=off','测试','x','',2)`)
	check(t, err)
	for i, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			tid := uint64(i + 1)
			h := handler(t, d, engine)
			req := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, auth.Principal{UserID: tid, TenantID: tid}), "POST", "/api/v1/jobs/exports/users", strings.NewReader(`{"keyword":"测试","status":1}`))
			req.Header.Set("Content-Type", "application/json")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != 200 {
				t.Fatal(rec.Code, rec.Body)
			}
			var response struct{ Data JobItem }
			check(t, json.Unmarshal(rec.Body.Bytes(), &response))
			item := response.Data
			var payload ExportUsersPayload
			check(t, json.Unmarshal(item.Payload, &payload))
			if item.Kind != JobKindExportUsersCSV || payload.RequestedBy != tid {
				t.Fatal(item)
			}
			await := func() ExportUsersResult {
				t.Helper()
				var status string
				var raw []byte
				for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
					check(t, root.QueryRow("SELECT status,result FROM sys_async_jobs WHERE id=$1", item.ID).Scan(&status, &raw))
					if status == "succeeded" {
						var result ExportUsersResult
						check(t, json.Unmarshal(raw, &result))
						return result
					}
					if status == "dead_letter" {
						break
					}
				}
				t.Fatalf("导出未成功 %s %s", status, raw)
				return ExportUsersResult{}
			}
			result := await()
			if result.RowCount != 1 || result.FileID == 0 {
				t.Fatal(result)
			}
			var key, sum string
			// 队列确认会再次更新任务行，改用文件行的事务编号验证原子提交。
			var notices int
			check(t, root.QueryRow(`SELECT count(*) FROM sys_notifications n
 JOIN sys_files f ON f.tenant_id=n.tenant_id AND f.owner_id=n.user_id AND f.xmin=n.xmin
 JOIN sys_async_jobs j ON j.tenant_id=n.tenant_id AND j.id::text=n.biz_id AND j.result=n.meta
 WHERE f.id=$1 AND n.user_id=$2 AND n.biz_id=$3 AND n.category='system' AND n.biz_type=$4
 AND n.title='用户 CSV 导出已完成' AND n.dedup_key='export-done:'||n.biz_id
 AND n.action_url='/system/jobs?keyword='||n.biz_id`, result.FileID, tid, item.ID, JobKindExportUsersCSV).Scan(&notices))
			if notices != 1 {
				t.Fatal("导出完成通知未与文件原子提交")
			}
			check(t, root.QueryRow(`SELECT object_key,checksum_sha256 FROM sys_files WHERE id=$1 AND tenant_id=$2 AND owner_id=$2 AND status='ready' AND mime_type='text/csv' AND actual_size=$3`, result.FileID, tid, result.SizeBytes).Scan(&key, &sum))
			ref := storage.Ref{Bucket: provider.Bucket(), Key: key}
			defer provider.Delete(ctx, ref)
			body, err := provider.Get(ctx, ref)
			check(t, err)
			data, err := io.ReadAll(body)
			check(t, err)
			check(t, body.Close())
			if !strings.HasPrefix(string(data), "\xef\xbb\xbfID,用户名,显示名称,邮箱,电话,状态,创建时间\n") || !strings.Contains(string(data), []string{"'=one", "'=two"}[i]+",'@测试,,'+100,1,") || fmt.Sprintf("%x", sha256.Sum256(data)) != sum || int64(len(data)) != result.SizeBytes {
				t.Fatal(string(data))
			}
			// 模拟业务提交后、队列写入成功状态前崩溃，强制再次运行处理器；前置收件箱检查应直接跳过 S3 重复上传。
			_, err = root.Exec("UPDATE sys_async_jobs SET status='running' WHERE id=$1", item.ID)
			check(t, err)
			check(t, client.Publish(ctx, queue.Envelope{Subject: "jobs.ready." + exportSubject, TenantID: &tid, Headers: map[string]string{queue.HeaderJobID: item.ID, queue.HeaderIdemKey: item.IdemKey}, Payload: item.Payload}))
			if await() != result {
				t.Fatal("重复投递覆盖结果")
			}
			select {
			case removed := <-tracked.removed:
				t.Fatalf("重复投递应在前置收件箱去重阶段直接跳过上传，不应触发对象删除: %+v", removed)
			case <-time.After(150 * time.Millisecond):
			}
			if _, err := provider.Head(ctx, ref); err != nil {
				t.Fatal("原正式导出文件被误删", err)
			}
			var ok bool
			check(t, root.QueryRow(`SELECT (quota->>'usedStorageBytes')::bigint=$1 AND (SELECT count(*) FROM sys_files WHERE tenant_id=$2)=1 AND (SELECT count(*) FROM sys_inbox_events WHERE tenant_id=$2)=1 FROM sys_tenants WHERE id=$2`, result.SizeBytes, tid).Scan(&ok))
			if !ok {
				t.Fatal("重复扣费或文件重复")
			}
		})
	}
	// 定时任务没有发起人，忽略已停用用户并选取编号最小的活跃用户。
	_, err = root.Exec(`INSERT INTO sys_users(id,tenant_id,username,password_hash,status) VALUES(5,3,'停用','x',2),(6,3,'活跃','x',1),(7,3,'其他','x',1)`)
	check(t, err)
	scheduled := func(want string) string {
		t.Helper()
		var item JobItem
		check(t, d.WithTx(db.WithTenant(ctx, 3), func(tx *gorm.DB) error {
			var e error
			item, e = EnqueueJob(tx.Statement.Context, tx, 3, JobKindExportUsersCSV, uuid.NewString(), json.RawMessage("{}"))
			return e
		}))
		for until := time.Now().Add(8 * time.Second); time.Now().Before(until); time.Sleep(25 * time.Millisecond) {
			var status string
			check(t, root.QueryRow("SELECT status FROM sys_async_jobs WHERE id=$1", item.ID).Scan(&status))
			if status == want {
				return item.ID
			}
			if status == "succeeded" || status == "dead_letter" {
				t.Fatalf("预期 %s，实际 %s", want, status)
			}
		}
		t.Fatal("等待任务超时")
		return ""
	}
	scheduled("succeeded")
	var key string
	var exportedJobID string
	check(t, root.QueryRow("SELECT object_key FROM sys_files WHERE tenant_id=3 AND owner_id=6").Scan(&key))
	check(t, root.QueryRow("SELECT id FROM sys_async_jobs WHERE tenant_id=3 AND status='succeeded' ORDER BY created_at DESC LIMIT 1").Scan(&exportedJobID))
	defer provider.Delete(ctx, storage.Ref{Bucket: provider.Bucket(), Key: key})

	// 核对主库对账会等待原事务释放任务行锁后再判断文件是否存在，绝不会因读副本延迟或竞态误删已提交文件。
	holder, err := root.BeginTx(ctx, nil)
	check(t, err)
	var locked string
	check(t, holder.QueryRow("SELECT status FROM sys_async_jobs WHERE id=$1 FOR UPDATE", exportedJobID).Scan(&locked))
	reconcileDone := make(chan bool, 1)
	go func() {
		committed, rerr := reconcileExportCommit(ctx, d, 3, uuid.MustParse(exportedJobID), key)
		if rerr != nil {
			t.Errorf("reconcileExportCommit 失败: %v", rerr)
		}
		reconcileDone <- committed
	}()
	select {
	case <-reconcileDone:
		t.Fatal("主库对账未等待任务行锁释放")
	case <-time.After(80 * time.Millisecond):
	}
	check(t, holder.Commit())
	if !<-reconcileDone {
		t.Fatal("已提交文件被主库对账误判为未提交")
	}
	if committed, rerr := reconcileExportCommit(ctx, d, 3, uuid.MustParse(exportedJobID), "tenants/3/exports/missing.csv"); rerr != nil || committed {
		t.Fatalf("未落库对象对账结果异常: committed=%v err=%v", committed, rerr)
	}

	// 超过导出行数上限时必须显式进入死信报错，禁止静默截断。
	origMax := maxExportRows
	maxExportRows = 2
	overflowID := scheduled("dead_letter")
	maxExportRows = origMax
	var overflowErr string
	check(t, root.QueryRow("SELECT last_error FROM sys_async_jobs WHERE id=$1", overflowID).Scan(&overflowErr))
	if !strings.Contains(overflowErr, "导出行数超过上限") {
		t.Fatalf("超出导出上限未返回明确错误: %q", overflowErr)
	}

	_, err = root.Exec(`UPDATE sys_tenants SET quota=jsonb_set(quota,'{maxStorageBytes}','1') WHERE id=3`)
	check(t, err)
	failed := scheduled("dead_letter")
	var alerts int
	check(t, root.QueryRow(`SELECT count(*) FROM sys_notifications WHERE tenant_id=3 AND user_id=6 AND category='alert' AND biz_id IN ($1,$2)`, overflowID, failed).Scan(&alerts))
	if alerts != 2 {
		t.Fatal("缺少导出失败通知")
	}
	select {
	case ref := <-tracked.removed:
		if _, err := provider.Head(ctx, ref); !errors.Is(err, storage.ErrNotFound) {
			t.Fatal("超额对象未清理", err)
		}
	case <-time.After(time.Second):
		t.Fatal("超额未补偿")
	}
	var rolledBack bool
	check(t, root.QueryRow(`SELECT NOT EXISTS(SELECT 1 FROM sys_inbox_events WHERE event_id=$1)
 AND (SELECT count(*) FROM sys_files WHERE tenant_id=3)=1
 AND (quota->>'usedStorageBytes')::bigint=(SELECT actual_size FROM sys_files WHERE tenant_id=3) FROM sys_tenants WHERE id=3`, failed).Scan(&rolledBack))
	if !rolledBack {
		t.Fatal("超额事务未回滚")
	}
}
