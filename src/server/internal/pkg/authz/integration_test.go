package authz

import (
	"context"
	"crypto/rand"
	"errors"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/nats-io/nats.go"
	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"gorm.io/gorm"
)

// 仅在随机创建的独立数据库中建表和清理。
func freshDB(t *testing.T) (*db.DB, string) {
	raw := os.Getenv("TEST_PG_ADMIN_DSN")
	if raw == "" {
		t.Skip("未设置 TEST_PG_ADMIN_DSN")
	}
	cc, _, err := db.CanonicalizeDSN(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cc)
	t.Cleanup(func() { admin.Close() })
	name := "authz_" + strings.ToLower(rand.Text())
	dsn := raw + " dbname=" + name
	if strings.HasPrefix(raw, "postgres://") || strings.HasPrefix(raw, "postgresql://") {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal("连接地址无效")
		}
		u.Path = "/" + name
		u.RawPath = ""
		q := u.Query()
		q.Del("database")
		q.Del("dbname")
		u.RawQuery = q.Encode()
		dsn = u.String()
	}
	target, _, err := db.CanonicalizeDSN(dsn)
	if err != nil || target.Database != name {
		t.Fatal("测试库隔离失败")
	}
	if _, err := admin.ExecContext(t.Context(), "CREATE DATABASE "+name+" TEMPLATE template0"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(ctx, "DROP DATABASE "+name); err != nil {
			t.Error(err)
		}
	})
	d, err := db.OpenDatabase(t.Context(), config.Database{WriteDSN: dsn, MaxOpenConnections: 3}, db.WithRegisterVector(false))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { d.Close() })
	return d, dsn
}

