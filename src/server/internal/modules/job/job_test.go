package job

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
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
	_, err = root.Exec("GRANT USAGE ON SCHEMA public TO " + role + "; GRANT SELECT,INSERT,UPDATE ON sys_async_jobs,sys_outbox_events TO " + role + "; INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','A'),(2,'b','B'),(3,'c','C')")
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
