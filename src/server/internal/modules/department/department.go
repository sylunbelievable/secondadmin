// Package department 管理租户部门树和成员统计。
package department

import (
	"context"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/validate"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

// Register 注册租户管理端的部门操作。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{system.Store{DB: d, IDs: ids}}
	op := func(id, method, suffix string) httpapi.Operation {
		return httpapi.Operation{ID: id, Method: method, Path: "/api/v1/departments" + suffix, Access: httpapi.AccessTenantAdmin, Tags: []string{"department"}}
	}
	return errors.Join(
		httpapi.Handle(r, op("deptList", "GET", ""), s.list),
		httpapi.Handle(r, op("deptCreate", "POST", ""), s.create),
		httpapi.Handle(r, op("deptPatch", "PATCH", "/{id}"), s.patch),
		httpapi.HandleNoOutput(r, op("deptRemove", "DELETE", "/{id}"), s.remove),
	)
}

type record struct {
	ID           uint64    `json:"id,string"`
	ParentID     *uint64   `json:"parentId,string"`
	Ancestors    string    `json:"ancestors"`
	Code         string    `json:"code"`
	Name         string    `json:"name"`
	LeaderUserID *uint64   `json:"leaderUserId,string"`
	LeaderName   string    `json:"leaderName"`
	Phone        string    `json:"phone"`
	Email        string    `json:"email"`
	Sort         int       `json:"sort"`
	Status       int       `json:"status"`
	UserCount    int64     `json:"userCount"`
	CreatedAt    time.Time `json:"createdAt"`
	UpdatedAt    time.Time `json:"updatedAt"`
}

type filter struct {
	Keyword string `query:"keyword"`
	Status  int    `query:"status"`
}

func departments(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_departments") }

// 负责人和直属成员都按复合租户键关联，避免逐个部门查询。
func records(tx *gorm.DB) *gorm.DB {
	return departments(tx).Select(`sys_departments.*, COALESCE(leader.display_name,'') AS leader_name,
(SELECT count(*) FROM sys_users u WHERE u.tenant_id=sys_departments.tenant_id AND u.dept_id=sys_departments.id) AS user_count`).
		Joins("LEFT JOIN sys_users leader ON leader.tenant_id=sys_departments.tenant_id AND leader.id=sys_departments.leader_user_id")
}

func (s service) list(ctx context.Context, in filter) (out []record, err error) {
	if err = validate.New().RangeInt("status", int64(in.Status), 0, 2).Err(); err != nil {
		return
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		q := records(tx)
		if in.Status != 0 {
			q = q.Where("sys_departments.status=?", in.Status)
		}
		if kw := strings.TrimSpace(in.Keyword); kw != "" {
			q = q.Where("concat_ws(' ',sys_departments.code,sys_departments.name) ILIKE ?", "%"+kw+"%")
		}
		return q.Order("sys_departments.sort,sys_departments.id").Find(&out).Error
	})
	return
}

type changes struct {
	// 省略时保留原值，空字符串分别表示移至根节点、清除负责人。
	ParentID     *string `json:"parentId,omitempty"`
	LeaderUserID *string `json:"leaderUserId,omitempty"`
	Code         *string `json:"code,omitempty"`
	Name         *string `json:"name,omitempty"`
	Phone        *string `json:"phone,omitempty"`
	Email        *string `json:"email,omitempty"`
	Sort         *int    `json:"sort,omitempty"`
	Status       *int    `json:"status,omitempty"`
}

type patch struct {
	system.Key
	changes
}

func assignID(v *validate.Validator, field string, dst **uint64, raw *string) {
	if raw == nil {
		return
	}
	if *raw == "" {
		*dst = nil
		return
	}
	id, err := strconv.ParseUint(*raw, 10, 63)
	if err != nil || id == 0 {
		v.Add(field, "编号无效")
		return
	}
	*dst = &id
}

func (r record) prefix() string { return r.Ancestors + "/" + strconv.FormatUint(r.ID, 10) }

