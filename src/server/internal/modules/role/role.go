package role

import (
	"context"
	"errors"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

// Register 注册角色路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{Store: system.Store{DB: d, IDs: ids}}
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "roleList", Method: "GET", Path: "/api/v1/roles", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.list),
		httpapi.Handle(r, httpapi.Operation{ID: "roleCreate", Method: "POST", Path: "/api/v1/roles", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.create),
		httpapi.Handle(r, httpapi.Operation{ID: "roleDetail", Method: "GET", Path: "/api/v1/roles/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.detail),
		httpapi.Handle(r, httpapi.Operation{ID: "rolePatch", Method: "PATCH", Path: "/api/v1/roles/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.patch),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "roleRemove", Method: "DELETE", Path: "/api/v1/roles/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.remove),
		httpapi.Handle(r, httpapi.Operation{ID: "roleMenus", Method: "GET", Path: "/api/v1/roles/{id}/menus", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.menus),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "roleSetMenus", Method: "PUT", Path: "/api/v1/roles/{id}/menus", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.setMenus),
		httpapi.Handle(r, httpapi.Operation{ID: "roleApis", Method: "GET", Path: "/api/v1/roles/{id}/apis", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.apis),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "roleSetAPIs", Method: "PUT", Path: "/api/v1/roles/{id}/apis", Access: httpapi.AccessTenantAdmin, Tags: []string{"role"}}, s.setAPIs),
	)
}

type roleRecord struct {
	ID          uint64 `json:"id,string"`
	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      int    `json:"status"`
}

type changes struct {
	Code        *string `json:"code"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Status      *int    `json:"status"`
}

type patch struct {
	system.Key
	changes
}

func (v *roleRecord) apply(c changes) error {
	system.Assign(&v.Code, c.Code)
	system.Assign(&v.Name, c.Name)
	system.Assign(&v.Description, c.Description)
	system.Assign(&v.Status, c.Status)
	return system.Validate(v.Status, v.Code, v.Name)
}

func roles(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_roles") }

func (s service) list(ctx context.Context, in system.Filter) (out system.Page[roleRecord], err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		return system.List(in.Apply(roles(tx), "concat_ws(' ',code,name)"), in.Pagination, "id", &out)
	})
	return
}

func (s service) detail(ctx context.Context, k system.Key) (out roleRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error { return roles(tx).Take(&out, "id=?", k.ID).Error })
	return
}

func (s service) create(ctx context.Context, in changes) (out roleRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		out = roleRecord{ID: s.IDs.Next(), Status: 1}
		if err := out.apply(in); err != nil {
			return err
		}
		return roles(tx).Create(map[string]any{"tenant_id": tid, "id": out.ID, "code": out.Code, "name": out.Name, "description": out.Description, "status": out.Status}).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patch) (out roleRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if err := roles(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, "id=?", in.ID).Error; err != nil {
			return err
		}
		old := out.Status
		if err := out.apply(in.changes); err != nil {
			return err
		}
		if err := roles(tx).Where("id=?", in.ID).Updates(map[string]any{"code": out.Code, "name": out.Name, "description": out.Description, "status": out.Status, "updated_at": gorm.Expr("now()")}).Error; err != nil {
			return err
		}
		if old != out.Status {
			return system.Bump(tx, tid, "role_status")
		}
		return nil
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if err := system.Changed(roles(tx).Where("id=?", k.ID).Delete(nil)); err != nil {
			return err
		}
		return system.Bump(tx, tid, "role_deleted")
	})
}

type menuBindings struct {
	MenuIDs []string `json:"menuIds" required:"true"`
}

type apiBindings struct {
	APIIDs []string `json:"apiIds" required:"true"`
}

type setMenus struct {
	system.Key
	menuBindings
}

type setAPIs struct {
	system.Key
	apiBindings
}

type binding struct{ table, column, catalog string }

var menus = binding{"sys_role_menus", "menu_id", "sys_menus"}
var apis = binding{"sys_role_apis", "api_id", "sys_apis"}

func (s service) menus(ctx context.Context, k system.Key) (out menuBindings, err error) {
	out.MenuIDs, err = s.bound(ctx, k.ID, menus)
	return
}

func (s service) apis(ctx context.Context, k system.Key) (out apiBindings, err error) {
	out.APIIDs, err = s.bound(ctx, k.ID, apis)
	return
}

func (s service) setMenus(ctx context.Context, in setMenus) error {
	return s.replace(ctx, in.ID, menus, in.MenuIDs)
}

func (s service) setAPIs(ctx context.Context, in setAPIs) error {
	return s.replace(ctx, in.ID, apis, in.APIIDs)
}

func (s service) bound(ctx context.Context, id uint64, b binding) ([]string, error) {
	ids := []string{}
	err := s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		if err := roles(tx).Take(&roleRecord{}, "id=?", id).Error; err != nil {
			return err
		}
		return system.Table(tx, b.table).Where("role_id=?", id).Order(b.column).Pluck(b.column, &ids).Error
	})
	return ids, err
}

func (s service) replace(ctx context.Context, id uint64, b binding, raw []string) error {
	return s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		// 锁定本租户角色，串行化同一角色的授权替换，校验完全部目标才删除旧绑定。
		if err := roles(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&roleRecord{}, "id=?", id).Error; err != nil {
			return err
		}
		ids, err := system.IDs(raw)
		if err != nil {
			return err
		}
		if err := system.Verify(tx.Table(b.catalog), ids); err != nil {
			return err
		}
		if err := system.Table(tx, b.table).Where("role_id=?", id).Delete(nil).Error; err != nil {
			return err
		}
		rows := make([]map[string]any, 0, len(ids))
		for _, v := range ids {
			rows = append(rows, map[string]any{"tenant_id": tid, "role_id": id, b.column: v})
		}
		if len(rows) > 0 {
			if err := system.Table(tx, b.table).Create(&rows).Error; err != nil {
				return err
			}
		}
		// 菜单直接从主库读取，只有接口授权参与策略缓存。
		if b == apis {
			return system.Bump(tx, tid, "role_apis")
		}
		return nil
	})
}
