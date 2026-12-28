package cron

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/job"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// 使用独立数据库往返五份迁移，业务连接仅使用非所有者角色。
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
	name := "cron_" + strings.ToLower(rand.Text())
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
	for _, cmd := range []string{"up", "down", "down", "down", "down", "down", "up"} {
		check(t, db.Migrate(ctx, u.String(), cmd))
	}
	root, err := sql.Open("pgx", u.String())
	check(t, err)
	t.Cleanup(func() { root.Close() })
	_, err = root.Exec("GRANT USAGE ON SCHEMA public TO " + role + "; GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA public TO " + role + "; INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','A'),(2,'b','B'),(3,'c','C')")
	check(t, err)
	q.Set("role", role)
	u.RawQuery = q.Encode()
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: u.String(), EnableRLS: true, MaxOpenConnections: 4, MaxIdleConnections: 4}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	t.Cleanup(func() { d.Close() })
	var limited bool
	check(t, d.WithPrimary(ctx).Raw(`SELECT NOT rolsuper AND NOT rolbypassrls AND relowner <> r.oid AND relforcerowsecurity FROM pg_roles r,pg_class WHERE rolname=current_user AND relname='sys_cron_jobs'`).Row().Scan(&limited))
	if !limited {
		t.Fatal("测试连接未启用租户隔离")
	}
	return d, root
}

// TestSchedule 验证时区、表达式、参数与白名单。
func TestSchedule(t *testing.T) {
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	next, err := nextRun("0 2 * * *", "", now)
	check(t, err)
	if !next.Equal(now.Add(18 * time.Hour)) {
		t.Fatal(next)
	}
	for _, pair := range [][2]string{{"0 0 0 * * *", "UTC"}, {"0 0 31 2 *", "UTC"}, {"@daily", "invalid"}, {"TZ=UTC", "UTC"}} {
		if _, err := nextRun(pair[0], pair[1], now); err == nil {
			t.Fatal(pair)
		}
	}
	for _, v := range []string{"null", "1", "[]", "{"} {
		if _, err := validatePayload(sweep, []byte(v)); err == nil {
			t.Fatal(v)
		}
	}
	for _, v := range []string{`{"requestedBy":"1"}`, `{"status":9}`, `{"unknown":true}`} {
		if _, err := validatePayload(job.JobKindExportUsersCSV, []byte(v)); err == nil {
			t.Fatalf("应拒绝非法导出参数: %s", v)
		}
	}
	if _, err := validatePayload(job.JobKindExportUsersCSV, []byte(`{"keyword":"alice","status":1}`)); err != nil {
		t.Fatal(err)
	}
	cat := DefaultCatalog()
	fn := func(context.Context, json.RawMessage) error { panic("测试异常") }
	if cat.RegisterPlatformHandler(job.JobKindExportUsersCSV, fn) == nil {
		t.Fatal("允许跨范围注册")
	}
	check(t, cat.RegisterPlatformHandler(sweep, fn))
	if NewScheduler(nil, cat, nil, 0).invoke(t.Context(), CronJobItem{Kind: sweep}) == nil {
		t.Fatal("未捕获异常")
	}
}

