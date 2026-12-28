package system_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/bcrypt"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/api"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/audit"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/dictionary"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/menu"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/user"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

// 测试仅使用一次性空数据库，迁移账号负责建表，业务账号无行级安全旁路权限。
type revocations struct{ calls [][2]uint64 }

// RevokeUserSessions 记录提交后的会话撤销请求。
func (r *revocations) RevokeUserSessions(_ context.Context, tid, id uint64) error {
	r.calls = append(r.calls, [2]uint64{tid, id})
	return nil
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func registry(t *testing.T, d *db.DB, ids *idgen.Generator, rev *revocations) *httpapi.Registry {
	r := httpapi.NewRegistry()
	for _, access := range []httpapi.AccessLevel{httpapi.AccessAccount, httpapi.AccessTenantAdmin, httpapi.AccessPlatformAdmin} {
		r.AccessMiddleware[access] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
	}
	check(t, errors.Join(user.Register(r, d, ids, rev), role.Register(r, d, ids), api.Register(r, d, ids), menu.Register(r, d, ids), dictionary.Register(r, d, ids), audit.Register(r, d)))
	return r
}

// TestRoutes 验证两种引擎的路由、契约和缺少租户时的拒绝行为。
func TestRoutes(t *testing.T) {
	r := registry(t, nil, nil, nil)
	if len(r.Routes()) != 40 {
		t.Fatalf("路由数量 %d", len(r.Routes()))
	}
	_, err := r.OpenAPI31(httpapi.OpenAPIInfo{})
	check(t, err)
	for _, engine := range []string{"gin", "iris14"} {
		build, err := httpapi.SelectEngine(engine)
		check(t, err)
		h, err := build(r.Routes())
		check(t, err)
		for _, p := range []string{"users", "roles", "menus", "menus/tree", "apis", "dictionaries", "audit/login-logs"} {
			w := request(h, t.Context(), "GET", p, "")
			if w.Code != 401 {
				t.Fatalf("%s %s %d", engine, p, w.Code)
			}
		}
	}
}

func request(h http.Handler, ctx context.Context, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, "/api/v1/"+path, strings.NewReader(body)))
	return w
}

