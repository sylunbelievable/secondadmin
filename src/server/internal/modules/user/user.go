package user

import (
	"context"
	"errors"
	"math"
	"strconv"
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
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/validate"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct {
	system.Store
	revoker  SessionRevoker
	unlocker AccountUnlocker
	provider storage.Provider
}

// Register 注册用户路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator, revoker SessionRevoker, providers ...storage.Provider) error {
	s := service{Store: system.Store{DB: d, IDs: ids}, revoker: revoker}
	s.unlocker, _ = revoker.(AccountUnlocker)
	if len(providers) > 0 {
		s.provider = providers[0]
	}
	return errors.Join(
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "userUnlock", Method: "POST", Path: "/api/v1/users/{id}/unlock", Access: httpapi.AccessTenantAdmin, Tags: []string{"user"}}, s.unlock),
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

// AccountUnlocker 清除本租户账号的登录锁定。
type AccountUnlocker interface {
	UnlockAccount(ctx context.Context, tenantID uint64, username string) error
}

func (s service) unlock(ctx context.Context, k system.Key) error {
	if p, _ := auth.PrincipalFromContext(ctx); p.IsImpersonation {
		return apperr.Forbidden("代理会话禁止解锁用户")
	}
	if s.unlocker == nil {
		return apperr.ServiceUnavailable("", nil)
	}
	var user userRecord
	if err := s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		return users(tx).Select("username").Take(&user, "id=?", k.ID).Error
	}); err != nil {
		return err
	}
	tid, _ := db.TenantFromContext(ctx)
	return s.unlocker.UnlockAccount(ctx, tid, user.Username)
}

type userRecord struct {
	DeptID      *uint64     `json:"deptId,string"`
	DeptName    string      `json:"deptName"`
	Avatar      auth.Avatar `json:"avatar" gorm:"serializer:json"`
	AvatarURL   string      `json:"avatarUrl,omitempty" gorm:"-"`
	ID          uint64      `json:"id,string"`
	Username    string      `json:"username"`
	DisplayName string      `json:"displayName"`
	Email       string      `json:"email"`
	Phone       string      `json:"phone"`
	Status      int         `json:"status"`
	RoleIDs     []string    `json:"roleIds" gorm:"-"`
}

