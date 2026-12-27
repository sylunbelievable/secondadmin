package system

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/authz"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
)

// Store 封装系统管理模块共用的主库与编号生成器。
type Store struct {
	DB  *db.DB
	IDs *idgen.Generator
}

// Tenant 只信任认证上下文，拒绝缺失租户的请求，并关闭继承的系统旁路。
func (s Store) Tenant(ctx context.Context, fn func(*gorm.DB, uint64) error) error {
	tid, ok := db.TenantFromContext(ctx)
	if !ok || tid > math.MaxInt64 {
		return apperr.Unauthorized("缺少有效租户")
	}
	ctx = db.WithSystemBypass(ctx, "")
	return MapError(s.DB.WithTx(ctx, func(tx *gorm.DB) error { return fn(tx, tid) }))
}

// Table 在主库事务内显式添加租户条件，与数据库行级安全共同隔离数据。
func Table(tx *gorm.DB, name string) *gorm.DB {
	return tx.Table(name).Scopes(db.TenantScope(tx.Statement.Context))
}

// MapError 同时处理原始数据库错误与框架翻译后的错误，外键限制不泄露关联记录。
func MapError(err error) error {
	var pg *pgconn.PgError
	errors.As(err, &pg)
	switch {
	case errors.Is(err, gorm.ErrRecordNotFound), errors.Is(err, sql.ErrNoRows):
		return apperr.NotFound("记录不存在")
	case errors.Is(err, gorm.ErrDuplicatedKey), pg != nil && pg.Code == "23505":
		return apperr.Conflict("CONFLICT", "唯一字段重复")
	case errors.Is(err, gorm.ErrForeignKeyViolated), pg != nil && pg.Code == "23503":
		return apperr.Conflict("CONFLICT", "存在外键引用，请先解除关联")
	}
	return err
}

// Changed 检查更新或删除是否命中当前范围内的记录。
func Changed(r *gorm.DB) error {
	if r.Error == nil && r.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return r.Error
}

// Bump 在授权事务内递增策略版本并写入发件箱，任一步失败均回滚。
func Bump(tx *gorm.DB, tid uint64, reason string) error {
	event := authz.AuthzChangedEvent{TenantID: tid, Reason: reason}
	if err := tx.Raw("UPDATE sys_tenants SET policy_version=policy_version+1,updated_at=now() WHERE id=? RETURNING policy_version", tid).Row().Scan(&event.PolicyVersion); err != nil {
		return err
	}
	payload, err := json.Marshal(event)
	if err != nil {
		return err
	}
	_, err = queue.WriteOutbox(tx.Statement.Context, tx, queue.Envelope{Subject: authz.EventAuthzChanged, TenantID: &tid, Payload: payload})
	return err
}

// IDs 校验字符串编号并按固定顺序去重，避免批量加锁顺序不一致。
func IDs(raw []string) ([]uint64, error) {
	if len(raw) > 10000 {
		return nil, Invalid("关联数量过多")
	}
	ids := make([]uint64, len(raw))
	for i, v := range raw {
		id, err := strconv.ParseUint(v, 10, 63)
		if err != nil || id == 0 {
			return nil, Invalid("无效编号")
		}
		ids[i] = id
	}
	slices.Sort(ids)
	return slices.Compact(ids), nil
}

// Verify 先锁定所有关联目标，再替换绑定。租户表必须传入已限定租户的查询。
func Verify(q *gorm.DB, ids []uint64) error {
	if len(ids) == 0 {
		return nil
	}
	var found []uint64
	if err := q.Where("id IN ?", ids).Order("id").Clauses(clause.Locking{Strength: "KEY SHARE"}).Pluck("id", &found).Error; err != nil {
		return err
	}
	if len(found) != len(ids) {
		return Invalid("关联目标不存在")
	}
	return nil
}

// Invalid 返回参数校验错误。
func Invalid(msg string) error { return apperr.BadRequest("BAD_REQUEST", msg) }

// Validate 检查状态与必填文本。
func Validate(status int, fields ...string) error {
	if status != 1 && status != 2 {
		return Invalid("状态必须为 1 或 2")
	}
	for _, v := range fields {
		if strings.TrimSpace(v) == "" {
			return Invalid("必填字段不能为空")
		}
	}
	return nil
}

// Assign 仅覆盖请求明确指定的字段，保留零值。
func Assign[T any](dst *T, src *T) {
	if src != nil {
		*dst = *src
	}
}

// Key 从路径读取记录编号。
type Key struct {
	ID uint64 `path:"id" json:"id,string"`
}

// Pagination 描述分页参数。
type Pagination struct {
	Page     int `query:"page"`
	PageSize int `query:"pageSize"`
}

// Page 返回分页数据和总数。
type Page[T any] struct {
	Items    []T   `json:"items"`
	Total    int64 `json:"total"`
	Page     int   `json:"page"`
	PageSize int   `json:"pageSize"`
}

// List 控制分页上限并复用相同过滤条件。
func List[T any](q *gorm.DB, p Pagination, order string, out *Page[T]) error {
	if p.Page == 0 {
		p.Page = 1
	}
	if p.PageSize == 0 {
		p.PageSize = 20
	}
	if p.Page < 1 || p.PageSize < 1 || p.PageSize > 200 || p.Page > math.MaxInt/p.PageSize {
		return Invalid("分页参数无效")
	}
	*out = Page[T]{Items: []T{}, Page: p.Page, PageSize: p.PageSize}
	if err := q.Session(&gorm.Session{}).Count(&out.Total).Error; err != nil {
		return err
	}
	return q.Order(order).Offset((p.Page - 1) * p.PageSize).Limit(p.PageSize).Find(&out.Items).Error
}

// Filter 统一用户与角色列表的筛选条件。
type Filter struct {
	Pagination
	Keyword string `query:"keyword"`
	Status  *int   `query:"status"`
}

// Apply 按状态和关键词过滤，字段表达式由模块固定提供。
func (f Filter) Apply(q *gorm.DB, expr string) *gorm.DB {
	if f.Status != nil {
		q = q.Where("status=?", *f.Status)
	}
	if f.Keyword != "" {
		q = q.Where(expr+" ILIKE ?", "%"+f.Keyword+"%")
	}
	return q
}
