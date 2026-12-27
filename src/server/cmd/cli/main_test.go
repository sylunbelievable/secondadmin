package main

import (
	"crypto/rand"
	"database/sql"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/stdlib"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
)

func TestUsage(t *testing.T) {
	for _, args := range [][]string{nil, {"migrate"}, {"migrate", "reset"}, {"other", "up"}} {
		if run(t.Context(), args) == nil {
			t.Fatal(args)
		}
	}
}

func TestBootstrapPasswords(t *testing.T) {
	const valid = "test-only-123456"
	for _, env := range []string{"", "staging", "prod", "test", "dev"} {
		t.Setenv("APP_ENV", env)
		t.Setenv("BOOTSTRAP_PLATFORM_PASSWORD", "")
		t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", "")
		if _, err := bootstrapOptionsFromEnv(); (err == nil) != (env == "dev") {
			t.Fatal(env, err)
		}
		if env == "dev" {
			continue
		}
		for _, k := range []string{"BOOTSTRAP_PLATFORM_PASSWORD", "BOOTSTRAP_ADMIN_PASSWORD"} {
			t.Setenv("BOOTSTRAP_PLATFORM_PASSWORD", valid)
			t.Setenv("BOOTSTRAP_ADMIN_PASSWORD", valid)
			if _, err := bootstrapOptionsFromEnv(); err != nil {
				t.Fatal(err)
			}
			for _, weak := range []string{"", "secret", "password", "changeme", " 12345678901 ", " Platform@123456 ", "admin@123456"} {
				t.Setenv(k, weak)
				if _, err := bootstrapOptionsFromEnv(); err == nil {
					t.Fatal(env, k, weak)
				}
			}
		}
	}
}

func TestBootstrapForceRLS(t *testing.T) {
	raw := os.Getenv("TEST_PG_ADMIN_DSN")
	if raw == "" {
		t.Skip("需要 TEST_PG_ADMIN_DSN")
	}
	ctx := t.Context()
	open := func(dsn string) *sql.DB {
		t.Helper()
		cc, _, err := db.CanonicalizeDSN(dsn)
		if err != nil {
			t.Fatal(err)
		}
		return stdlib.OpenDB(*cc)
	}
	admin := open(raw)
	defer admin.Close()
	name := "bootstrap_" + strings.ToLower(rand.Text())
	role := name + "_app"
	ownerDSN := raw + " dbname=" + name
	appDSN := ownerDSN + " role=" + role
	if strings.HasPrefix(raw, "postgres://") || strings.HasPrefix(raw, "postgresql://") {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		u.Path = "/" + name
		u.RawPath = ""
		q := u.Query()
		q.Del("dbname")
		q.Del("database")
		u.RawQuery = q.Encode()
		ownerDSN = u.String()
		q.Set("role", role)
		u.RawQuery = q.Encode()
		appDSN = u.String()
	}
	exec := func(pool *sql.DB, q string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	exec(admin, "CREATE DATABASE "+name+" TEMPLATE template0")
	defer exec(admin, "DROP DATABASE "+name)
	if err := db.Migrate(ctx, ownerDSN, "up"); err != nil {
		t.Fatal(err)
	}
	owner := open(ownerDSN)
	defer owner.Close()
	exec(owner, "CREATE ROLE "+role+" NOLOGIN NOSUPERUSER NOBYPASSRLS")
	defer exec(owner, "DROP OWNED BY "+role+"; DROP ROLE "+role)
	exec(owner, "GRANT SELECT,INSERT,UPDATE ON ALL TABLES IN SCHEMA public TO "+role)
	t.Setenv("APP_ENV", "prod")
	opt := bootstrapOptions{"platform", "test-platform-123", "default", "测试", "admin", "test-admin-123"}
	for range 2 {
		if err := bootstrap(ctx, appDSN, opt); err != nil {
			t.Fatal(err)
		}
	}
	app := open(appDSN)
	defer app.Close()
	var current string
	var count int
	if err := app.QueryRowContext(ctx, "SELECT current_user,count(*) FROM sys_users").Scan(&current, &count); err != nil || current != role || count != 0 {
		t.Fatal(current, count, err)
	}
	exec(owner, "DELETE FROM sys_user_roles")
	if err := bootstrap(ctx, appDSN, opt); err == nil || !strings.Contains(err.Error(), "conflict") {
		t.Fatal(err)
	}
	if err := owner.QueryRowContext(ctx, "SELECT count(*) FROM sys_user_roles").Scan(&count); err != nil || count != 0 {
		t.Fatal(count, err)
	}
}
