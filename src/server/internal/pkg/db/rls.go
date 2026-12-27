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
		"sys_files": {}, "sys_async_jobs": {},
	}
}

func (d *DB) transaction(ctx context.Context, root *gorm.DB, fn func(*gorm.DB) error, opts *sql.TxOptions) error {
	if !d.enableRLS {
		return root.Transaction(fn, opts)
	}
	tid, ok := TenantFromContext(ctx)
	if !ok {
		// 系统旁路仅豁免上下文检查，数据库角色仍受自身权限限制。
		if _, bypass := SystemBypassFromContext(ctx); !bypass {
			return ErrTenantRequired
		}
		return root.Transaction(fn, opts)
	}
	// 租户设置只在本次事务内有效，提交或回滚后不会泄漏到连接池。
	return root.Transaction(func(tx *gorm.DB) error {
		if err := SetTxTenantRLS(ctx, tx, tid); err != nil {
			return err
		}
		return fn(tx)
	}, opts)
}
