package menu

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

// Register 注册菜单路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{Store: system.Store{DB: d, IDs: ids}}
	return errors.Join(
		httpapi.HandleNoInput(r, httpapi.Operation{ID: "menuTree", Method: "GET", Path: "/api/v1/menus/tree", Access: httpapi.AccessAccount, Tags: []string{"menu"}}, s.tree),
		httpapi.HandleNoInput(r, httpapi.Operation{ID: "menuEnabled", Method: "GET", Path: "/api/v1/menus", Access: httpapi.AccessTenantAdmin, Tags: []string{"menu"}}, s.enabled),
		httpapi.HandleNoInput(r, httpapi.Operation{ID: "menuList", Method: "GET", Path: "/api/v1/platform/menus", Access: httpapi.AccessPlatformAdmin, Tags: []string{"menu"}}, s.list),
		httpapi.Handle(r, httpapi.Operation{ID: "menuCreate", Method: "POST", Path: "/api/v1/platform/menus", Access: httpapi.AccessPlatformAdmin, Tags: []string{"menu"}}, s.create),
		httpapi.Handle(r, httpapi.Operation{ID: "menuPatch", Method: "PATCH", Path: "/api/v1/platform/menus/{id}", Access: httpapi.AccessPlatformAdmin, Tags: []string{"menu"}}, s.patch),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "menuRemove", Method: "DELETE", Path: "/api/v1/platform/menus/{id}", Access: httpapi.AccessPlatformAdmin, Tags: []string{"menu"}}, s.remove),
	)
}

type menuRecord struct {
	ID         uint64        `json:"id,string"`
	ParentID   *uint64       `json:"parentId,string"`
	Children   []*menuRecord `json:"children,omitempty" gorm:"-"`
	Code       string        `json:"code"`
	Name       string        `json:"name"`
	Type       int16         `json:"type"`
	Path       string        `json:"path"`
	Component  string        `json:"component"`
	Icon       string        `json:"icon"`
	Permission string        `json:"permission"`
	Sort       int32         `json:"sort"`
	Visible    bool          `json:"visible"`
	Status     int           `json:"status"`
}

type menuChanges struct {
	ParentID   parentChange `json:"parentId"`
	Code       *string      `json:"code"`
	Name       *string      `json:"name"`
	Type       *int16       `json:"type"`
	Path       *string      `json:"path"`
	Component  *string      `json:"component"`
	Icon       *string      `json:"icon"`
	Permission *string      `json:"permission"`
	Sort       *int32       `json:"sort"`
	Visible    *bool        `json:"visible"`
	Status     *int         `json:"status"`
}

func (v *menuRecord) apply(c menuChanges) error {
	system.Assign(&v.Code, c.Code)
	system.Assign(&v.Name, c.Name)
	system.Assign(&v.Type, c.Type)
	if v.Type < 1 || v.Type > 3 {
		return system.Invalid("菜单类型必须为目录、菜单或按钮")
	}
	system.Assign(&v.Path, c.Path)
	system.Assign(&v.Component, c.Component)
	system.Assign(&v.Icon, c.Icon)
	system.Assign(&v.Permission, c.Permission)
	system.Assign(&v.Sort, c.Sort)
	system.Assign(&v.Visible, c.Visible)
	system.Assign(&v.Status, c.Status)
	if c.ParentID == "root" {
		v.ParentID = nil
	} else if c.ParentID != "" {
		id, err := strconv.ParseUint(string(c.ParentID), 10, 63)
		if err != nil || id == 0 {
			return system.Invalid("父菜单编号无效")
		}
		v.ParentID = &id
	}
	return system.Validate(v.Status, v.Code, v.Name)
}

func (v menuRecord) values() map[string]any {
	return map[string]any{
		"parent_id":  v.ParentID,
		"code":       v.Code,
		"name":       v.Name,
		"type":       v.Type,
		"path":       v.Path,
		"component":  v.Component,
		"icon":       v.Icon,
		"permission": v.Permission,
		"sort":       v.Sort,
		"visible":    v.Visible,
		"status":     v.Status,
	}
}

type patch struct {
	system.Key
	menuChanges
}

func (s service) catalog(ctx context.Context, fn func(*gorm.DB) error) error {
	return system.MapError(s.DB.WithTx(db.WithSystemBypass(ctx, "menu_catalog"), fn))
}

