package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/cron"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
)

// bootstrapOptions 定义幂等初始化平台超管、默认租户与基础菜单/API 目录的参数。
type bootstrapOptions struct {
	PlatformUser     string
	PlatformPassword string
	TenantCode       string
	TenantName       string
	AdminUser        string
	AdminPassword    string
}

func bootstrapOptionsFromEnv() (bootstrapOptions, error) {
	env := func(key, fallback string) string {
		if v := strings.TrimSpace(os.Getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	// 仅显式开发环境提供本地初始化密码。
	platform, admin := "", ""
	if os.Getenv("APP_ENV") == "dev" {
		platform, admin = "Platform@123456", "Admin@123456"
	}
	opt := bootstrapOptions{
		PlatformUser:     env("BOOTSTRAP_PLATFORM_USER", "platform_admin"),
		PlatformPassword: env("BOOTSTRAP_PLATFORM_PASSWORD", platform),
		TenantCode:       strings.ToLower(env("BOOTSTRAP_TENANT_CODE", "default")),
		TenantName:       env("BOOTSTRAP_TENANT_NAME", "默认租户"),
		AdminUser:        env("BOOTSTRAP_ADMIN_USER", "admin"),
		AdminPassword:    env("BOOTSTRAP_ADMIN_PASSWORD", admin),
	}
	return opt, opt.validate()
}

func (opt bootstrapOptions) validate() error {
	for key, pw := range map[string]string{"BOOTSTRAP_PLATFORM_PASSWORD": opt.PlatformPassword, "BOOTSTRAP_ADMIN_PASSWORD": opt.AdminPassword} {
		pw = strings.TrimSpace(pw)
		if utf8.RuneCountInString(pw) < 12 || len(pw) > 72 {
			return fmt.Errorf("%s requires at least 12 characters and at most 72 bytes", key)
		}
		if os.Getenv("APP_ENV") != "dev" {
			switch strings.ToLower(pw) {
			case "platform@123456", "admin@123456", "password123456", "changeme123456", "123456789012", "dev-only-secret-change-in-production-32bytes":
				return fmt.Errorf("%s cannot use an example password", key)
			}
		}
	}
	return nil
}

type seedAPI struct {
	Code, Group, Method, Path, Desc string
}

type seedMenu struct {
	Code, ParentCode, Name, Path, Component, Icon, Permission string
	Type, Sort                                                int
}

// baselineAPIs 定义租户管理员角色默认授予的核心管理后台 API 权限清单（路径使用 Casbin keyMatch2 的 :id 格式）。
var baselineAPIs = []seedAPI{
	{"users.list", "user", "GET", "/api/v1/users", "查询用户列表"},
	{"users.create", "user", "POST", "/api/v1/users", "创建用户"},
	{"users.get", "user", "GET", "/api/v1/users/:id", "查询用户详情"},
	{"users.update", "user", "PATCH", "/api/v1/users/:id", "更新用户"},
	{"users.delete", "user", "DELETE", "/api/v1/users/:id", "删除用户"},
	{"users.roles", "user", "PUT", "/api/v1/users/:id/roles", "分配用户角色"},
	{"users.reset_password", "user", "POST", "/api/v1/users/:id/reset-password", "重置用户密码"},
	{"roles.list", "role", "GET", "/api/v1/roles", "查询角色列表"},
	{"roles.create", "role", "POST", "/api/v1/roles", "创建角色"},
	{"roles.get", "role", "GET", "/api/v1/roles/:id", "查询角色详情"},
	{"roles.update", "role", "PATCH", "/api/v1/roles/:id", "更新角色"},
	{"roles.delete", "role", "DELETE", "/api/v1/roles/:id", "删除角色"},
	{"roles.menus.get", "role", "GET", "/api/v1/roles/:id/menus", "查询角色菜单"},
	{"roles.menus.put", "role", "PUT", "/api/v1/roles/:id/menus", "分配角色菜单"},
	{"roles.apis.get", "role", "GET", "/api/v1/roles/:id/apis", "查询角色接口权限"},
	{"roles.apis.put", "role", "PUT", "/api/v1/roles/:id/apis", "分配角色接口权限"},
	{"menus.list", "menu", "GET", "/api/v1/menus", "查询可用菜单目录"},
	{"apis.list", "api", "GET", "/api/v1/apis", "查询可用接口目录"},
	{"dictionaries.list", "dictionary", "GET", "/api/v1/dictionaries", "查询字典列表"},
	{"dictionaries.create", "dictionary", "POST", "/api/v1/dictionaries", "创建字典"},
	{"dictionaries.update", "dictionary", "PATCH", "/api/v1/dictionaries/:id", "更新字典"},
	{"dictionaries.delete", "dictionary", "DELETE", "/api/v1/dictionaries/:id", "删除字典"},
	{"dictionaries.items.list", "dictionary", "GET", "/api/v1/dictionaries/:id/items", "查询字典项"},
	{"dictionaries.items.create", "dictionary", "POST", "/api/v1/dictionaries/:id/items", "创建字典项"},
	{"dictionaries.items.update", "dictionary", "PATCH", "/api/v1/dictionaries/:id/items/:itemId", "更新字典项"},
	{"dictionaries.items.delete", "dictionary", "DELETE", "/api/v1/dictionaries/:id/items/:itemId", "删除字典项"},
	{"audit.login_logs", "audit", "GET", "/api/v1/audit/login-logs", "查询登录日志"},
	{"audit.operation_logs", "audit", "GET", "/api/v1/audit/operation-logs", "查询操作审计日志"},
	{"files.list", "file", "GET", "/api/v1/files", "查询租户文件列表"},
	{"files.init_upload", "file", "POST", "/api/v1/files/init-upload", "初始化预签名直传"},
	{"files.complete_upload", "file", "POST", "/api/v1/files/:id/complete-upload", "确认直传并转正式对象"},
	{"files.download_url", "file", "GET", "/api/v1/files/:id/download-url", "签发文件临时下载链接"},
	{"files.delete", "file", "DELETE", "/api/v1/files/:id", "软删除文件并触发异步回收"},
	{"jobs.list", "job", "GET", "/api/v1/jobs", "查询异步任务列表"},
	{"jobs.get", "job", "GET", "/api/v1/jobs/:id", "查询异步任务详情"},
	{"jobs.replay", "job", "POST", "/api/v1/jobs/:id/replay", "授权重放失败或死信任务"},
	{"jobs.export_users", "job", "POST", "/api/v1/jobs/exports/users", "发起用户 CSV 异步导出"},
	{"cron.handlers", "cron", "GET", "/api/v1/cron-jobs/handlers", "查询可用定时任务类型"},
	{"cron.list", "cron", "GET", "/api/v1/cron-jobs", "查询租户定时任务列表"},
	{"cron.create", "cron", "POST", "/api/v1/cron-jobs", "创建租户定时任务"},
	{"cron.update", "cron", "PATCH", "/api/v1/cron-jobs/:id", "更新租户定时任务"},
	{"cron.delete", "cron", "DELETE", "/api/v1/cron-jobs/:id", "删除租户定时任务"},
	{"cron.run", "cron", "POST", "/api/v1/cron-jobs/:id/run", "立即触发租户定时任务"},
	{"departments.list", "department", "GET", "/api/v1/departments", "查询部门列表"},
	{"departments.create", "department", "POST", "/api/v1/departments", "创建部门"},
	{"departments.update", "department", "PATCH", "/api/v1/departments/:id", "更新部门"},
	{"departments.delete", "department", "DELETE", "/api/v1/departments/:id", "删除部门"},
	{"notifications.dispatch", "notification", "POST", "/api/v1/notifications/dispatch", "派发通知与倒计时待办"},
	{"users.unlock", "user", "POST", "/api/v1/users/:id/unlock", "解除用户登录锁定"},
	{"sessions.list", "session", "GET", "/api/v1/sessions", "查询租户在线会话"},
	{"sessions.kick", "session", "DELETE", "/api/v1/sessions/:userId/:sessionId", "强制踢出在线会话"},
	{"settings.list", "setting", "GET", "/api/v1/settings", "查询租户系统参数"},
	{"settings.create", "setting", "POST", "/api/v1/settings", "创建租户系统参数"},
	{"settings.update", "setting", "PATCH", "/api/v1/settings/:id", "更新租户系统参数"},
	{"settings.delete", "setting", "DELETE", "/api/v1/settings/:id", "删除租户系统参数"},
}

var baselineMenus = []seedMenu{
	{Code: "system", Name: "系统管理", Path: "/system", Icon: "SettingOutlined", Type: 1, Sort: 10},
	{Code: "system.departments", ParentCode: "system", Name: "部门管理", Path: "/system/departments", Component: "departments/index", Icon: "ApartmentOutlined", Permission: "departments:read", Type: 2, Sort: 10},
	{Code: "system.departments.create", ParentCode: "system.departments", Name: "新建部门", Permission: "departments:create", Type: 3, Sort: 1},
	{Code: "system.departments.update", ParentCode: "system.departments", Name: "编辑部门", Permission: "departments:update", Type: 3, Sort: 2},
	{Code: "system.departments.delete", ParentCode: "system.departments", Name: "删除部门", Permission: "departments:delete", Type: 3, Sort: 3},
	{Code: "system.users", ParentCode: "system", Name: "用户管理", Path: "/system/users", Component: "users/index", Icon: "UserOutlined", Permission: "users:read", Type: 2, Sort: 11},
	{Code: "system.users.create", ParentCode: "system.users", Name: "新建用户", Permission: "users:create", Type: 3, Sort: 1},
	{Code: "system.users.update", ParentCode: "system.users", Name: "编辑用户", Permission: "users:update", Type: 3, Sort: 2},
	{Code: "system.users.delete", ParentCode: "system.users", Name: "删除用户", Permission: "users:delete", Type: 3, Sort: 3},
	{Code: "system.users.reset_password", ParentCode: "system.users", Name: "重置密码", Permission: "users:reset_password", Type: 3, Sort: 4},
	{Code: "system.users.unlock", ParentCode: "system.users", Name: "解除锁定", Permission: "users:unlock", Type: 3, Sort: 5},
	{Code: "system.users.roles", ParentCode: "system.users", Name: "分配角色", Permission: "users:roles", Type: 3, Sort: 6},
	{Code: "system.roles", ParentCode: "system", Name: "角色权限", Path: "/system/roles", Component: "roles/index", Icon: "SafetyOutlined", Permission: "roles:read", Type: 2, Sort: 12},
	{Code: "system.roles.create", ParentCode: "system.roles", Name: "新建角色", Permission: "roles:create", Type: 3, Sort: 1},
	{Code: "system.roles.update", ParentCode: "system.roles", Name: "编辑角色", Permission: "roles:update", Type: 3, Sort: 2},
	{Code: "system.roles.delete", ParentCode: "system.roles", Name: "删除角色", Permission: "roles:delete", Type: 3, Sort: 3},
	{Code: "system.roles.assign", ParentCode: "system.roles", Name: "菜单与接口授权", Permission: "roles:assign", Type: 3, Sort: 4},
	{Code: "system.dictionaries", ParentCode: "system", Name: "数据字典", Path: "/system/dictionaries", Component: "dictionaries/index", Icon: "BookOutlined", Permission: "dictionaries:read", Type: 2, Sort: 13},
	{Code: "system.dictionaries.create", ParentCode: "system.dictionaries", Name: "新建字典", Permission: "dictionaries:create", Type: 3, Sort: 1},
	{Code: "system.dictionaries.update", ParentCode: "system.dictionaries", Name: "编辑字典", Permission: "dictionaries:update", Type: 3, Sort: 2},
	{Code: "system.dictionaries.delete", ParentCode: "system.dictionaries", Name: "删除字典", Permission: "dictionaries:delete", Type: 3, Sort: 3},
	{Code: "system.files", ParentCode: "system", Name: "文件管理", Path: "/system/files", Component: "files/index", Icon: "FolderOpenOutlined", Permission: "files:read", Type: 2, Sort: 14},
	{Code: "system.files.upload", ParentCode: "system.files", Name: "上传文件", Permission: "files:upload", Type: 3, Sort: 1},
	{Code: "system.files.delete", ParentCode: "system.files", Name: "删除文件", Permission: "files:delete", Type: 3, Sort: 2},
	{Code: "system.jobs", ParentCode: "system", Name: "异步任务", Path: "/system/jobs", Component: "jobs/index", Icon: "ScheduleOutlined", Permission: "jobs:read", Type: 2, Sort: 15},
	{Code: "system.jobs.export", ParentCode: "system.jobs", Name: "导出用户 CSV", Permission: "jobs:export", Type: 3, Sort: 1},
	{Code: "system.jobs.replay", ParentCode: "system.jobs", Name: "重放任务", Permission: "jobs:replay", Type: 3, Sort: 2},
	{Code: "system.cron", ParentCode: "system", Name: "定时任务", Path: "/system/cron", Component: "cron/index", Icon: "ClockCircleOutlined", Permission: "cron:read", Type: 2, Sort: 16},
	{Code: "system.cron.create", ParentCode: "system.cron", Name: "新建定时任务", Permission: "cron:create", Type: 3, Sort: 1},
	{Code: "system.cron.update", ParentCode: "system.cron", Name: "编辑定时任务", Permission: "cron:update", Type: 3, Sort: 2},
	{Code: "system.cron.delete", ParentCode: "system.cron", Name: "删除定时任务", Permission: "cron:delete", Type: 3, Sort: 3},
	{Code: "system.cron.run", ParentCode: "system.cron", Name: "立即触发任务", Permission: "cron:run", Type: 3, Sort: 4},
	{Code: "system.audit", ParentCode: "system", Name: "审计日志", Path: "/system/audit", Component: "logs/index", Icon: "AuditOutlined", Permission: "audit:read", Type: 2, Sort: 17},
	{Code: "system.settings", ParentCode: "system", Name: "系统参数", Path: "/system/settings", Component: "settings/index", Icon: "ControlOutlined", Permission: "settings:read", Type: 2, Sort: 18},
	{Code: "system.settings.create", ParentCode: "system.settings", Name: "新建参数", Permission: "settings:create", Type: 3, Sort: 1},
	{Code: "system.settings.update", ParentCode: "system.settings", Name: "编辑参数", Permission: "settings:update", Type: 3, Sort: 2},
	{Code: "system.settings.delete", ParentCode: "system.settings", Name: "删除参数", Permission: "settings:delete", Type: 3, Sort: 3},
	{Code: "system.sessions", ParentCode: "system", Name: "在线会话", Path: "/system/sessions", Component: "sessions/index", Icon: "LaptopOutlined", Permission: "sessions:read", Type: 2, Sort: 19},
	{Code: "system.sessions.kick", ParentCode: "system.sessions", Name: "强制踢出", Permission: "sessions:kick", Type: 3, Sort: 1},
	{Code: "notifications", Name: "消息中心", Path: "/notifications", Component: "notifications/index", Icon: "BellOutlined", Permission: "notifications:read", Type: 2, Sort: 20},
	{Code: "notifications.dispatch", ParentCode: "notifications", Name: "发送通知", Permission: "notifications:dispatch", Type: 3, Sort: 1},
}

// bootstrap 以幂等事务初始化平台超管、默认租户、租户管理员角色及默认菜单/API 绑定。
func bootstrap(ctx context.Context, writeDSN string, opt bootstrapOptions) error {
	if err := opt.validate(); err != nil {
		return err
	}
	cfg := config.Database{
		WriteDSN:              writeDSN,
		MaxOpenConnections:    5,
		MaxIdleConnections:    2,
		ConnectionMaxLifetime: 5 * time.Minute,
		ConnectionMaxIdleTime: time.Minute,
		ProbeInterval:         5 * time.Second,
		ProbeTimeout:          time.Second,
	}
	database, err := db.OpenDatabase(ctx, cfg)
	if err != nil {
		return err
	}
	defer database.Close()

	ids, err := idgen.NewStatic(0)
	if err != nil {
		return err
	}
	platformHash, err := bcrypt.GenerateFromPassword([]byte(opt.PlatformPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}
	adminHash, err := bcrypt.GenerateFromPassword([]byte(opt.AdminPassword), bcrypt.DefaultCost)
	if err != nil {
		return err
	}

	sysCtx := db.WithSystemBypass(ctx, "cli_bootstrap")
	return database.WithTx(sysCtx, func(tx *gorm.DB) error {
		// 1. 初始化平台超级管理员（幂等）
		if err := tx.Exec(`
INSERT INTO sys_platform_admins (id, username, password_hash, display_name, status)
VALUES (?, ?, ?, '平台超级管理员', 1)
ON CONFLICT (username) DO NOTHING`,
			ids.Next(), opt.PlatformUser, string(platformHash),
		).Error; err != nil {
			return fmt.Errorf("seed platform admin: %w", err)
		}

		// 1.1 初始化默认平台级定时清理任务（幂等，保留已有配置）
		if err := cron.EnsureDefaultPlatformCron(sysCtx, tx, ids.Next()); err != nil {
			return fmt.Errorf("seed default platform cron: %w", err)
		}

		// 2. 初始化默认租户并获取其 ID
		if err := tx.Exec(`
INSERT INTO sys_tenants (id, code, name, status, plan, quota, policy_version)
VALUES (?, ?, ?, 1, 'enterprise', '{"maxStorageBytes":10737418240,"usedStorageBytes":0,"maxUsers":1000}'::jsonb, 1)
ON CONFLICT (code) DO NOTHING`,
			ids.Next(), opt.TenantCode, opt.TenantName,
		).Error; err != nil {
			return fmt.Errorf("seed default tenant: %w", err)
		}
		var tenantID uint64
		if err := tx.Raw(`SELECT id FROM sys_tenants WHERE code = ?`, opt.TenantCode).Scan(&tenantID).Error; err != nil || tenantID == 0 {
			return fmt.Errorf("lookup default tenant: %w", err)
		}

		if err := db.SetTxTenantRLS(sysCtx, tx, tenantID); err != nil {
			return err
		}

		// 3. 初始化默认租户管理员角色与管理员账号
		if err := tx.Exec(`
INSERT INTO sys_roles (id, tenant_id, code, name, description, status)
VALUES (?, ?, 'tenant_admin', '租户管理员', '默认拥有本租户全部后台管理权限', 1)
ON CONFLICT (tenant_id, code) DO NOTHING`,
			ids.Next(), tenantID,
		).Error; err != nil {
			return fmt.Errorf("seed default role: %w", err)
		}
		var roleID uint64
		if err := tx.Raw(`SELECT id FROM sys_roles WHERE tenant_id = ? AND code = 'tenant_admin'`, tenantID).Scan(&roleID).Error; err != nil || roleID == 0 {
			return fmt.Errorf("lookup default role: %w", err)
		}

		var userID uint64
		inserted := tx.Raw(`INSERT INTO sys_users (id, tenant_id, username, password_hash, display_name, status)
VALUES (?, ?, ?, ?, '租户管理员', 1)
ON CONFLICT (tenant_id, username) DO NOTHING RETURNING id`,
			ids.Next(), tenantID, opt.AdminUser, string(adminHash)).Scan(&userID)
		if inserted.Error != nil {
			return fmt.Errorf("seed default user: %w", inserted.Error)
		}
		if inserted.RowsAffected == 0 {
			// 既有账号只检查绑定，禁止初始化时补授管理员权限。
			var bound bool
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM sys_users u
 JOIN sys_user_roles ur ON ur.tenant_id=u.tenant_id AND ur.user_id=u.id
 WHERE u.tenant_id=? AND u.username=? AND ur.role_id=?)`, tenantID, opt.AdminUser, roleID).Row().Scan(&bound); err != nil {
				return err
			}
			if !bound {
				return errors.New("bootstrap conflict: existing user is not a tenant_admin")
			}
		} else if err := tx.Exec(`INSERT INTO sys_user_roles (tenant_id,user_id,role_id) VALUES (?,?,?)`, tenantID, userID, roleID).Error; err != nil {
			return fmt.Errorf("bind default user role: %w", err)
		}

		// 4. 初始化全局 API 目录并绑定到默认租户管理员角色
		for _, a := range baselineAPIs {
			if err := tx.Exec(`
INSERT INTO sys_apis (id, code, group_name, method, path, description, status)
VALUES (?, ?, ?, ?, ?, ?, 1)
ON CONFLICT (code) DO NOTHING`,
				ids.Next(), a.Code, a.Group, a.Method, a.Path, a.Desc,
			).Error; err != nil {
				return fmt.Errorf("seed api %s: %w", a.Code, err)
			}
			var apiID uint64
			if err := tx.Raw(`SELECT id FROM sys_apis WHERE code = ?`, a.Code).Scan(&apiID).Error; err != nil || apiID == 0 {
				return fmt.Errorf("lookup api %s: %w", a.Code, err)
			}
			if err := tx.Exec(`
INSERT INTO sys_role_apis (tenant_id, role_id, api_id)
VALUES (?, ?, ?)
ON CONFLICT (tenant_id, role_id, api_id) DO NOTHING`,
				tenantID, roleID, apiID,
			).Error; err != nil {
				return fmt.Errorf("bind role api %s: %w", a.Code, err)
			}
		}

		// 5. 初始化全局菜单树并绑定到默认租户管理员角色
		menuIDs := make(map[string]uint64, len(baselineMenus))
		for _, m := range baselineMenus {
			var parentID *uint64
			if m.ParentCode != "" {
				pid := menuIDs[m.ParentCode]
				parentID = &pid
			}
			visible := m.Type != 3
			if err := tx.Exec(`
INSERT INTO sys_menus (id, parent_id, code, name, type, path, component, icon, permission, sort, visible, status)
VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1)
ON CONFLICT (code) DO NOTHING`,
				ids.Next(), parentID, m.Code, m.Name, m.Type, m.Path, m.Component, m.Icon, m.Permission, m.Sort, visible,
			).Error; err != nil {
				return fmt.Errorf("seed menu %s: %w", m.Code, err)
			}
			var mid uint64
			if err := tx.Raw(`SELECT id FROM sys_menus WHERE code = ?`, m.Code).Scan(&mid).Error; err != nil || mid == 0 {
				return fmt.Errorf("lookup menu %s: %w", m.Code, err)
			}
			menuIDs[m.Code] = mid
			if err := tx.Exec(`
INSERT INTO sys_role_menus (tenant_id, role_id, menu_id)
VALUES (?, ?, ?)
ON CONFLICT (tenant_id, role_id, menu_id) DO NOTHING`,
				tenantID, roleID, mid,
			).Error; err != nil {
				return fmt.Errorf("bind role menu %s: %w", m.Code, err)
			}
		}

		// 递增租户策略版本，通知各实例刷新授权快照
		return tx.Exec(`UPDATE sys_tenants SET policy_version = policy_version + 1, updated_at = now() WHERE id = ?`, tenantID).Error
	})
}
