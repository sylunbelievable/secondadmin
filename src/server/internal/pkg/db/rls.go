package db

import (
	"context"
	"database/sql"

	"gorm.io/gorm"
)

// TenantTableNames 返回独立的租户表集合，供注册租户回调使用。
func TenantTableNames() map[string]struct{} {
	return map[string]struct{}{
		"sys_users": {}, "sys_roles": {}, "sys_user_roles": {},
		"sys_role_menus": {}, "sys_role_apis": {},
		"sys_dictionaries": {}, "sys_dictionary_items": {},
		"sys_login_logs": {}, "sys_operation_logs": {},
		"sys_files": {}, "sys_async_jobs": {}, "sys_cron_jobs": {},
		"sys_departments": {}, "sys_notifications": {}, "sys_settings": {},
	}
}

func (d *DB) transaction(ctx context.Context, root *gorm.DB, fn func(*gorm.DB) error, opts *sql.TxOptions) error {
	tid, ok := TenantFromContext(ctx)
	if !ok {
		if d.enableRLS {
			// 系统旁路仅豁免上下文检查，数据库角色仍受自身权限限制。
			if _, bypass := SystemBypassFromContext(ctx); !bypass {
				return ErrTenantRequired
			}
		}
		return root.Transaction(fn, opts)
	}
	// 只要事务上下文携带租户 ID，一律在本次事务内绑定 app.tenant_id（提交/回滚后自动清除，绝不泄漏到连接池），
	// 确保非特权 NOBYPASSRLS 角色在默认配置下也能正常通过 FORCE RLS 策略。
	return root.Transaction(func(tx *gorm.DB) error {
		if err := SetTxTenantRLS(ctx, tx, tid); err != nil {
			return err
		}
		return fn(tx)
	}, opts)
}

// SetTxPlatformScopeRLS 仅在当前事务内授权访问平台任务，连接归还时自动失效。
func SetTxPlatformScopeRLS(ctx context.Context, tx *gorm.DB) error {
	return tx.WithContext(ctx).Exec("SELECT set_config('app.platform_scope', 'on', true)").Error
}
