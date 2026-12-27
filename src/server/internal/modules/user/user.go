package user

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct {
	system.Store
	revoker SessionRevoker
}

// Register 注册用户路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator, revoker SessionRevoker) error {
	s := service{Store: system.Store{DB: d, IDs: ids}, revoker: revoker}
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "userList", Method: "GET", Path: "/api/v1/users", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.list),
		httpapi.Handle(r, httpapi.Operation{ID: "userCreate", Method: "POST", Path: "/api/v1/users", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.create),
		httpapi.Handle(r, httpapi.Operation{ID: "userDetail", Method: "GET", Path: "/api/v1/users/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.detail),
		httpapi.Handle(r, httpapi.Operation{ID: "userPatch", Method: "PATCH", Path: "/api/v1/users/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.patch),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "userRemove", Method: "DELETE", Path: "/api/v1/users/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.remove),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "userSetRoles", Method: "PUT", Path: "/api/v1/users/{id}/roles", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.setRoles),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "userReset", Method: "POST", Path: "/api/v1/users/{id}/reset-password", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.reset),
	)
}

// SessionRevoker 在用户变更提交后撤销指定租户内的会话。
type SessionRevoker interface {
	RevokeUserSessions(ctx context.Context, tenantID, userID uint64) error
}

type userRecord struct {
	ID          uint64   `json:"id,string"`
	Username    string   `json:"username"`
	DisplayName string   `json:"displayName"`
	Email       string   `json:"email"`
	Phone       string   `json:"phone"`
	Status      int      `json:"status"`
	RoleIDs     []string `json:"roleIds" gorm:"-"`
}

type changes struct {
	DisplayName *string `json:"displayName"`
	Email       *string `json:"email"`
	Phone       *string `json:"phone"`
	Status      *int    `json:"status"`
}

type patch struct {
	system.Key
	changes
}

type password struct {
	Password string `json:"password" required:"true"`
}

type reset struct {
	system.Key
	password
}

type create struct {
	Username string `json:"username" required:"true"`
	password
	changes
	RoleIDs []string `json:"roleIds"`
}

type setRoles struct {
	system.Key
	RoleIDs []string `json:"roleIds" required:"true"`
}

func (v *userRecord) apply(in changes) error {
	system.Assign(&v.DisplayName, in.DisplayName)
	system.Assign(&v.Email, in.Email)
	system.Assign(&v.Phone, in.Phone)
	system.Assign(&v.Status, in.Status)
	return system.Validate(v.Status)
}

func users(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_users") }

const columns = "id,username,display_name,email,phone,status"

// 只加载本页用户在当前租户的角色，不将密码散列读入响应对象。
func loadRoles(tx *gorm.DB, items []userRecord) error {
	if len(items) == 0 {
		return nil
	}
	index := make(map[uint64]*userRecord, len(items))
	ids := make([]uint64, 0, len(items))
	for i := range items {
		v := &items[i]
		v.RoleIDs = []string{}
		index[v.ID] = v
		ids = append(ids, v.ID)
	}
	var rows []struct {
		UserID uint64
		RoleID string
	}
	if err := system.Table(tx, "sys_user_roles").Select("user_id,role_id").Where("user_id IN ?", ids).Order("role_id").Find(&rows).Error; err != nil {
		return err
	}
	for _, row := range rows {
		v := index[row.UserID]
		v.RoleIDs = append(v.RoleIDs, row.RoleID)
	}
	return nil
}

func (s service) list(ctx context.Context, in system.Filter) (out system.Page[userRecord], err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		q := in.Apply(users(tx).Select(columns), "concat_ws(' ',username,display_name,email,phone)")
		if err := system.List(q, in.Pagination, "id", &out); err != nil {
			return err
		}
		return loadRoles(tx, out.Items)
	})
	return
}

func detail(tx *gorm.DB, id uint64, out *userRecord) error {
	if err := users(tx).Select(columns).Take(out, "id=?", id).Error; err != nil {
		return err
	}
	items := []userRecord{*out}
	if err := loadRoles(tx, items); err != nil {
		return err
	}
	*out = items[0]
	return nil
}

func (s service) detail(ctx context.Context, k system.Key) (out userRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error { return detail(tx, k.ID, &out) })
	return
}

func hash(ctx context.Context, p string) (string, error) {
	if _, ok := db.TenantFromContext(ctx); !ok {
		return "", apperr.Unauthorized("")
	}
	if utf8.RuneCountInString(p) < 8 || len(p) > 72 {
		return "", system.Invalid("密码至少八个字符且最多七十二字节")
	}
	h, err := bcrypt.GenerateFromPassword([]byte(p), bcrypt.DefaultCost)
	return string(h), err
}

