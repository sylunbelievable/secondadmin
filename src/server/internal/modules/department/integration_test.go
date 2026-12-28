package department

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/user"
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

// TestDepartmentTree 用独立迁移库创建无旁路权限的非表所有者，验证两个引擎。
func TestDepartmentTree(t *testing.T) {
	dsn := os.Getenv("DEPT_TEST_DSN")
	if dsn == "" {
		t.Skip("需要 DEPT_TEST_DSN 指向独立临时库")
	}
	ctx := t.Context()
	check(t, db.Migrate(ctx, dsn, "up"))
	admin, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, MaxIdleConnections: 2})
	check(t, err)
	defer admin.Close()
	ids, err := idgen.NewStatic(101)
	check(t, err)
	defer ids.Close(ctx)
	sql := admin.WithPrimary(ctx)
	role := fmt.Sprintf("dept_test_%d", ids.Next())
	check(t, sql.Exec("CREATE ROLE "+role+" NOLOGIN NOBYPASSRLS").Error)
	defer func() {
		check(t, sql.Exec("DROP OWNED BY "+role).Error)
		check(t, sql.Exec("DROP ROLE "+role).Error)
	}()
	check(t, sql.Exec("GRANT SELECT,INSERT,UPDATE,DELETE ON sys_departments,sys_users,sys_user_roles TO "+role).Error)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn + sep + "role=" + role, MaxIdleConnections: 3, EnableRLS: true}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	defer d.Close()
	var enforced bool
	check(t, d.WithPrimary(ctx).Raw("SELECT relforcerowsecurity AND row_security_active(oid) AND relowner<>current_user::regrole FROM pg_class WHERE oid='sys_departments'::regclass").Row().Scan(&enforced))
	if !enforced {
		t.Fatal("未启用部门行级安全")
	}
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			tid, other, uid, foreign := ids.Next(), ids.Next(), ids.Next(), ids.Next()
			for id, u := range map[uint64]uint64{tid: uid, other: foreign} {
				check(t, sql.Exec("INSERT INTO sys_tenants(id,code,name) VALUES(?,?,'测试')", id, fmt.Sprint(id)).Error)
				check(t, sql.Exec("INSERT INTO sys_users(id,tenant_id,username,display_name,password_hash) VALUES(?,?,'test','负责人','')", u, id).Error)
			}
			reg := httpapi.NewRegistry()
			reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
			check(t, Register(reg, d, ids))
			check(t, user.Register(reg, d, ids, nil))
			build, err := httpapi.SelectEngine(engine)
			check(t, err)
			h, err := build(reg.Routes())
			request := func(id uint64, method, path, body string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(db.WithTenant(ctx, id), method, "/api/v1/"+path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("X-Tenant-ID", fmt.Sprint(other))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				return w
			}
			call := func(want int, method, path, body string) string {
				t.Helper()
				w := request(tid, method, path, body)
				if w.Code != want {
					t.Fatalf("%s %s 预期 %d 实际 %d %s", method, path, want, w.Code, w.Body)
				}
				return w.Body.String()
			}
			create := func(id uint64, code, parent string) string {
				t.Helper()
				w := request(id, "POST", "departments", fmt.Sprintf(`{"code":%q,"name":%q,"parentId":%q}`, code, code, parent))
				var out struct{ Data struct{ ID string } }
				check(t, json.Unmarshal(w.Body.Bytes(), &out))
				if out.Data.ID == "" {
					t.Fatal(w.Body.String())
				}
				return out.Data.ID
			}
			a := create(tid, "a", "")
			b := create(tid, "b", a)
			c := create(tid, "c", b)
			root := create(tid, "root", "")
			hidden := create(other, "a", "")
			path := func(id string) string { return "departments/" + id }
			move := func(id string) string { return fmt.Sprintf(`{"parentId":%q}`, id) }
			if !strings.Contains(call(400, "POST", "departments", `{"code":"!","name":"","status":3}`), `"fields"`) {
				t.Fatal("未返回字段错误")
			}
			call(409, "POST", "departments", `{"code":"a","name":"重复"}`)
			call(404, "PATCH", path(hidden), move(""))
			for _, target := range []string{a, c, hidden} {
				call(400, "PATCH", path(a), move(target))
			}
			call(400, "PATCH", path(a), fmt.Sprintf(`{"leaderUserId":"%d"}`, foreign))
			call(409, "DELETE", path(a), "")
			call(200, "PATCH", path(a), fmt.Sprintf(`{"leaderUserId":"%d","parentId":%q,"sort":-1,"status":2}`, uid, root))
			var list struct{ Data []record }
			check(t, json.Unmarshal([]byte(call(200, "GET", "departments?status=0", "")), &list))
			if len(list.Data) != 4 || list.Data[0].LeaderName != "负责人" || list.Data[2].Ancestors != "0/"+root+"/"+a+"/"+b {
				t.Fatalf("部门树错误 %+v", list)
			}
			check(t, json.Unmarshal([]byte(call(200, "GET", "departments?keyword=a&status=2", "")), &list))
			if len(list.Data) != 1 {
				t.Fatal(list)
			}
			call(200, "PATCH", path(a), `{"parentId":"","leaderUserId":""}`)
			call(200, "PATCH", fmt.Sprintf("users/%d", uid), fmt.Sprintf(`{"deptId":%q}`, c))
			call(409, "DELETE", path(c), "")
			check(t, json.Unmarshal([]byte(call(200, "GET", "departments?keyword=c", "")), &list))
			if len(list.Data) != 1 || list.Data[0].UserCount != 1 || list.Data[0].Ancestors != "0/"+a+"/"+b {
				t.Fatal(list)
			}
			call(200, "PATCH", fmt.Sprintf("users/%d", uid), `{"deptId":""}`)
			call(204, "DELETE", path(c), "")
			// 同时发起相反方向的移动，必须且只能有一次成功。
			start := make(chan struct{})
			done := make(chan int, 2)
			for from, to := range map[string]string{a: root, root: a} {
				go func() { <-start; done <- request(tid, "PATCH", path(from), move(to)).Code }()
			}
			close(start)
			x, y := <-done, <-done
			if !(x == 200 && y == 400 || x == 400 && y == 200) {
				t.Fatalf("相向移动结果 %d %d", x, y)
			}
		})
	}
}
