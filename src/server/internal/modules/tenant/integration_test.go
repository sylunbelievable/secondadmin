package tenant

import (
	"crypto/rand"
	"database/sql"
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
}
