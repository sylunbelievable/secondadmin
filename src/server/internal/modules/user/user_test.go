package user

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func TestImpersonationDeniedBeforePasswordValidation(t *testing.T) {
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{TenantID: 1, UserID: 2, IsImpersonation: true})
	err := (service{}).reset(ctx, reset{})
	if err == nil || apperr.From(err).HTTPStatus != http.StatusForbidden || apperr.From(err).Message != "代理会话禁止重置用户密码" {
		t.Fatal(err)
	}
}

// TestUserDepartments 验证部门筛选、用户归属变更和跨租户引用限制。
func TestUserDepartments(t *testing.T) {
	dsn := os.Getenv("USER_TEST_DSN")
	if dsn == "" {
		t.Skip("需要 USER_TEST_DSN 指向独立临时库")
	}
	ctx := t.Context()
	check := func(t *testing.T, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(t, db.Migrate(ctx, dsn, "up"))
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, EnableRLS: true, MaxIdleConnections: 2})
	check(t, err)
	defer d.Close()
	ids, err := idgen.NewStatic(102)
	check(t, err)
	defer ids.Close(ctx)
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			tid, other, root, child, leaf, hidden := ids.Next(), ids.Next(), ids.Next(), ids.Next(), ids.Next(), ids.Next()
			sql := d.WithPrimary(ctx)
			for _, id := range []uint64{tid, other} {
				check(t, sql.Exec("INSERT INTO sys_tenants(id,code,name) VALUES(?,?,'测试')", id, fmt.Sprint(id)).Error)
			}
			check(t, sql.Exec(`INSERT INTO sys_departments(id,tenant_id,parent_id,ancestors,code,name) VALUES
(?,?,NULL,'0','a','总部'),(?,?,?,?, 'b','分部'),(?,?,?,?,'c','小组'),(?,?,NULL,'0','a','其他')`,
				root, tid, child, tid, root, fmt.Sprint("0/", root), leaf, tid, child, fmt.Sprintf("0/%d/%d", root, child), hidden, other).Error)
			reg := httpapi.NewRegistry()
			reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
			check(t, Register(reg, d, ids, nil))
			build, err := httpapi.SelectEngine(engine)
			check(t, err)
			h, err := build(reg.Routes())
			call := func(want int, method, path, body string) string {
				t.Helper()
				req := httptest.NewRequestWithContext(db.WithTenant(ctx, tid), method, "/api/v1/users"+path, strings.NewReader(body))
				req.Header.Set("Content-Type", "application/json")
				w := httptest.NewRecorder()
				h.ServeHTTP(w, req)
				if w.Code != want {
					t.Fatalf("%s %s 返回 %d %s", method, path, w.Code, w.Body)
				}
				return w.Body.String()
			}
			var out struct{ Data userRecord }
			check(t, json.Unmarshal([]byte(call(200, "POST", "", fmt.Sprintf(`{"username":"alice","password":"password","deptId":"%d"}`, leaf))), &out))
			if out.Data.DeptName != "小组" {
				t.Fatal(out)
			}
			path := fmt.Sprint("/", out.Data.ID)
			// 未注入解锁能力时不可虚报成功，旧版撤销接口仍可重置密码。
			call(503, "POST", path+"/unlock", "")
			call(204, "POST", path+"/reset-password", `{"password":"password"}`)
			list := func(id uint64, extra string, want int) {
				t.Helper()
				var page struct {
					Data struct {
						Total int
						Items []userRecord
					}
				}
				check(t, json.Unmarshal([]byte(call(200, "GET", fmt.Sprint("?deptId=", id, extra), "")), &page))
				if page.Data.Total != want || len(page.Data.Items) != want {
					t.Fatalf("部门筛选错误 %+v", page)
				}
			}
			list(root, "", 1)
			list(root, "&includeSubDepts=true", 1)
			list(child, "&includeSubDepts=true", 1)
			list(root, "&includeSubDepts=false", 0)
			list(leaf, "&includeSubDepts=false", 1)
			list(hidden, "", 0)
			list(ids.Next(), "&includeSubDepts=false", 0)
			call(400, "PATCH", path, fmt.Sprintf(`{"deptId":"%d"}`, hidden))
			call(400, "PATCH", path, `{"deptId":"0"}`)
			call(200, "PATCH", path, fmt.Sprintf(`{"deptId":"%d"}`, root))
			list(root, "&includeSubDepts=false", 1)
			check(t, json.Unmarshal([]byte(call(200, "GET", path, "")), &out))
			if out.Data.DeptName != "总部" {
				t.Fatal(out)
			}
			call(200, "PATCH", path, `{"deptId":""}`)
			list(root, "", 0)
			check(t, json.Unmarshal([]byte(call(200, "GET", path, "")), &out))
			if out.Data.DeptID != nil || out.Data.DeptName != "" {
				t.Fatal(out)
			}
		})
	}
}