func TestPrimaryDBStore(t *testing.T) {
	d, _ := freshDB(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	pool := d.PrimarySQLDB()
	_, err := pool.ExecContext(ctx, `
 CREATE TABLE sys_tenants(id bigint, status smallint, policy_version bigint);
 CREATE TABLE sys_roles(id bigint, tenant_id bigint, code text, status smallint);
 CREATE TABLE sys_apis(id bigint, method text, path text, status smallint);
 CREATE TABLE sys_user_roles(tenant_id bigint,user_id bigint,role_id bigint);
 CREATE TABLE sys_role_apis(tenant_id bigint,role_id bigint,api_id bigint);
 INSERT INTO sys_tenants VALUES(1,1,1),(2,0,1);
 INSERT INTO sys_roles VALUES(9,1,'active',1),(10,1,'disabled',0),(11,2,'other',1);
 INSERT INTO sys_apis VALUES(1,'GET','/users/:id',1),(2,'POST','/users',0);
 INSERT INTO sys_user_roles VALUES(1,7,9),(1,8,10),(2,7,11),(1,7,11);
 INSERT INTO sys_role_apis VALUES(1,9,1),(1,9,2),(1,10,1),(2,11,1),(1,11,1);`)
	if err != nil {
		t.Fatal(err)
	}
	// 读取版本后由另一连接提交撤权，当前事务仍应读到撤权前的接口。
	changed := false
	err = d.WithPrimary(ctx).Callback().Row().Before("gorm:row").Register("authz:revoke", func(tx *gorm.DB) {
		if changed || !strings.Contains(tx.Statement.SQL.String(), "FROM sys_role_apis") {
			return
		}
		changed = true
		var isolation, readonly string
		if err := tx.Statement.ConnPool.QueryRowContext(ctx, "SELECT current_setting('transaction_isolation'), current_setting('transaction_read_only')").Scan(&isolation, &readonly); err != nil {
			t.Fatal(err)
		}
		reason, _ := db.SystemBypassFromContext(tx.Statement.Context)
		if isolation != "repeatable read" || readonly != "on" || reason != "authz_snapshot" {
			t.Fatal(isolation, readonly, reason)
		}
		if _, err := pool.ExecContext(ctx, "DELETE FROM sys_role_apis WHERE role_id=9; UPDATE sys_tenants SET policy_version=2 WHERE id=1"); err != nil {
			t.Fatal(err)
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	store := PrimaryDBStore{DB: d}
	a := NewAuthorizer(store)
	if err := a.Reload(ctx); err != nil {
		t.Fatal(err)
	}
	old := a.current.Load()
	if !changed || len(old.versions) != 1 || old.versions[1] != 1 {
		t.Fatal("版本快照错误")
	}
	for _, tc := range []struct {
		user, path, method string
		allow              bool
	}{
		{"u:7", "/users/42", "GET", true},
		{"u:8", "/users/42", "GET", false},
		{"u:7", "/users", "POST", false},
	} {
		if ok, err := old.enforcer.Enforce(tc.user, "t:1", tc.path, tc.method); err != nil || ok != tc.allow {
			t.Fatal(tc, ok, err)
		}
	}
	if ok, err := a.Enforce(ctx, 1, 7, "/users/42", "GET"); err != nil || ok {
		t.Fatal("撤权未生效", err)
	}
	if _, err := store.TenantPolicyVersion(ctx, 2); err == nil {
		t.Fatal("停用租户仍可用")
	}
	snap, err := store.LoadSnapshot(ctx)
	if err != nil || len(snap.Policies) != 0 || len(snap.Bindings) != 1 || snap.Bindings[0] != (Binding{1, 7, 9}) {
		t.Fatal(snap, err)
	}
}

func TestNATSFanout(t *testing.T) {
	addr := os.Getenv("TEST_NATS_URL")
	if addr == "" {
		t.Skip("未设置 TEST_NATS_URL")
	}
	nc, err := nats.Connect(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	stores := []*testStore{fixture(), fixture()}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	var instances []*Authorizer
	defer func() {
		cancel()
		for _, a := range instances {
			a.Wait()
		}
		if nc.NumSubscriptions() != 0 {
			t.Error("同步退出后仍有订阅")
		}
	}()
	for _, s := range stores {
		a := NewAuthorizer(s)
		if err := a.StartSync(ctx, nc, time.Hour); err != nil {
			t.Fatal(err)
		}
		instances = append(instances, a)
	}
	if err := nc.FlushTimeout(time.Second); err != nil {
		t.Fatal(err)
	}
	if err := nc.Publish(EventAuthzChanged, []byte(`{"tenant_id":1,"policy_version":1,"reason":"test"}`)); err != nil {
		t.Fatal(err)
	}
	for _, s := range stores {
		for s.loads.Load() == 0 {
			select {
			case <-ctx.Done():
				t.Fatal("实例未收到广播")
			case <-time.After(time.Millisecond):
			}
		}
	}
}

func TestSnapshotForceRLS(t *testing.T) {
	owner, dsn := freshDB(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	pool := owner.PrimarySQLDB()
	exec := func(q string) {
		t.Helper()
		if _, err := pool.ExecContext(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	role := "snapshot_" + strings.ToLower(rand.Text())
	exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	defer exec("DROP OWNED BY " + role + "; DROP ROLE " + role)
	exec("GRANT SELECT ON ALL TABLES IN SCHEMA public TO " + role)
	exec(`INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','a'),(2,'b','b');
 INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(11,1,'a','x'),(22,2,'b','x');
 INSERT INTO sys_roles(id,tenant_id,code,name) VALUES(111,1,'a','a'),(222,2,'b','b');
 INSERT INTO sys_apis(id,code,method,path) VALUES(1,'a','GET','/a'),(2,'b','POST','/b');
 INSERT INTO sys_user_roles(tenant_id,user_id,role_id) VALUES(1,11,111),(2,22,222);
 INSERT INTO sys_role_apis(tenant_id,role_id,api_id) VALUES(1,111,1),(2,222,2)`)
	if strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://") {
		u, err := url.Parse(dsn)
		if err != nil {
			t.Fatal(err)
		}
		q := u.Query()
		q.Set("role", role)
		u.RawQuery = q.Encode()
		dsn = u.String()
	} else {
		dsn += " role=" + role
	}
	app, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, EnableRLS: true})
	if err != nil {
		t.Fatal(err)
	}
	defer app.Close()
	var current string
	var visible int
	if err := app.PrimarySQLDB().QueryRowContext(ctx, "SELECT current_user,count(*) FROM sys_roles").Scan(&current, &visible); err != nil || current != role || visible != 0 {
		t.Fatal(current, visible, err)
	}
	snap, err := (PrimaryDBStore{DB: app}).LoadSnapshot(ctx)
	if err != nil || len(snap.Versions) != 2 || len(snap.Policies) != 2 || len(snap.Bindings) != 2 ||
		!slices.Contains(snap.Policies, Policy{1, 111, "/a", "GET"}) || !slices.Contains(snap.Policies, Policy{2, 222, "/b", "POST"}) ||
		!slices.Contains(snap.Bindings, Binding{1, 11, 111}) || !slices.Contains(snap.Bindings, Binding{2, 22, 222}) {
		t.Fatal(snap, err)
	}
}

func TestAsyncReplayTenantIsolation(t *testing.T) {
	owner, dsn := freshDB(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, dsn, "up"); err != nil {
		t.Fatal(err)
	}
	pool := owner.PrimarySQLDB()
	_, err := pool.ExecContext(ctx, `INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','a'),(2,'b','b');
 INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status) VALUES(gen_random_uuid(),1,'test','parent','pending')`)
	if err != nil {
		t.Fatal(err)
	}
	const replay = `INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status,replay_of)
 SELECT gen_random_uuid(),$1,'test','child','pending',id FROM sys_async_jobs WHERE idem_key='parent'`
	_, err = pool.ExecContext(ctx, replay, 2)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "23503" {
		t.Fatal("跨租户重放未触发外键约束", err)
	}
	if _, err = pool.ExecContext(ctx, replay, 1); err != nil {
		t.Fatal(err)
	}
	if _, err = pool.ExecContext(ctx, "DELETE FROM sys_async_jobs WHERE idem_key='parent'"); err != nil {
		t.Fatal(err)
	}
	var valid bool
	if err := pool.QueryRowContext(ctx, "SELECT tenant_id=1 AND replay_of IS NULL FROM sys_async_jobs WHERE idem_key='child'").Scan(&valid); err != nil || !valid {
		t.Fatal(valid, err)
	}
}