// TestSystemPostgres 从真实请求验证租户隔离、事务通知、并发防环及日志排空。
func TestSystemPostgres(t *testing.T) {
	dsn := os.Getenv("SYSTEM_TEST_ADMIN_DSN")
	app := os.Getenv("SYSTEM_TEST_APP_DSN")
	if dsn == "" || app == "" {
		t.Skip("需要独立的临时数据库")
	}
	ctx := t.Context()
	// 仅允许在专用测试库执行迁移和授权。
	if !strings.Contains(dsn, "/system_modules_test?") || !strings.Contains(app, "/system_modules_test?") {
		t.Fatal("需要独立的 system_modules_test 数据库")
	}
	check(t, db.Migrate(ctx, dsn, "up"))
	admin, err := sql.Open("pgx", dsn)
	check(t, err)
	defer admin.Close()
	exec := func(q string) { t.Helper(); _, err := admin.ExecContext(ctx, q); check(t, err) }
	exec(`CREATE ROLE system_test LOGIN PASSWORD 'test';
 GRANT SELECT,INSERT,UPDATE,DELETE ON ALL TABLES IN SCHEMA public TO system_test;
 INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','A'),(2,'b','B');
 INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(10,1,'alice','secret'),(20,2,'bob','secret');
 INSERT INTO sys_roles(id,tenant_id,code,name) VALUES(11,1,'staff','A'),(21,2,'staff','B');
 INSERT INTO sys_dictionaries(id,tenant_id,code,name) VALUES(12,1,'key','A'),(22,2,'key','B');
 INSERT INTO sys_dictionary_items(id,tenant_id,dictionary_id,label,value) VALUES(23,2,22,'foreign','f');
 INSERT INTO sys_menus(id,code,name) VALUES(30,'a','A'),(31,'b','B'),(32,'c','C');
 INSERT INTO sys_apis(id,code,method,path) VALUES(40,'a','GET','/a'),(41,'b','GET','/b');
 INSERT INTO sys_login_logs(id,tenant_id,username,status) VALUES(50,1,'alice',1),(51,2,'bob',1);
 INSERT INTO sys_platform_admins(id,username,password_hash) VALUES(60,'root','secret');
 INSERT INTO sys_platform_audit_logs(id,actor_id,action,target_tenant_id) VALUES(61,60,'update',2)`)
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: app, EnableRLS: true, MaxIdleConnections: 4}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	defer d.Close()
	ids, err := idgen.NewStatic(7)
	check(t, err)
	defer ids.Close(ctx)
	rev := &revocations{}
	engine := os.Getenv("HTTP_ENGINE")
	if engine == "" {
		engine = "gin"
	}
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	h, err := build(registry(t, d, ids, rev).Routes())
	check(t, err)
	a := db.WithTenant(logger.WithUserID(ctx, 10), 1)
	call := func(t *testing.T, method, path, body string, want int, contains ...string) string {
		t.Helper()
		w := request(h, a, method, path, body)
		result := w.Body.String()
		if w.Code != want {
			t.Fatalf("%s %s 期望 %d 实际 %d %s", method, path, want, w.Code, result)
		}
		for _, piece := range contains {
			if !strings.Contains(result, piece) {
				t.Fatalf("%s 缺少 %s %s", path, piece, result)
			}
		}
		return result
	}
	version := func(t *testing.T, want int) {
		t.Helper()
		var v, n, other int
		check(t, admin.QueryRow(`SELECT policy_version,(SELECT count(*) FROM sys_outbox_events WHERE tenant_id=1 AND subject='events.authz.changed' AND (payload->>'policy_version')::bigint BETWEEN 2 AND policy_version),(SELECT policy_version FROM sys_tenants WHERE id=2) FROM sys_tenants WHERE id=1`).Scan(&v, &n, &other))
		if v != want || n != want-1 || other != 1 {
			t.Fatalf("版本 %d 事件 %d 其他租户 %d", v, n, other)
		}
	}
	t.Run("跨租户隔离", func(t *testing.T) {
		for _, path := range []string{"users/20", "roles/21"} {
			call(t, "GET", path, "", 404)
		}
		for _, path := range []string{"users/20", "roles/21", "dictionaries/22", "dictionaries/22/items/23", "dictionaries/12/items/23"} {
			call(t, "PATCH", path, `{"status":2}`, 404)
			call(t, "DELETE", path, "", 404)
		}
		call(t, "GET", "dictionaries/22/items", "", 404)
		call(t, "POST", "dictionaries/22/items", `{"label":"x","value":"x"}`, 404)
		call(t, "GET", "dictionaries/by-code/key/items", "", 200, `"data":[]`)
		call(t, "PUT", "users/20/roles", `{"roleIds":["11"]}`, 404)
		call(t, "PUT", "users/10/roles", `{"roleIds":["11","21"]}`, 400)
		call(t, "PUT", "roles/21/apis", `{"apiIds":["40"]}`, 404)
		call(t, "PUT", "roles/21/menus", `{"menuIds":["30"]}`, 404)
		call(t, "GET", "audit/login-logs?username=bob", "", 200, `"total":0`)
		version(t, 1)
	})
	t.Run("授权事务与回显", func(t *testing.T) {
		call(t, "PUT", "users/10/roles", `{"roleIds":["11"]}`, 204)
		version(t, 2)
		call(t, "PUT", "roles/11/apis", `{"apiIds":["40"]}`, 204)
		version(t, 3)
		call(t, "PUT", "roles/11/menus", `{"menuIds":["32"]}`, 204)
		call(t, "GET", "roles/11/menus", "", 200, `"menuIds":["32"]`)
		call(t, "GET", "roles/11/apis", "", 200, `"apiIds":["40"]`)
		call(t, "GET", "menus/tree", "", 200, `"id":"32"`)
		call(t, "DELETE", "roles/11", "", 409)
		call(t, "DELETE", "platform/apis/40", "", 409)
		call(t, "PATCH", "platform/apis/40", `{"path":"/changed"}`, 200)
		version(t, 4)
		call(t, "PATCH", "roles/11", `{"status":2}`, 200)
		version(t, 5)
		call(t, "GET", "menus/tree", "", 200, `"data":[]`)
		// 强制发件箱写入失败，旧绑定及策略版本必须原样保留。
		exec("REVOKE INSERT ON sys_outbox_events FROM system_test")
		call(t, "PUT", "roles/11/apis", `{"apiIds":["41"]}`, 500)
		call(t, "PUT", "users/10/roles", `{"roleIds":[]}`, 500)
		exec("GRANT INSERT ON sys_outbox_events TO system_test")
		version(t, 5)
		call(t, "GET", "roles/11/apis", "", 200, `"apiIds":["40"]`)
		result := call(t, "GET", "users?page=1&pageSize=5&keyword=ali", "", 200, `"roleIds":["11"]`, `"total":1`)
		if strings.Contains(result, "secret") || strings.Contains(result, "password") {
			t.Fatal(result)
		}
	})

	t.Run("密码与会话", func(t *testing.T) {
		call(t, "DELETE", "users/10", "", 400)
		call(t, "PATCH", "users/10", `{"status":2}`, 200)
		call(t, "POST", "users/10/reset-password", `{"password":"password123"}`, 204)
		if !slices.Equal(rev.calls, [][2]uint64{{1, 10}, {1, 10}}) {
			t.Fatal(rev.calls)
		}
		var hash string
		check(t, admin.QueryRow("SELECT password_hash FROM sys_users WHERE id=10").Scan(&hash))
		check(t, bcrypt.CompareHashAndPassword([]byte(hash), []byte("password123")))
		call(t, "POST", "users", `{"username":"new","password":"test1234","roleIds":["11"]}`, 200, `"roleIds":["11"]`)
		version(t, 6)
	})
	t.Run("菜单并发防环与外键", func(t *testing.T) {
		start := make(chan struct{})
		results := make(chan int, 2)
		for i := range 2 {
			go func() {
				<-start
				results <- request(h, a, "PATCH", fmt.Sprintf("platform/menus/%d", 30+i), fmt.Sprintf(`{"parentId":"%d"}`, 31-i)).Code
			}()
		}
		close(start)
		codes := []int{<-results, <-results}
		slices.Sort(codes)
		if !slices.Equal(codes, []int{200, 400}) {
			t.Fatal(codes)
		}
		var parent string
		check(t, admin.QueryRow("SELECT parent_id FROM sys_menus WHERE parent_id IS NOT NULL").Scan(&parent))
		call(t, "DELETE", "platform/menus/"+parent, "", 409)
		call(t, "DELETE", "platform/menus/32", "", 409)
		call(t, "PATCH", "platform/menus/32", `{"parentId":"32"}`, 400)
	})
	t.Run("字典外键与唯一约束", func(t *testing.T) {
		call(t, "POST", "dictionaries/12/items", `{"label":"A","value":"a"}`, 200)
		call(t, "POST", "dictionaries/12/items", `{"label":"A","value":"a"}`, 409)
		call(t, "DELETE", "dictionaries/12", "", 409)
		call(t, "GET", "dictionaries/by-code/key/items", "", 200, `"label":"A"`)
	})
	t.Run("审计排空与隔离", func(t *testing.T) {
		sink := audit.NewOperationLogSink(d, ids, 32)
		for i := range 20 {
			if !sink.TryWrite(audit.Record{TenantID: uint64(1 + i%2), UserID: 10, ActorPlatformAdminID: 60, Username: "operator", Path: "/users/10", AuditRecord: middleware.AuditRecord{RequestID: fmt.Sprint(i), Method: "PATCH", Route: "/users/{id}", Status: 200, Duration: 17 * time.Millisecond}}) {
				t.Fatal("无法入队")
			}
		}
		check(t, sink.Close())
		if sink.TryWrite(audit.Record{TenantID: 1}) {
			t.Fatal("关闭后仍可写入")
		}
		call(t, "GET", "audit/login-logs?status=1&startTime=2020-01-01T00:00:00Z", "", 200, `"username":"alice"`, `"total":1`)
		call(t, "GET", "audit/operation-logs", "", 200, `"total":10`)
		call(t, "GET", "audit/operation-logs?requestId=19", "", 200, `"total":0`)
		call(t, "GET", "audit/operation-logs?method=PATCH&requestId=18&username=operator&statusCode=200", "", 200, `"total":1`, `"durationMs":17`, `"userId":"10"`, `"actorPlatformAdminId":"60"`, `"path":"/users/10"`)
		call(t, "GET", "platform/audit-logs?action=update&targetTenantId=2", "", 200, `"targetTenantId":"2"`)
	})

	t.Run("目录与租户数据生命周期", func(t *testing.T) {
		create := func(path, body string) string {
			t.Helper()
			var result struct{ Data struct{ ID string } }
			check(t, json.Unmarshal([]byte(call(t, "POST", path, body, 200)), &result))
			if result.Data.ID == "" {
				t.Fatal("缺少编号")
			}
			return path + "/" + result.Data.ID
		}
		menuPath := create("platform/menus", `{"code":"extra","name":"Extra","parentId":"32"}`)
		call(t, "PATCH", menuPath, `{"parentId":null}`, 200, `"parentId":null`)
		call(t, "GET", "platform/menus", "", 200, `"code":"extra"`)
		call(t, "GET", "menus", "", 200, `"code":"extra"`)
		apiPath := create("platform/apis", `{"groupName":"ops","code":"extra","method":"get","path":"/extra"}`)
		call(t, "GET", "platform/apis", "", 200, `"code":"extra"`)
		call(t, "GET", "apis?groupName=ops&keyword=extra", "", 200, `"method":"GET"`)
		rolePath := create("roles", `{"code":"extra","name":"Extra"}`)
		call(t, "GET", rolePath, "", 200, `"code":"extra"`)
		call(t, "GET", "roles?status=1&keyword=Extra", "", 200, `"total":1`)
		userPath := create("users", `{"username":"extra","password":"password123"}`)
		call(t, "GET", userPath, "", 200, `"roleIds":[]`)
		dictionaryPath := create("dictionaries", `{"code":"extra","name":"Extra"}`)
		call(t, "PATCH", dictionaryPath, `{"name":"Edited"}`, 200)
		call(t, "GET", "dictionaries", "", 200, `"name":"Edited"`)
		itemPath := create(dictionaryPath+"/items", `{"label":"Extra","value":"extra"}`)
		call(t, "PATCH", itemPath, `{"sort":3}`, 200)
		call(t, "GET", dictionaryPath+"/items", "", 200, `"sort":3`)
		for _, path := range []string{itemPath, dictionaryPath, menuPath, apiPath, rolePath, userPath} {
			call(t, "DELETE", path, "", 204)
		}
		if len(rev.calls) != 3 || fmt.Sprint("users/", rev.calls[2][1]) != userPath {
			t.Fatal(rev.calls)
		}
	})
}
