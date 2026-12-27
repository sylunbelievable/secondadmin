package api

import (
	"context"
	"errors"
	"strings"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

// Register 注册接口目录路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{Store: system.Store{DB: d, IDs: ids}}
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "apiEnabled", Method: "GET", Path: "/api/v1/apis", Access: httpapi.AccessTenantAdmin, Tags: []string{"api"}}, s.enabled),
		httpapi.Handle(r, httpapi.Operation{ID: "apiList", Method: "GET", Path: "/api/v1/platform/apis", Access: httpapi.AccessPlatformAdmin, Tags: []string{"api"}}, s.list),
		httpapi.Handle(r, httpapi.Operation{ID: "apiCreate", Method: "POST", Path: "/api/v1/platform/apis", Access: httpapi.AccessPlatformAdmin, Tags: []string{"api"}}, s.create),
		httpapi.Handle(r, httpapi.Operation{ID: "apiPatch", Method: "PATCH", Path: "/api/v1/platform/apis/{id}", Access: httpapi.AccessPlatformAdmin, Tags: []string{"api"}}, s.patch),
		httpapi.HandleNoOutput(r, httpapi.Operation{ID: "apiRemove", Method: "DELETE", Path: "/api/v1/platform/apis/{id}", Access: httpapi.AccessPlatformAdmin, Tags: []string{"api"}}, s.remove),
	)
}

type apiRecord struct {
	ID uint64 `json:"id,string"`

	Code        string `json:"code"`
	GroupName   string `json:"groupName"`
	Method      string `json:"method"`
	Path        string `json:"path"`
	Description string `json:"description"`
	Status      int    `json:"status"`
}

type apiChanges struct {
	Code        *string `json:"code"`
	GroupName   *string `json:"groupName"`
	Method      *string `json:"method"`
	Path        *string `json:"path"`
	Description *string `json:"description"`
	Status      *int    `json:"status"`
}

func (v *apiRecord) apply(c apiChanges) error {
	system.Assign(&v.Code, c.Code)
	system.Assign(&v.GroupName, c.GroupName)
	system.Assign(&v.Method, c.Method)
	system.Assign(&v.Path, c.Path)
	system.Assign(&v.Description, c.Description)
	system.Assign(&v.Status, c.Status)
	v.Method = strings.ToUpper(strings.TrimSpace(v.Method))
	if !strings.HasPrefix(v.Path, "/") || strings.ContainsAny(v.Path, " \r\n\t?#") {
		return system.Invalid("接口路径无效")
	}
	switch v.Method {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
	default:
		return system.Invalid("请求方法无效")
	}
	return system.Validate(v.Status, v.Code, v.Method, v.Path)
}

func (v apiRecord) values() map[string]any {
	return map[string]any{

		"code":        v.Code,
		"group_name":  v.GroupName,
		"method":      v.Method,
		"path":        v.Path,
		"description": v.Description,
		"status":      v.Status,
	}
}

type patch struct {
	system.Key
	apiChanges
}

func (s service) catalog(ctx context.Context, fn func(*gorm.DB) error) error {
	return system.MapError(s.DB.WithTx(db.WithSystemBypass(ctx, "api_catalog"), fn))
}

func (s service) enabled(ctx context.Context, in filter) (out []apiRecord, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		return in.query(tx).Where("status=1").Find(&out).Error
	})
	return
}

func (s service) list(ctx context.Context, in filter) (out []apiRecord, err error) {
	err = s.catalog(ctx, func(tx *gorm.DB) error {
		return in.query(tx).Find(&out).Error
	})
	return
}

func (s service) create(ctx context.Context, in apiChanges) (out apiRecord, err error) {
	out = apiRecord{ID: s.IDs.Next(), Status: 1}
	if err = out.apply(in); err != nil {
		return
	}
	err = s.catalog(ctx, func(tx *gorm.DB) error {

		values := out.values()
		values["id"] = out.ID
		return tx.Table("sys_apis").Create(values).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patch) (out apiRecord, err error) {
	err = s.catalog(ctx, func(tx *gorm.DB) error {

		if err := tx.Table("sys_apis").Clauses(clause.Locking{Strength: "UPDATE"}).Take(&out, "id=?", in.ID).Error; err != nil {
			return err
		}
		old := out
		if err := out.apply(in.apiChanges); err != nil {
			return err
		}

		values := out.values()
		values["updated_at"] = gorm.Expr("now()")
		if err := tx.Table("sys_apis").Where("id=?", in.ID).Updates(values).Error; err != nil {
			return err
		}
		if old.Method != out.Method || old.Path != out.Path || old.Status != out.Status {
			return invalidate(tx, in.ID)
		}
		return nil
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.catalog(ctx, func(tx *gorm.DB) error {
		// 由数据库外键阻止删除仍被引用的目录项，事务出口统一映射为冲突。
		return system.Changed(tx.Table("sys_apis").Where("id=?", k.ID).Delete(nil))
	})
}

type filter struct {
	GroupName string `query:"groupName"`
	Keyword   string `query:"keyword"`
}

func (in filter) query(tx *gorm.DB) *gorm.DB {
	q := tx.Table("sys_apis").Order("group_name,path,method,id")
	if in.GroupName != "" {
		q = q.Where("group_name=?", in.GroupName)
	}
	if in.Keyword != "" {
		q = q.Where("concat_ws(' ',code,method,path,description) ILIKE ?", "%"+in.Keyword+"%")
	}
	return q
}

// 系统旁路不绕过数据库行级安全。按租户编号顺序切换事务内租户，只通知实际引用接口的活跃租户。
func invalidate(tx *gorm.DB, id uint64) error {
	var tenants []uint64
	if err := tx.Table("sys_tenants").Where("status=1").Order("id").Pluck("id", &tenants).Error; err != nil {
		return err
	}
	for _, tid := range tenants {
		ctx := db.WithTenant(tx.Statement.Context, tid)
		if err := db.SetTxTenantRLS(ctx, tx, tid); err != nil {
			return err
		}
		var bound bool
		if err := tx.Raw("SELECT EXISTS(SELECT 1 FROM sys_role_apis WHERE tenant_id=? AND api_id=?)", tid, id).Row().Scan(&bound); err != nil {
			return err
		}
		if bound {
			if err := system.Bump(tx.WithContext(ctx), tid, "api_changed"); err != nil {
				return err
			}
		}
	}
	return nil
}