type changes struct {
	// 空字符串解除部门归属，省略则保留。
	DeptID      *string `json:"deptId,omitempty"`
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

func (v *userRecord) apply(tx *gorm.DB, in changes) error {
	if in.DeptID != nil {
		v.DeptID = nil
		if *in.DeptID != "" {
			id, err := strconv.ParseUint(*in.DeptID, 10, 63)
			if err != nil || id == 0 {
				return validate.New().Add("deptId", "部门编号无效").Err()
			}
			if err := system.Verify(system.Table(tx, "sys_departments"), []uint64{id}); err != nil {
				return err
			}
			v.DeptID = &id
		}
	}
	system.Assign(&v.DisplayName, in.DisplayName)
	system.Assign(&v.Email, in.Email)
	system.Assign(&v.Phone, in.Phone)
	system.Assign(&v.Status, in.Status)
	return system.Validate(v.Status)
}

func users(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_users") }

const columns = `id,username,display_name,email,phone,status,dept_id,avatar,
COALESCE((SELECT name FROM sys_departments d WHERE d.tenant_id=sys_users.tenant_id AND d.id=sys_users.dept_id),'') AS dept_name`

// 只为当前页用户解析头像和加载角色，不将密码散列读入响应对象。
func (s service) enrich(tx *gorm.DB, tid uint64, items []userRecord) error {
	if len(items) == 0 {
		return nil
	}
	index := make(map[uint64]*userRecord, len(items))
	ids := make([]uint64, 0, len(items))
	for i := range items {
		v := &items[i]
		v.AvatarURL = auth.ResolveAvatarURL(tx.Statement.Context, tx, s.provider, tid, v.ID, v.Avatar)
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

type filter struct {
	system.Filter
	DeptID          uint64 `query:"deptId"`
	IncludeSubDepts *bool  `query:"includeSubDepts"`
}

// 默认包含全部下级部门；不可见的目标部门与不存在的部门均返回空页。
func (in filter) departments(tx, q *gorm.DB) (*gorm.DB, error) {
	if in.DeptID == 0 {
		return q, nil
	}
	if in.DeptID > math.MaxInt64 {
		return q.Where("false"), nil
	}
	var dept struct{ Ancestors string }
	err := system.Table(tx, "sys_departments").Select("ancestors").Take(&dept, "id=?", in.DeptID).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return q.Where("false"), nil
	}
	if err != nil {
		return nil, err
	}
	if in.IncludeSubDepts != nil && !*in.IncludeSubDepts {
		return q.Where("dept_id=?", in.DeptID), nil
	}
	prefix := dept.Ancestors + "/" + strconv.FormatUint(in.DeptID, 10)
	sub := system.Table(tx, "sys_departments").Select("id").Where("(id=? OR ancestors=? OR ancestors LIKE ?)", in.DeptID, prefix, prefix+"/%")
	return q.Where("dept_id IN (?)", sub), nil
}

func (s service) list(ctx context.Context, in filter) (out system.Page[userRecord], err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		q := in.Apply(users(tx).Select(columns), "concat_ws(' ',username,display_name,email,phone)")
		q, err := in.departments(tx, q)
		if err != nil {
			return err
		}
		if err := system.List(q, in.Pagination, "id", &out); err != nil {
			return err
		}
		return s.enrich(tx, tid, out.Items)
	})
	return
}

func (s service) load(tx *gorm.DB, tid, id uint64, out *userRecord) error {
	if err := users(tx).Select(columns).Take(out, "id=?", id).Error; err != nil {
		return err
	}
	items := []userRecord{*out}
	if err := s.enrich(tx, tid, items); err != nil {
		return err
	}
	*out = items[0]
	return nil
}

func (s service) detail(ctx context.Context, k system.Key) (out userRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error { return s.load(tx, tid, k.ID, &out) })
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
		if err := out.apply(tx, in.changes); err != nil {
			return err
		}
		if err := users(tx).Create(map[string]any{"id": out.ID, "tenant_id": tid, "dept_id": out.DeptID, "username": out.Username, "password_hash": h, "display_name": out.DisplayName, "phone": out.Phone, "email": out.Email, "status": out.Status}).Error; err != nil {
			return err
		}
		if in.RoleIDs != nil {
			if err := replace(tx, tid, out.ID, in.RoleIDs); err != nil {
				return err
			}
		}
		return s.load(tx, tid, out.ID, &out)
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
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if err := users(tx).Select("id,display_name,email,phone,status,dept_id").Clauses(clause.Locking{Strength: "NO KEY UPDATE"}).Take(&out, "id=?", in.ID).Error; err != nil {
			return err
		}
		old := out.Status
		if err := out.apply(tx, in.changes); err != nil {
			return err
		}
		disabled = old == 1 && out.Status != 1
		updates := map[string]any{"dept_id": out.DeptID, "display_name": out.DisplayName, "email": out.Email, "phone": out.Phone, "status": out.Status, "updated_at": gorm.Expr("now()")}
		if disabled {
			updates["session_version"] = gorm.Expr("session_version + 1")
		}
		if err := users(tx).Where("id=?", in.ID).Updates(updates).Error; err != nil {
			return err
		}
		return s.load(tx, tid, in.ID, &out)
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
	var user userRecord
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		return system.Changed(users(tx).Model(&user).Clauses(clause.Returning{Columns: []clause.Column{{Name: "username"}}}).Where("id=?", in.ID).Updates(map[string]any{"password_hash": h, "session_version": gorm.Expr("session_version + 1"), "password_changed_at": gorm.Expr("now()"), "updated_at": gorm.Expr("now()")}))
	})
	if err != nil {
		return err
	}
	err = s.revoke(ctx, in.ID)
	if s.unlocker == nil {
		return err
	}
	// 撤销与解锁均在提交后执行，任一失败仍尝试另一项。
	tid, _ := db.TenantFromContext(ctx)
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	return errors.Join(err, s.unlocker.UnlockAccount(ctx, tid, user.Username))
}
