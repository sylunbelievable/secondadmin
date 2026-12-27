package dictionary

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

// Register 注册字典路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{Store: system.Store{DB: d, IDs: ids}}
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "dictionaryEnabled", Method: "GET", Path: "/api/v1/dictionaries/by-code/{code}/items", Access: httpapi.AccessAccount, Tags: []string{"dictionary"}}, s.enabled),
		httpapi.HandleNoInput(r, httpapi.Operation{ID: "dictionaryList", Method: "GET", Path: "/api/v1/dictionaries", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.list),
		httpapi.Handle(r, httpapi.Operation{ID: "dictionaryCreate", Method: "POST", Path: "/api/v1/dictionaries", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.create),
		httpapi.Handle(r, httpapi.Operation{ID: "dictionaryPatch", Method: "PATCH", Path: "/api/v1/dictionaries/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.patch),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "dictionaryRemove", Method: "DELETE", Path: "/api/v1/dictionaries/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.remove),
		httpapi.Handle(r, httpapi.Operation{ID: "dictionaryItems", Method: "GET", Path: "/api/v1/dictionaries/{id}/items", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.items),
		httpapi.Handle(r, httpapi.Operation{ID: "dictionaryCreateItem", Method: "POST", Path: "/api/v1/dictionaries/{id}/items", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.createItem),
		httpapi.Handle(r, httpapi.Operation{ID: "dictionaryPatchItem", Method: "PATCH", Path: "/api/v1/dictionaries/{id}/items/{itemId}", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.patchItem),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "dictionaryRemoveItem", Method: "DELETE", Path: "/api/v1/dictionaries/{id}/items/{itemId}", Access: httpapi.AccessTenantAdmin, Tags: []string{"dictionary"}}, s.removeItem),
	)
}

type dictionaryRecord struct {
	ID uint64 `json:"id,string"`

	Code        string `json:"code"`
	Name        string `json:"name"`
	Description string `json:"description"`
	Status      int    `json:"status"`
}

type dictionaryChanges struct {
	Code        *string `json:"code"`
	Name        *string `json:"name"`
	Description *string `json:"description"`
	Status      *int    `json:"status"`
}

func (v *dictionaryRecord) apply(c dictionaryChanges) error {
	system.Assign(&v.Code, c.Code)
	system.Assign(&v.Name, c.Name)
	system.Assign(&v.Description, c.Description)
	system.Assign(&v.Status, c.Status)

	return system.Validate(v.Status, v.Code, v.Name)
}

func (v dictionaryRecord) values() map[string]any {
	return map[string]any{

		"code":        v.Code,
		"name":        v.Name,
		"description": v.Description,
		"status":      v.Status,
	}
}

type itemRecord struct {
	ID           uint64 `json:"id,string"`
	DictionaryID uint64 `json:"dictionaryId,string"`
	Label        string `json:"label"`
	Value        string `json:"value"`
	Sort         int32  `json:"sort"`
	Status       int    `json:"status"`
	Remark       string `json:"remark"`
}

type itemChanges struct {
	Label  *string `json:"label"`
	Value  *string `json:"value"`
	Sort   *int32  `json:"sort"`
	Status *int    `json:"status"`
	Remark *string `json:"remark"`
}

func (v *itemRecord) apply(c itemChanges) error {
	system.Assign(&v.Label, c.Label)
	system.Assign(&v.Value, c.Value)
	system.Assign(&v.Sort, c.Sort)
	system.Assign(&v.Status, c.Status)
	system.Assign(&v.Remark, c.Remark)

	return system.Validate(v.Status, v.Label, v.Value)
}

func (v itemRecord) values() map[string]any {
	return map[string]any{

		"label":  v.Label,
		"value":  v.Value,
		"sort":   v.Sort,
		"status": v.Status,
		"remark": v.Remark,
	}
}

type code struct {
	Code string `path:"code"`
}

type patch struct {
	system.Key
	dictionaryChanges
}

type createItem struct {
	system.Key
	itemChanges
}

type itemKey struct {
	system.Key
	ItemID uint64 `path:"itemId" json:"itemId,string"`
}

type patchItem struct {
	itemKey
	itemChanges
}

func dictionaries(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_dictionaries") }

func items(tx *gorm.DB, id uint64) *gorm.DB {
	return system.Table(tx, "sys_dictionary_items").Where("dictionary_id=?", id)
}

func (s service) enabled(ctx context.Context, in code) (out []itemRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		q := dictionaries(tx).Select("id").Where("code=? AND status=1", in.Code)
		return system.Table(tx, "sys_dictionary_items").Where("dictionary_id IN (?) AND status=1", q).Order("sort,id").Find(&out).Error
	})
	return
}

func (s service) list(ctx context.Context) (out []dictionaryRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error { return dictionaries(tx).Order("id").Find(&out).Error })
	return
}

