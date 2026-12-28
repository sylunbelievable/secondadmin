package tenant

import (
	"context"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
)

// EnsureDefaultTenantRole 在调用方事务内绑定租户隔离范围并补齐默认角色及授权。
func EnsureDefaultTenantRole(ctx context.Context, tx *gorm.DB, ids *idgen.Generator, tenantID uint64) (uint64, error) {
	if err := db.SetTxTenantRLS(ctx, tx, tenantID); err != nil {
		return 0, err
	}
	if err := tx.Exec(`INSERT INTO sys_roles(id,tenant_id,code,name,description,status)
 VALUES(?,?,'tenant_admin','租户管理员','默认拥有本租户全部后台管理权限',1)
 ON CONFLICT (tenant_id,code) DO NOTHING`, ids.Next(), tenantID).Error; err != nil {
		return 0, err
	}
	var roleID uint64
	if err := tx.Raw("SELECT id FROM sys_roles WHERE tenant_id=? AND code='tenant_admin'", tenantID).Row().Scan(&roleID); err != nil {
		return 0, err
	}
	if err := tx.Exec(`INSERT INTO sys_role_menus(tenant_id,role_id,menu_id)
 SELECT ?,?,id FROM sys_menus WHERE status=1 ON CONFLICT DO NOTHING`, tenantID, roleID).Error; err != nil {
		return 0, err
	}
	if err := tx.Exec(`INSERT INTO sys_role_apis(tenant_id,role_id,api_id)
 SELECT ?,?,id FROM sys_apis WHERE status=1 ON CONFLICT DO NOTHING`, tenantID, roleID).Error; err != nil {
		return 0, err
	}
	return roleID, nil
}

// OnboardTenant 供命令行和事件消费者补齐授权，策略版本与变更通知原子提交。
func OnboardTenant(ctx context.Context, d *db.DB, ids *idgen.Generator, tenantID uint64) error {
	ctx = db.WithTenant(ctx, tenantID)
	return d.WithTx(ctx, func(tx *gorm.DB) error {
		if _, err := EnsureDefaultTenantRole(ctx, tx, ids, tenantID); err != nil {
			return err
		}
		return system.Bump(tx, tenantID, "tenant_onboarding")
	})
}

// 在事务前校验并散列初始密码，避免占用数据库连接。
func (in createTenantInput) adminHash() ([]byte, error) {
	if in.AdminUsername == "" && in.AdminPassword == "" {
		return nil, nil
	}
	if in.AdminUsername == "" || utf8.RuneCountInString(in.AdminUsername) > 128 || strings.ContainsFunc(in.AdminUsername, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return nil, system.Invalid("管理员用户名须为 1 至 128 个字符，不能包含空白或控制字符")
	}
	if utf8.RuneCountInString(in.AdminPassword) < 12 || len(in.AdminPassword) > 72 {
		return nil, system.Invalid("管理员密码至少十二个字符且最多七十二字节")
	}
	return bcrypt.GenerateFromPassword([]byte(in.AdminPassword), bcrypt.DefaultCost)
}

// TenantUserItem 仅包含平台选择目标用户所需的信息。
type TenantUserItem struct {
	ID          uint64 `json:"id,string"`
	Username    string `json:"username"`
	DisplayName string `json:"displayName"`
	Email       string `json:"email"`
	Status      int    `json:"status"`
}
type tenantUserQuery struct {
	system.Key
	system.Pagination
	Keyword string `query:"keyword"`
}

func (s *Service) listTenantUsers(ctx context.Context, in tenantUserQuery) (out system.Page[TenantUserItem], err error) {
	if _, err = fetch(s.db.WithPrimary(ctx), in.ID); err != nil {
		return
	}
	// 平台旁路仍需在只读事务中设置目标租户，满足强制行级安全策略。
	ctx = db.WithTenant(db.WithSystemBypass(ctx, "platform_tenant_users"), in.ID)
	err = s.db.WithReadTx(ctx, func(tx *gorm.DB) error {
		q := tx.Table("sys_users").Select("id,username,display_name,email,status").Where("tenant_id=? AND status=1", in.ID)
		if kw := strings.TrimSpace(in.Keyword); kw != "" {
			q = q.Where("concat_ws(' ',username,display_name,email) ILIKE ?", "%"+kw+"%")
		}
		return system.List(q, in.Pagination, "id", &out)
	})
	return
}