func (r *record) apply(tx *gorm.DB, in changes) error {
	system.Assign(&r.Code, in.Code)
	system.Assign(&r.Name, in.Name)
	system.Assign(&r.Phone, in.Phone)
	system.Assign(&r.Email, in.Email)
	system.Assign(&r.Status, in.Status)
	system.Assign(&r.Sort, in.Sort)
	r.Name = strings.TrimSpace(r.Name)
	v := validate.New().Code("code", r.Code).Required("name", r.Name).Phone("phone", r.Phone).Email("email", r.Email).
		RangeInt("sort", int64(r.Sort), math.MinInt32, math.MaxInt32).RangeInt("status", int64(r.Status), 1, 2)
	assignID(v, "parentId", &r.ParentID, in.ParentID)
	assignID(v, "leaderUserId", &r.LeaderUserID, in.LeaderUserID)
	if v.HasErrors() {
		return v.Err()
	}
	if in.ParentID != nil {
		r.Ancestors = "0"
		if r.ParentID != nil {
			// 新增子节点时也要防止父路径在提交前被并发改写。
			var parent record
			err := departments(tx).Clauses(clause.Locking{Strength: "SHARE"}).Take(&parent, "id=?", *r.ParentID).Error
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return v.Add("parentId", "父部门不存在").Err()
			}
			if err != nil {
				return err
			}
			r.Ancestors = parent.prefix()
			if strings.Contains(r.Ancestors+"/", "/"+strconv.FormatUint(r.ID, 10)+"/") {
				return v.Add("parentId", "不能移至自身或下级部门").Err()
			}
		}
	}
	if in.LeaderUserID != nil && r.LeaderUserID != nil {
		var leader struct{ ID uint64 }
		err := system.Table(tx, "sys_users").Select("id").Clauses(clause.Locking{Strength: "KEY SHARE"}).Take(&leader, "id=?", *r.LeaderUserID).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return v.Add("leaderUserId", "负责人不存在").Err()
		}
		return err
	}
	return nil
}

func (r record) values() map[string]any {
	return map[string]any{"parent_id": r.ParentID, "ancestors": r.Ancestors, "code": r.Code, "name": r.Name, "leader_user_id": r.LeaderUserID, "phone": r.Phone, "email": r.Email, "sort": r.Sort, "status": r.Status}
}

func (s service) create(ctx context.Context, in changes) (out record, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		r := record{ID: s.IDs.Next(), Status: 1, Ancestors: "0"}
		if err := r.apply(tx, in); err != nil {
			return err
		}
		row := r.values()
		row["id"], row["tenant_id"] = r.ID, tid
		if err := departments(tx).Create(row).Error; err != nil {
			return err
		}
		return records(tx).Take(&out, "sys_departments.id=?", r.ID).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patch) (out record, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		lock := clause.Locking{Strength: "UPDATE"}
		if in.ParentID != nil {
			// 先按固定顺序锁定本租户的整棵树，再读取最新路径，串行化相向移动。
			var ids []uint64
			if err := departments(tx).Clauses(lock).Order("id").Pluck("id", &ids).Error; err != nil {
				return err
			}
		}
		var r record
		if err := departments(tx).Clauses(lock).Take(&r, "id=?", in.ID).Error; err != nil {
			return err
		}
		old := r.prefix()
		if err := r.apply(tx, in.changes); err != nil {
			return err
		}
		row := r.values()
		row["updated_at"] = gorm.Expr("now()")
		if err := departments(tx).Where("id=?", r.ID).Updates(row).Error; err != nil {
			return err
		}
		if next := r.prefix(); next != old {
			// 只替换完整路径段，保留子树内部层次，避免误改编号前缀相同的兄弟节点。
			if err := departments(tx).Where("(ancestors=? OR ancestors LIKE ?)", old, old+"/%").Updates(map[string]any{
				"ancestors": gorm.Expr("? || substr(ancestors, ?)", next, len(old)+1), "updated_at": gorm.Expr("now()"),
			}).Error; err != nil {
				return err
			}
		}
		return records(tx).Take(&out, "sys_departments.id=?", in.ID).Error
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		// 行锁阻止新增外键引用，检查与删除在同一事务内完成。
		if err := departments(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Take(&record{}, "id=?", k.ID).Error; err != nil {
			return err
		}
		for _, q := range []*gorm.DB{departments(tx).Where("parent_id=?", k.ID), system.Table(tx, "sys_users").Where("dept_id=?", k.ID)} {
			var n int64
			if err := q.Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				return apperr.Conflict("CONFLICT", "请先移除子部门和部门成员")
			}
		}
		return system.Changed(departments(tx).Where("id=?", k.ID).Delete(nil))
	})
}