// TestCronPostgres 验证两套引擎、事务级隔离、并发领取与原子入队。
func TestCronPostgres(t *testing.T) {
	d, root := database(t)
	ctx := t.Context()
	ids, err := idgen.NewStatic(123)
	check(t, err)
	defer ids.Close(ctx)
	cat := DefaultCatalog()
	var calls atomic.Int32
	check(t, cat.RegisterPlatformHandler(sweep, func(ctx context.Context, p json.RawMessage) error {
		calls.Add(1)
		// 在独立连接上立即上锁，确认调度器已提交。
		return platformTx(ctx, d, func(tx *gorm.DB) error {
			return tx.Exec("SELECT id FROM sys_cron_jobs WHERE last_status='running' FOR UPDATE NOWAIT").Error
		})
	}))
	scheduler := NewScheduler(d, cat, nil, 0)
	check(t, platformTx(ctx, d, func(tx *gorm.DB) error {
		for _, id := range []uint64{90, 91} {
			if err := EnsureDefaultPlatformCron(ctx, tx, id); err != nil {
				return err
			}
		}
		return tx.Exec("UPDATE sys_cron_jobs SET enabled=false").Error
	}))
	for i, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			r := httpapi.NewRegistry()
			for _, access := range []httpapi.AccessLevel{httpapi.AccessPlatformAdmin, httpapi.AccessTenantAdmin} {
				r.AccessMiddleware[access] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
			}
			check(t, Register(r, d, ids, cat))
			_, err := r.OpenAPI31(httpapi.OpenAPIInfo{})
			check(t, err)
			build, err := httpapi.SelectEngine(engine)
			check(t, err)
			h, err := build(r.Routes())
			check(t, err)
			api := func(tid uint64, method, path, body string, status int, out any) {
				t.Helper()
				base := "/api/v1/cron-jobs"
				if tid == 0 {
					base = "/api/v1/platform/cron-jobs"
				}
				req := httptest.NewRequestWithContext(db.WithTenant(ctx, tid), method, base+path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != status {
					t.Fatalf("%s %s %d %s", method, path, w.Code, w.Body)
				}
				if out != nil {
					var res struct{ Data json.RawMessage }
					check(t, json.Unmarshal(w.Body.Bytes(), &res))
					check(t, json.Unmarshal(res.Data, out))
				}
			}
			var a, b, p CronJobItem
			for tid, row := range map[uint64]*CronJobItem{0: &p, 1: &a, 2: &b} {
				var specs []HandlerSpec
				api(tid, "GET", "/handlers", "", 200, &specs)
				kind := job.JobKindExportUsersCSV
				if tid == 0 {
					kind = sweep
				}
				if len(specs) != 1 || specs[0].Kind != kind {
					t.Fatal(specs)
				}
				api(tid, "POST", "", fmt.Sprintf(`{"name":"测试","kind":%q,"code":"test","cronExpr":"@daily"}`, kind), 200, row)
				if row.ID == 0 || !row.Enabled || row.Timezone != defaultZone {
					t.Fatal(row)
				}
			}
			api(1, "POST", "", `{"name":"测试","kind":"file.sweep_pending","code":"bad","cronExpr":"@daily"}`, 400, nil)
			path := func(row CronJobItem) string { return fmt.Sprintf("/%d", row.ID) }
			api(1, "PATCH", path(b), `{"enabled":false}`, 404, nil)
			api(1, "DELETE", path(p), "", 404, nil)
			api(0, "DELETE", path(a), "", 404, nil)
			api(1, "PATCH", path(a), `{"payload":[]}`, 400, nil)
			api(1, "PATCH", path(a), `{"name":"新版","timezone":"UTC","cronExpr":"*/5 * * * *","payload":{"status":1}}`, 200, &a)
			var page system.Page[CronJobItem]
			api(1, "GET", "?enabled=true&keyword=新版&kind=export.users_csv", "", 200, &page)
			if page.Total != 1 || page.Items[0].Timezone != "UTC" {
				t.Fatal(page)
			}
			// 原生查询不经过回调，直接检验数据库策略。
			count := func(tx *gorm.DB, want int) {
				t.Helper()
				var n int
				check(t, tx.Raw("SELECT count(*) FROM sys_cron_jobs").Row().Scan(&n))
				if n != want {
					t.Fatalf("可见行数 %d，期望 %d", n, want)
				}
			}
			check(t, d.WithTx(db.WithTenant(ctx, 1), func(tx *gorm.DB) error {
				count(tx, 1)
				q := tx.Exec("UPDATE sys_cron_jobs SET enabled=false WHERE id IN (?,?)", b.ID, p.ID)
				if q.RowsAffected != 0 {
					t.Fatal("跨域修改")
				}
				return q.Error
			}))
			check(t, platformTx(ctx, d, func(tx *gorm.DB) error { count(tx, 2); return nil }))
			count(d.WithPrimary(ctx), 0)
			api(1, "POST", path(a)+"/run", "", 200, &a)
			if a.LastJobID == nil || a.LastStatus != "enqueued" {
				t.Fatal(a)
			}
			api(0, "PATCH", path(p), `{"enabled":false}`, 200, &p)
			api(0, "POST", path(p)+"/run", "", 200, &p)
			if !p.TriggerNow || p.Enabled {
				t.Fatal(p)
			}
			_, err = root.Exec("UPDATE sys_cron_jobs SET next_run_at=to_timestamp(100) WHERE id=$1", a.ID)
			check(t, err)
			lock, err := root.Begin()
			check(t, err)
			defer lock.Rollback()
			_, err = lock.Exec("SELECT id FROM sys_cron_jobs WHERE id IN ($1,$2) FOR UPDATE", a.ID, p.ID)
			check(t, err)
			bounded, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			check(t, scheduler.tick(bounded))
			if int(calls.Load()) != 3*i {
				t.Fatal("未跳过锁定任务")
			}
			check(t, lock.Rollback())
			check(t, scheduler.tick(ctx))
			check(t, scheduler.tick(ctx))
			var ok bool
			check(t, root.QueryRow("SELECT last_status='succeeded' AND NOT trigger_now AND NOT enabled FROM sys_cron_jobs WHERE id=$1", p.ID).Scan(&ok))
			if !ok || int(calls.Load()) != 3*i+1 {
				t.Fatal("平台手动触发异常")
			}
			check(t, root.QueryRow(`SELECT c.xmin=j.xmin AND j.xmin=e.xmin AND c.next_run_at>now() AND c.last_status='enqueued' AND j.idem_key=$2
 FROM sys_cron_jobs c JOIN sys_async_jobs j ON c.last_job_id=j.id AND c.tenant_id=j.tenant_id
 JOIN sys_outbox_events e ON e.headers->>'X-Job-ID'=j.id::text WHERE c.id=$1`, a.ID, fmt.Sprintf("cron:%d:100", a.ID)).Scan(&ok))
			if !ok {
				t.Fatal("租户调度未原子入队")
			}
			// 启用后多个副本并发扫描同一到期行，只能执行一次。
			_, err = root.Exec("UPDATE sys_cron_jobs SET enabled=true,next_run_at=to_timestamp(100) WHERE id=$1", p.ID)
			check(t, err)
			done := make(chan error, 2)
			for range 2 {
				go func() { done <- scheduler.tick(ctx) }()
			}
			check(t, <-done)
			check(t, <-done)
			check(t, root.QueryRow("SELECT last_status='succeeded' AND next_run_at>now() FROM sys_cron_jobs WHERE id=$1", p.ID).Scan(&ok))
			if !ok || int(calls.Load()) != 3*i+2 {
				t.Fatal("平台定时领取重复或未推进")
			}
			// 租户导出任务参数严禁透传伪造的 requestedBy 等非白名单字段。
			api(1, "POST", "", `{"code":"bad_owner","name":"伪造","kind":"export.users_csv","cronExpr":"0 2 * * *","payload":{"requestedBy":"99999"}}`, 400, nil)
			// 平台任务运行中再次手动触发必须返回 409，避免新触发在本次执行结束时被清零丢失。
			_, err = root.Exec("UPDATE sys_cron_jobs SET last_status='running',trigger_now=false,updated_at=now() WHERE id=$1", p.ID)
			check(t, err)
			api(0, "POST", path(p)+"/run", "", 409, nil)
			// 模拟暂停中的平台任务领取后进程崩溃（last_status=running 且租约过期），应自动回收并补跑 trigger_now。
			_, err = root.Exec("UPDATE sys_cron_jobs SET enabled=false,trigger_now=true,last_status='running',updated_at=now()-interval '10 minutes' WHERE id=$1", p.ID)
			check(t, err)
			check(t, scheduler.tick(ctx))
			check(t, root.QueryRow("SELECT last_status='succeeded' AND NOT trigger_now AND NOT enabled FROM sys_cron_jobs WHERE id=$1", p.ID).Scan(&ok))
			if !ok || int(calls.Load()) != 3*i+3 {
				t.Fatal("崩溃遗留的暂停任务未自动回收补跑")
			}
			for tid, row := range map[uint64]CronJobItem{0: p, 1: a, 2: b} {
				api(tid, "DELETE", path(row), "", 204, nil)
			}
		})
	}
}
