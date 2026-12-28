// Package setting 管理平台与租户各自独立的键值配置。
package setting

import (
	"context"
	"errors"
	"math"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct {
	system.Store
	scope string
}

// Register 分别注册租户管理员和平台管理员操作，作用域固定在路由上。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	register := func(scope, prefix, path string, access httpapi.AccessLevel) error {
		s := service{system.Store{DB: d, IDs: ids}, scope}
		op := func(action, method, suffix string) httpapi.Operation {
			return httpapi.Operation{ID: prefix + action, Method: method, Path: path + suffix, Access: access, Tags: []string{"setting"}}
		}
		return errors.Join(
			httpapi.Handle(r, op("List", "GET", ""), s.list),
			httpapi.Handle(r, op("Create", "POST", ""), s.create),
			httpapi.Handle(r, op("Patch", "PATCH", "/{id}"), s.patch),
			httpapi.HandleNoOutput(r, op("Remove", "DELETE", "/{id}"), s.remove))
	}
	return errors.Join(register("tenant", "setting", "/api/v1/settings", httpapi.AccessTenantAdmin),
		register("platform", "platformSetting", "/api/v1/platform/settings", httpapi.AccessPlatformAdmin))
}

// SettingItem 仅返回敏感值的存在标记。
type SettingItem struct {
	ID          uint64    `json:"id,string"`
	Scope       string    `json:"scope"`
	GroupName   string    `json:"groupName"`
	Key         string    `json:"key"`
	Name        string    `json:"name"`
	ValueType   string    `json:"valueType"`
	Value       string    `json:"value"`
	IsSecret    bool      `json:"isSecret"`
	HasValue    bool      `json:"hasValue"`
	Description string    `json:"description"`
	UpdatedBy   *uint64   `json:"updatedBy,string"`
	CreatedAt   time.Time `json:"createdAt"`
	UpdatedAt   time.Time `json:"updatedAt"`
}

// 在事务内只启用一个作用域，平台旁路不继承租户身份。
func (s service) transaction(ctx context.Context, fn func(*gorm.DB, uint64) error) error {
	if s.scope == "tenant" {
		return s.Tenant(ctx, fn)
	}
	if s.scope != "platform" {
		return system.Invalid("作用域无效")
	}
	ctx = db.WithSystemBypass(db.WithTenant(ctx, 0), "平台设置")
	return system.MapError(s.DB.WithTx(ctx, func(tx *gorm.DB) error {
		if err := db.SetTxPlatformScopeRLS(ctx, tx); err != nil {
			return err
		}
		return fn(tx, 0)
	}))
}

func (s service) table(tx *gorm.DB) *gorm.DB {
	q := system.Table(tx, "sys_settings").Where("scope=?", s.scope)
	if s.scope == "platform" {
		q = q.Where("tenant_id IS NULL")
	}
	return q
}

// 所有响应统一在数据库投影时脱敏，避免明文进入响应结构。
func (s service) items(tx *gorm.DB) *gorm.DB {
	return s.table(tx).Select(`id,scope,group_name,key,name,value_type,
 CASE WHEN is_secret THEN '' ELSE value END AS value,
 is_secret,value<>'' AS has_value,description,updated_by,created_at,updated_at`)
}

// GetValue 供内部调用者读取原值。平台传零，已有租户上下文不得切换作用域或租户。
func GetValue(ctx context.Context, d *db.DB, scope string, tenantID uint64, key string) (string, bool, error) {
	key = strings.TrimSpace(key)
	if !keyPattern.MatchString(key) || (scope == "tenant" && (tenantID == 0 || tenantID > math.MaxInt64)) || (scope == "platform" && tenantID != 0) {
		return "", false, system.Invalid("参数键或租户无效")
	}
	if tid, ok := db.TenantFromContext(ctx); ok && tid != tenantID {
		return "", false, db.ErrTenantMismatch
	}
	s := service{Store: system.Store{DB: d}, scope: scope}
	var row struct{ Value string }
	var found bool
	err := s.transaction(db.WithTenant(ctx, tenantID), func(tx *gorm.DB, _ uint64) error {
		r := s.table(tx).Select("value").Where("key=?", key).Limit(1).Find(&row)
		found = r.RowsAffected == 1
		return r.Error
	})
	if err != nil {
		return "", false, err
	}
	return row.Value, found, nil
}

type filter struct {
	system.Pagination
	GroupName string `query:"groupName"`
	Keyword   string `query:"keyword"`
}

func (s service) list(ctx context.Context, in filter) (out system.Page[SettingItem], err error) {
	err = s.transaction(ctx, func(tx *gorm.DB, _ uint64) error {
		q := s.items(tx)
		if group := strings.TrimSpace(in.GroupName); group != "" {
			if !groupPattern.MatchString(group) {
				return system.Invalid("分组无效")
			}
			q = q.Where("group_name=?", group)
		}
		if kw := strings.TrimSpace(in.Keyword); kw != "" {
			q = q.Where("concat_ws(' ',key,name,description) ILIKE ?", "%"+kw+"%")
		}
		return system.List(q, in.Pagination, "group_name,key", &out)
	})
	return
}

type createInput struct {
	GroupName   string `json:"groupName,omitempty"`
	Key         string `json:"key" required:"true"`
	Name        string `json:"name" required:"true"`
	ValueType   string `json:"valueType" required:"true"`
	Value       string `json:"value,omitempty"`
	IsSecret    bool   `json:"isSecret,omitempty"`
	Description string `json:"description,omitempty"`
}

type patch struct {
	ID uint64 `path:"id" json:"id,string"`
	changes
	ClearValue bool `json:"clearValue,omitempty"`
}

func (s service) create(ctx context.Context, in createInput) (SettingItem, error) {
	return s.save(ctx, patch{changes: changes{
		GroupName: &in.GroupName, Key: &in.Key, Name: &in.Name, ValueType: &in.ValueType,
		Value: &in.Value, IsSecret: &in.IsSecret, Description: &in.Description,
	}}, true)
}

func (s service) patch(ctx context.Context, in patch) (SettingItem, error) {
	return s.save(ctx, in, false)
}

func (s service) save(ctx context.Context, in patch, create bool) (out SettingItem, err error) {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || p.UserID == 0 || p.UserID > math.MaxInt64 {
		return out, apperr.Unauthorized("缺少有效用户")
	}
	err = s.transaction(ctx, func(tx *gorm.DB, tid uint64) error {
		id := in.ID
		var r record
		if create {
			id = s.IDs.Next()
		} else {
			// 锁定最新记录后判断敏感状态，防止并发更新绕过敏感值保护。
			if err := s.table(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&r, "id=?", id).Error; err != nil {
				return err
			}
		}
		if err := r.apply(in); err != nil {
			return err
		}
		values := map[string]any{
			"group_name": r.GroupName, "key": r.Key, "name": r.Name,
			"value_type": r.ValueType, "value": r.Value, "description": r.Description,
			"is_secret": r.IsSecret, "updated_by": p.UserID,
		}
		if create {
			values["id"], values["scope"] = id, s.scope
			if tid != 0 {
				values["tenant_id"] = tid
			}
			if err := tx.Table("sys_settings").Create(values).Error; err != nil {
				return err
			}
		} else {
			values["updated_at"] = gorm.Expr("now()")
			if err := system.Changed(s.table(tx).Where("id=?", id).Updates(values)); err != nil {
				return err
			}
		}
		return s.items(tx).Take(&out, "id=?", id).Error
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.transaction(ctx, func(tx *gorm.DB, _ uint64) error {
		return system.Changed(s.table(tx).Where("id=?", k.ID).Delete(nil))
	})
}
