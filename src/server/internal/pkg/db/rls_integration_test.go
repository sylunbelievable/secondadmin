package db

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"gorm.io/gorm"
)

// TestTenantRLS 验证完整迁移往返、非所有者隔离和跨租户关联约束。
func TestTenantRLS(t *testing.T) {
	if os.Getenv("TEST_PG_ADMIN_DSN") == "" {
		t.Skip("需要 TEST_PG_ADMIN_DSN")
	}
	dsn := freshDatabase(t)
	ctx := t.Context()
	cc, _, err := CanonicalizeDSN(dsn)
	if err != nil {
		t.Fatal(err)
	}
	admin := stdlib.OpenDB(*cc)
	defer admin.Close()

	// 每次回退一个版本，检查七份迁移均可独立撤销与重放。
	for i, cmd := range []string{"up", "down", "down", "down", "down", "down", "down", "down", "up"} {
		if err := Migrate(ctx, dsn, cmd); err != nil {
			t.Fatal(cmd, err)
		}
		var version int
		if err := admin.QueryRowContext(ctx, "SELECT max(version_id) FROM goose_db_version").Scan(&version); err != nil || version != []int{7, 6, 5, 4, 3, 2, 1, 0, 7}[i] {
			t.Fatal(cmd, version, err)
		}
		t.Log(cmd, version)
	}
	rows, err := admin.QueryContext(ctx, `SELECT relname FROM pg_class WHERE relnamespace='public'::regnamespace AND relrowsecurity AND relforcerowsecurity`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	tables := map[string]struct{}{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables[name] = struct{}{}
	}
	if rows.Err() != nil || !maps.Equal(tables, TenantTableNames()) || len(tables) != 15 {
		t.Fatal(tables, rows.Err())
	}

	exec := func(query string) {
		t.Helper()
		if _, err := admin.ExecContext(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	// 角色在集群范围共享，使用随机后缀避免并行测试冲突。
	role := "app_user_" + strings.ToLower(rand.Text())
	exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	defer func() {
		for _, q := range []string{"DROP OWNED BY " + role, "DROP ROLE " + role} {
			if _, err := admin.ExecContext(ctx, q); err != nil {
				t.Error(err)
			}
		}
	}()
	exec("GRANT USAGE ON SCHEMA public TO " + role)
	exec("GRANT SELECT, INSERT ON sys_users, sys_user_roles TO " + role)
	exec("INSERT INTO sys_tenants(id,code,name) VALUES (1,'a','A'),(2,'b','B')")
	exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES (11,1,'user','x'),(22,2,'user','x')")
	exec("INSERT INTO sys_roles(id,tenant_id,code,name) VALUES (23,2,'reader','reader')")

	// 连接建立时切换到普通角色，单连接复用可检测事务结束后的租户泄漏。
	cfg := config.Database{WriteDSN: override(t, dsn, map[string]string{"role": role}), EnableRLS: true, MaxOpenConnections: 1, MaxIdleConnections: 1}
	d, err := OpenDatabase(ctx, cfg, WithTenantTables(TenantTableNames()))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	tenant := WithTenant(ctx, 1)
	system := WithSystemBypass(ctx, "验证无租户时的数据库隔离")
	for _, run := range []func(context.Context, func(*gorm.DB) error) error{d.WithReadTx, d.WithTx} {
		if err := run(ctx, func(*gorm.DB) error { return errors.New("未拒绝无租户事务") }); !errors.Is(err, ErrTenantRequired) {
			t.Fatal(err)
		}
	}
	checkRows := func(c context.Context, want int) {
		t.Helper()
		err := d.WithReadTx(c, func(tx *gorm.DB) error {
			var count, id int
			var user, readOnly string
			if err := tx.Raw(`SELECT current_user,current_setting('transaction_read_only'),count(*),coalesce(min(id),0) FROM sys_users`).Row().Scan(&user, &readOnly, &count, &id); err != nil {
				return err
			}
			if user != role || readOnly != "on" || count != want || id != 11*want {
				return fmt.Errorf("角色 %s，只读 %s，行数 %d，用户 %d", user, readOnly, count, id)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	reject := func(c context.Context) {
		t.Helper()
		err := d.WithTx(c, func(tx *gorm.DB) error {
			return tx.Exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES (33,2,'other','x')").Error
		})
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "42501" || !strings.Contains(pgErr.Message, "row-level security") {
			t.Fatalf("预期行安全策略拒绝写入，实际 %v", err)
		}
	}
	checkRows(system, 0)
	reject(system)
	checkRows(tenant, 1)
	reject(tenant)
	checkRows(system, 0)
	err = d.WithTx(tenant, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO sys_user_roles(tenant_id,user_id,role_id) VALUES (1,11,23)").Error
	})
	if !errors.Is(err, gorm.ErrForeignKeyViolated) {
		t.Fatalf("预期复合外键拒绝跨租户关联，实际 %v", err)
	}

	// 验证默认配置（EnableRLS=false）下，非特权 NOBYPASSRLS 角色在携带租户上下文时仍自动绑定 app.tenant_id 并通过 FORCE RLS。
	defaultCfg := config.Database{WriteDSN: override(t, dsn, map[string]string{"role": role}), EnableRLS: false, MaxOpenConnections: 1, MaxIdleConnections: 1}
	defaultDB, err := OpenDatabase(ctx, defaultCfg, WithTenantTables(TenantTableNames()))
	if err != nil {
		t.Fatal(err)
	}
	defer defaultDB.Close()
	if err := defaultDB.WithReadTx(tenant, func(tx *gorm.DB) error {
		var count, id int
		if err := tx.Raw(`SELECT count(*), coalesce(min(id),0) FROM sys_users`).Row().Scan(&count, &id); err != nil {
			return err
		}
		if count != 1 || id != 11 {
			return fmt.Errorf("默认配置非特权角色读取异常: count=%d id=%d", count, id)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := defaultDB.WithTx(tenant, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES (12,1,'tenant1_ok','x')").Error
	}); err != nil {
		t.Fatalf("默认配置非特权角色写入本租户失败: %v", err)
	}
	if err := defaultDB.WithTx(tenant, func(tx *gorm.DB) error {
		return tx.Exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES (34,2,'cross_tenant','x')").Error
	}); err == nil {
		t.Fatal("默认配置非特权角色跨租户写入未被 FORCE RLS 拦截")
	}
}
