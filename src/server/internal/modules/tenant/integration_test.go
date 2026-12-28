package tenant

import (
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func TestPatchQuota(t *testing.T) {
	raw := os.Getenv("TEST_PG_ADMIN_DSN")
	if raw == "" {
		t.Skip("需要 TEST_PG_ADMIN_DSN")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	admin, err := sql.Open("pgx", raw)
	check(err)
	defer admin.Close()
	name := "tenant_" + strings.ToLower(rand.Text())
	_, err = admin.Exec("CREATE DATABASE " + name)
	check(err)
	defer func() {
		if _, err := admin.Exec("DROP DATABASE " + name); err != nil {
			t.Error(err)
		}
	}()
	u, err := url.Parse(raw)
	check(err)
	u.Path = "/" + name
	q := u.Query()
	q.Del("database")
	q.Del("dbname")
	u.RawQuery = q.Encode()
	ctx := auth.WithPrincipal(t.Context(), auth.Principal{UserID: 1, IsPlatformAdmin: true})
	check(db.Migrate(ctx, u.String(), "up"))
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: u.String()})
	check(err)
	defer d.Close()
	_, err = d.PrimarySQLDB().Exec(`INSERT INTO sys_platform_admins(id,username,password_hash) VALUES(1,'admin','');
 INSERT INTO sys_tenants(id,code,name,quota) VALUES(1,'a','A','{"usedStorageBytes":123,"maxUsers":5}')`)
	check(err)
	ids, err := idgen.NewStatic(112)
	check(err)
	defer ids.Close(ctx)
	r := httpapi.NewRegistry()
	r.AccessMiddleware[httpapi.AccessPlatformAdmin] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
	check(NewService(d, ids, nil).RegisterRoutes(r))
	build, err := httpapi.SelectEngine(config.EngineGin)
	check(err)
	h, err := build(r.Routes())
	check(err)
	for _, body := range []string{`{"quota":{"maxStorageBytes":2048}}`, `{"quota":{"usedStorageBytes":0}}`, `{"quota":{"usedStorageBytes":null}}`, `{"quota":{}}`} {
		res := httptest.NewRecorder()
		h.ServeHTTP(res, httptest.NewRequestWithContext(ctx, "PATCH", "/api/v1/platform/tenants/1", strings.NewReader(body)))
		if res.Code != 200 {
			t.Fatal(res.Code, res.Body)
		}
		var valid bool
		check(d.PrimarySQLDB().QueryRow(`SELECT quota='{"usedStorageBytes":123,"maxUsers":5,"maxStorageBytes":2048}'::jsonb FROM sys_tenants WHERE id=1`).Scan(&valid))
		if !valid {
			t.Fatal(body, res.Body)
		}
	}
	t.Run("非所有者初始化和用户选择", func(t *testing.T) {
		role := "picker_" + strings.ToLower(rand.Text())
		_, err := d.PrimarySQLDB().Exec("CREATE ROLE " + role + " NOLOGIN NOBYPASSRLS")
		if err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := d.PrimarySQLDB().Exec("DROP OWNED BY " + role + "; DROP ROLE " + role); err != nil {
				t.Error(err)
			}
		}()
		_, err = d.PrimarySQLDB().Exec("GRANT USAGE ON SCHEMA public TO " + role + "; GRANT SELECT, INSERT, UPDATE ON ALL TABLES IN SCHEMA public TO " + role + `;
 INSERT INTO sys_menus(id,code,name,status) VALUES(1,'on','显示',1),(2,'off','禁用',2);
 INSERT INTO sys_apis(id,code,method,path,status) VALUES(1,'on','GET','/a',1),(2,'off','GET','/b',2);
 INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(1,1,'alice','')`)
		if err != nil {
			t.Fatal(err)
		}
		q.Set("role", role)
		u.RawQuery = q.Encode()
		scoped, err := db.OpenDatabase(ctx, config.Database{WriteDSN: u.String(), EnableRLS: true}, db.WithTenantTables(db.TenantTableNames()))
		if err != nil {
			t.Fatal(err)
		}
		defer scoped.Close()
		svc := NewService(scoped, ids, nil)
		created, err := svc.create(ctx, createTenantInput{Code: "picker", Name: "用户选择", AdminUsername: "alice", AdminPassword: "testpassword"})
		if err != nil {
			t.Fatal(err)
		}
		for range 2 {
			if err := OnboardTenant(ctx, scoped, ids, created.ID); err != nil {
				t.Fatal(err)
			}
		}
		var valid bool
		err = d.PrimarySQLDB().QueryRow(`SELECT policy_version=3 AND
 (SELECT count(*)=1 AND min(menu_id)=1 FROM sys_role_menus WHERE tenant_id=$1) AND
 (SELECT count(*)=1 AND min(api_id)=1 FROM sys_role_apis WHERE tenant_id=$1)
 FROM sys_tenants WHERE id=$1`, created.ID).Scan(&valid)
		if err != nil || !valid {
			t.Fatal("重复初始化授权错误", err)
		}
		_, err = d.PrimarySQLDB().Exec("INSERT INTO sys_users(id,tenant_id,username,password_hash,status) VALUES(2,$1,'alice2','',2),(3,$1,'bob','',1)", created.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, engine := range []string{"gin", "iris14"} {
			registry := httpapi.NewRegistry()
			registry.AccessMiddleware[httpapi.AccessPlatformAdmin] = r.AccessMiddleware[httpapi.AccessPlatformAdmin]
			if err := svc.RegisterRoutes(registry); err != nil {
				t.Fatal(err)
			}
			build, err := httpapi.SelectEngine(engine)
			if err != nil {
				t.Fatal(err)
			}
			handler, err := build(registry.Routes())
			if err != nil {
				t.Fatal(err)
			}
			for _, id := range []uint64{created.ID, 999} {
				res := httptest.NewRecorder()
				handler.ServeHTTP(res, httptest.NewRequestWithContext(ctx, "GET", fmt.Sprintf("/api/v1/platform/tenants/%d/users?keyword=ALICE&pageSize=1", id), nil))
				if id == 999 {
					if res.Code != 404 {
						t.Fatal(res.Code, res.Body)
					}
					continue
				}
				var out struct {
					Data struct {
						Items []TenantUserItem
						Total int
					}
				}
				if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil || res.Code != 200 || out.Data.Total != 1 || len(out.Data.Items) != 1 || out.Data.Items[0].ID == 1 || out.Data.Items[0].Username != "alice" {
					t.Fatal(res.Code, res.Body, err)
				}
			}
		}
	})
}