func (s service) create(ctx context.Context, in dictionaryChanges) (out dictionaryRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		out = dictionaryRecord{ID: s.IDs.Next(), Status: 1}
		if err := out.apply(in); err != nil {
			return err
		}
		values := out.values()
		values["tenant_id"] = tid
		values["id"] = out.ID
		return dictionaries(tx).Create(values).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patch) (out dictionaryRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		if err := dictionaries(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, "id=?", in.ID).Error; err != nil {
			return err
		}
		if err := out.apply(in.dictionaryChanges); err != nil {
			return err
		}
		values := out.values()
		values["updated_at"] = gorm.Expr("now()")
		return dictionaries(tx).Where("id=?", in.ID).Updates(values).Error
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		// 保留字典项的外键限制，仍有关联时由事务出口返回冲突。
		return system.Changed(dictionaries(tx).Where("id=?", k.ID).Delete(nil))
	})
}

// 先锁定本租户字典，再按租户和父字典双重限定字典项。
func (s service) withDictionary(ctx context.Context, id uint64, fn func(*gorm.DB, uint64) error) error {
	return s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if err := dictionaries(tx).Select("id").Clauses(clause.Locking{Strength: "KEY SHARE"}).Take(&dictionaryRecord{}, "id=?", id).Error; err != nil {
			return err
		}
		return fn(tx, tid)
	})
}

func (s service) items(ctx context.Context, k system.Key) (out []itemRecord, err error) {
	err = s.withDictionary(ctx, k.ID, func(tx *gorm.DB, _ uint64) error { return items(tx, k.ID).Order("sort,id").Find(&out).Error })
	return
}

func (s service) createItem(ctx context.Context, in createItem) (out itemRecord, err error) {
	err = s.withDictionary(ctx, in.ID, func(tx *gorm.DB, tid uint64) error {
		out = itemRecord{ID: s.IDs.Next(), DictionaryID: in.ID, Status: 1}
		if err := out.apply(in.itemChanges); err != nil {
			return err
		}
		values := out.values()
		values["id"] = out.ID
		values["tenant_id"] = tid
		values["dictionary_id"] = in.ID
		return system.Table(tx, "sys_dictionary_items").Create(values).Error
	})
	return
}

func (s service) patchItem(ctx context.Context, in patchItem) (out itemRecord, err error) {
	err = s.withDictionary(ctx, in.ID, func(tx *gorm.DB, _ uint64) error {
		if err := items(tx, in.ID).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, "id=?", in.ItemID).Error; err != nil {
			return err
		}
		if err := out.apply(in.itemChanges); err != nil {
			return err
		}
		values := out.values()
		values["updated_at"] = gorm.Expr("now()")
		return items(tx, in.ID).Where("id=?", in.ItemID).Updates(values).Error
	})
	return
}

func (s service) removeItem(ctx context.Context, k itemKey) error {
	return s.withDictionary(ctx, k.ID, func(tx *gorm.DB, _ uint64) error {
		return system.Changed(items(tx, k.ID).Where("id=?", k.ItemID).Delete(nil))
	})
}