func (s service) create(ctx context.Context, in create) (out userRecord, err error) {
	h, err := hash(ctx, in.Password)
	if err != nil {
		return out, err
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if in.Username == "" || len(in.Username) > 128 || strings.ContainsFunc(in.Username, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
			return system.Invalid("用户名无效")
		}
		out = userRecord{ID: s.IDs.Next(), Username: in.Username, Status: 1, RoleIDs: []string{}}
		if err := out.apply(in.changes); err != nil {
			return err
		}
		if err := users(tx).Create(map[string]any{"id": out.ID, "tenant_id": tid, "username": out.Username, "password_hash": h, "display_name": out.DisplayName, "phone": out.Phone, "email": out.Email, "status": out.Status}).Error; err != nil {
			return err
		}
		if in.RoleIDs != nil {
			if err := replace(tx, tid, out.ID, in.RoleIDs); err != nil {
				return err
			}
			return detail(tx, out.ID, &out)
		}
		return nil
	})
	return
}

func (s service) setRoles(ctx context.Context, in setRoles) error {
	return s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if err := users(tx).Select("id").Clauses(clause.Locking{Strength: "UPDATE"}).Take(&userRecord{}, "id=?", in.ID).Error; err != nil {
			return err
		}
		return replace(tx, tid, in.ID, in.RoleIDs)
	})
}

// 调用方已插入或锁定本租户用户，角色也必须全部属于该租户，授权与策略通知原子提交。
func replace(tx *gorm.DB, tid, id uint64, raw []string) error {
	ids, err := system.IDs(raw)
	if err != nil {
		return err
	}
	if err := system.Verify(system.Table(tx, "sys_roles"), ids); err != nil {
		return err
	}
	if err := system.Table(tx, "sys_user_roles").Where("user_id=?", id).Delete(nil).Error; err != nil {
		return err
	}
	rows := make([]map[string]any, 0, len(ids))
	for _, v := range ids {
		rows = append(rows, map[string]any{"tenant_id": tid, "user_id": id, "role_id": v})
	}
	if len(rows) > 0 {
		if err := system.Table(tx, "sys_user_roles").Create(&rows).Error; err != nil {
			return err
		}
	}
	return system.Bump(tx, tid, "user_roles")
}

// 只在提交成功后撤销会话，客户端断开也不能中断撤销。
func (s service) revoke(ctx context.Context, id uint64) error {
	if s.revoker == nil {
		return nil
	}
	tid, _ := db.TenantFromContext(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return s.revoker.RevokeUserSessions(ctx, tid, id)
}

func (s service) patch(ctx context.Context, in patch) (out userRecord, err error) {
	disabled := false
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		if err := users(tx).Select(columns).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, "id=?", in.ID).Error; err != nil {
			return err
		}
		old := out.Status
		if err := out.apply(in.changes); err != nil {
			return err
		}
		disabled = old == 1 && out.Status != 1
		updates := map[string]any{"display_name": out.DisplayName, "email": out.Email, "phone": out.Phone, "status": out.Status, "updated_at": gorm.Expr("now()")}
		if disabled {
			updates["session_version"] = gorm.Expr("session_version + 1")
		}
		if err := users(tx).Where("id=?", in.ID).Updates(updates).Error; err != nil {
			return err
		}
		return detail(tx, in.ID, &out)
	})
	if err == nil && disabled {
		err = s.revoke(ctx, in.ID)
	}
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	err := s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		self, ok := logger.UserIDFromContext(ctx)
		if !ok || self == 0 {
			return apperr.Unauthorized("")
		}
		if self == k.ID {
			return system.Invalid("不能删除自己")
		}
		if err := system.Changed(users(tx).Where("id=?", k.ID).Delete(nil)); err != nil {
			return err
		}
		return system.Bump(tx, tid, "user_deleted")
	})
	if err != nil {
		return err
	}
	return s.revoke(ctx, k.ID)
}

func (s service) reset(ctx context.Context, in reset) error {
	if p, _ := auth.PrincipalFromContext(ctx); p.IsImpersonation {
		return apperr.Forbidden("代理会话禁止重置用户密码")
	}
	h, err := hash(ctx, in.Password)
	if err != nil {
		return err
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		return system.Changed(users(tx).Where("id=?", in.ID).Updates(map[string]any{"password_hash": h, "session_version": gorm.Expr("session_version + 1"), "password_changed_at": gorm.Expr("now()"), "updated_at": gorm.Expr("now()")}))
	})
	if err != nil {
		return err
	}
	return s.revoke(ctx, in.ID)
}