func (s service) enabled(ctx context.Context) (out []menuRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		return tx.Table("sys_menus").Where("status=1").Order("sort,id").Find(&out).Error
	})
	return
}

func (s service) list(ctx context.Context) (out []menuRecord, err error) {
	err = s.catalog(ctx, func(tx *gorm.DB) error {
		return tx.Table("sys_menus").Order("sort,id").Find(&out).Error
	})
	return
}

func (s service) create(ctx context.Context, in menuChanges) (out menuRecord, err error) {
	out = menuRecord{ID: s.IDs.Next(), Status: 1, Visible: true, Type: 1}
	if err = out.apply(in); err != nil {
		return
	}
	err = s.catalog(ctx, func(tx *gorm.DB) error {
		if err := lockTree(tx); err != nil {
			return err
		}
		if err := out.checkParent(tx); err != nil {
			return err
		}
		values := out.values()
		values["id"] = out.ID
		return tx.Table("sys_menus").Create(values).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patch) (out menuRecord, err error) {
	err = s.catalog(ctx, func(tx *gorm.DB) error {
		if err := lockTree(tx); err != nil {
			return err
		}
		if err := tx.Table("sys_menus").Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, "id=?", in.ID).Error; err != nil {
			return err
		}

		if err := out.apply(in.menuChanges); err != nil {
			return err
		}
		if err := out.checkParent(tx); err != nil {
			return err
		}
		values := out.values()
		values["updated_at"] = gorm.Expr("now()")
		if err := tx.Table("sys_menus").Where("id=?", in.ID).Updates(values).Error; err != nil {
			return err
		}

		return nil
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.catalog(ctx, func(tx *gorm.DB) error {
		// 由数据库外键阻止删除仍被引用的目录项，事务出口统一映射为冲突。
		return system.Changed(tx.Table("sys_menus").Where("id=?", k.ID).Delete(nil))
	})
}

// 区分未传父节点和显式传空，后者表示移到根层级。
type parentChange string

// UnmarshalJSON 仅接受字符串编号或空值。
func (p *parentChange) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		*p = "root"
		return nil
	}
	var v string
	if err := json.Unmarshal(raw, &v); err != nil {
		return err
	}
	if v == "" || v == "root" {
		return system.Invalid("父菜单编号无效")
	}
	*p = parentChange(v)
	return nil
}

// 先获取事务级树锁再读父链，使并发改挂在同一顺序下校验并提交。
func lockTree(tx *gorm.DB) error {
	return tx.Exec("SELECT pg_advisory_xact_lock(hashtext('sys_menus_tree'))").Error
}

func (v menuRecord) checkParent(tx *gorm.DB) error {
	seen := map[uint64]bool{v.ID: true}
	for p := v.ParentID; p != nil; {
		if seen[*p] {
			return system.Invalid("菜单不能形成循环")
		}
		seen[*p] = true
		var parent menuRecord
		err := tx.Table("sys_menus").Select("parent_id").Take(&parent, "id=?", *p).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return system.Invalid("父菜单不存在")
		}
		if err != nil {
			return err
		}
		p = parent.ParentID
	}
	return nil
}

func (s service) tree(ctx context.Context) ([]*menuRecord, error) {
	roots := []*menuRecord{}
	err := s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		uid, ok := logger.UserIDFromContext(ctx)
		if !ok || uid == 0 {
			return apperr.Unauthorized("")
		}
		// 每一段角色关联都同时匹配租户，避免跨租户合并同名角色。
		var nodes []*menuRecord
		if err := tx.Raw(`SELECT DISTINCT m.* FROM sys_user_roles ur
 JOIN sys_roles r ON r.tenant_id=ur.tenant_id AND r.id=ur.role_id AND r.status=1
 JOIN sys_role_menus rm ON rm.tenant_id=r.tenant_id AND rm.role_id=r.id
 JOIN sys_menus m ON m.id=rm.menu_id AND m.status=1
 WHERE ur.tenant_id=? AND ur.user_id=? ORDER BY m.sort,m.id`, tid, uid).Scan(&nodes).Error; err != nil {
			return err
		}
		index := make(map[uint64]*menuRecord, len(nodes))
		for _, v := range nodes {
			index[v.ID] = v
		}
		for _, v := range nodes {
			if v.ParentID != nil && index[*v.ParentID] != nil {
				parent := index[*v.ParentID]
				parent.Children = append(parent.Children, v)
			} else {
				roots = append(roots, v)
			}
		}
		return nil
	})
	return roots, err
}
