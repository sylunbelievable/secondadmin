package menu

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

// TestMenuType 校验创建及编辑共用的类型边界。
func TestMenuType(t *testing.T) {
	for _, kind := range []int16{-1, 0, 1, 2, 3, 4} {
		m := menuRecord{Name: "菜单", Code: "a", Status: 1}
		err := m.apply(menuChanges{Type: &kind})
		if kind >= 1 && kind <= 3 {
			if err != nil {
				t.Fatal(err)
			}
		} else if err == nil || apperr.From(err).HTTPStatus != 400 {
			t.Fatal(kind, err)
		}
	}
}

// TestMenuTree 验证隐藏菜单及按钮参与权限树，禁用项仍被排除。
func TestMenuTree(t *testing.T) {
	dsn := os.Getenv("MENU_TEST_DSN")
	if dsn == "" {
		t.Skip("需要 MENU_TEST_DSN 指向临时库")
	}
	ctx := t.Context()
	if err := db.Migrate(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, EnableRLS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	ids, err := idgen.NewStatic(108)
	if err != nil {
		t.Fatal(err)
	}
	defer ids.Close(ctx)
	tid, button, off := ids.Next(), ids.Next(), ids.Next()
	_, err = d.PrimarySQLDB().Exec(fmt.Sprintf(`INSERT INTO sys_tenants(id,code,name) VALUES(%[1]d,'%[1]d','A');
 INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(%[1]d,%[1]d,'a','');
 INSERT INTO sys_roles(id,tenant_id,code,name) VALUES(%[1]d,%[1]d,'r','R');
 INSERT INTO sys_user_roles(tenant_id,user_id,role_id) VALUES(%[1]d,%[1]d,%[1]d);
 INSERT INTO sys_menus(id,parent_id,code,name,type,visible,status,permission) VALUES
 (%[1]d,NULL,'%[1]d','隐藏',2,false,1,''),(%[2]d,%[1]d,'%[2]d','按钮',3,false,1,'user:add'),(%[3]d,%[1]d,'%[3]d','禁用',3,false,2,'');
 INSERT INTO sys_role_menus(tenant_id,role_id,menu_id) VALUES(%[1]d,%[1]d,%[1]d),(%[1]d,%[1]d,%[2]d),(%[1]d,%[1]d,%[3]d)`, tid, button, off))
	if err != nil {
		t.Fatal(err)
	}
	ctx = logger.WithUserID(db.WithTenant(ctx, tid), tid)
	for _, engine := range []string{"gin", "iris14"} {
		reg := httpapi.NewRegistry()
		for _, access := range []httpapi.AccessLevel{httpapi.AccessAccount, httpapi.AccessPlatformAdmin, httpapi.AccessTenantAdmin} {
			reg.AccessMiddleware[access] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
		}
		if err := Register(reg, d, ids); err != nil {
			t.Fatal(err)
		}
		build, err := httpapi.SelectEngine(engine)
		if err != nil {
			t.Fatal(err)
		}
		h, err := build(reg.Routes())
		if err != nil {
			t.Fatal(err)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/api/v1/menus/tree", nil))
		var out struct{ Data []menuRecord }
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil || w.Code != 200 {
			t.Fatal(w.Code, w.Body, err)
		}
		roots := out.Data
		if len(roots) != 1 || roots[0].Visible || len(roots[0].Children) != 1 {
			t.Fatal(w.Body)
		}
		if child := roots[0].Children[0]; child.Type != 3 || child.Visible || child.Permission != "user:add" {
			t.Fatal(child)
		}
	}
}
