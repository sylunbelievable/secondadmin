// Package job 提供租户任务查询、入队和失败重放。
package job

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

// JobItem 表示一次任务执行，重放来源指向上一次执行。
type JobItem struct {
	ID        string          `json:"id"`
	TenantID  uint64          `json:"tenantId,string"`
	Kind      string          `json:"kind"`
	IdemKey   string          `json:"idemKey"`
	Status    string          `json:"status"`
	Payload   json.RawMessage `json:"payload" gorm:"type:jsonb"`
	Result    json.RawMessage `json:"result" gorm:"type:jsonb"`
	Attempts  int             `json:"attempts"`
	StreamSeq int64           `json:"streamSeq"`
	LastError string          `json:"lastError"`
	ReplayOf  *string         `json:"replayOf"`
	CreatedAt time.Time       `json:"createdAt"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

type service struct{ system.Store }
type key struct {
	ID string `path:"id"`
}
type filter struct {
	system.Pagination
	Status  string `query:"status"`
	Kind    string `query:"kind"`
	Keyword string `query:"keyword"`
}

const table = "sys_async_jobs"

// Register 将查询和重放统一交给租户管理员权限中间件保护。
func Register(r *httpapi.Registry, d *db.DB) error {
	s := service{system.Store{DB: d}}
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "jobExportUsers", Method: "POST", Path: "/api/v1/jobs/exports/users", Access: httpapi.AccessTenantAdmin, Tags: []string{"job"}}, s.exportUsers),
		httpapi.Handle(r, httpapi.Operation{ID: "jobList", Method: "GET", Path: "/api/v1/jobs", Access: httpapi.AccessTenantAdmin, Tags: []string{"job"}}, s.list),
		httpapi.Handle(r, httpapi.Operation{ID: "jobGet", Method: "GET", Path: "/api/v1/jobs/{id}", Access: httpapi.AccessTenantAdmin, Tags: []string{"job"}}, s.get),
		httpapi.Handle(r, httpapi.Operation{ID: "jobReplay", Method: "POST", Path: "/api/v1/jobs/{id}/replay", Access: httpapi.AccessTenantAdmin, Tags: []string{"job"}}, s.replay),
	)
}

// 只读事务绑定当前租户，再显式限定查询范围，特权连接也不能跨租户读取。
func (s service) read(ctx context.Context, fn func(*gorm.DB) error) error {
	if _, ok := db.TenantFromContext(ctx); !ok {
		return apperr.Unauthorized("缺少有效租户")
	}
	ctx = db.WithSystemBypass(ctx, "")
	return system.MapError(s.DB.WithReadTx(ctx, func(tx *gorm.DB) error {
		return fn(system.Table(tx, table))
	}))
}

func (s service) list(ctx context.Context, in filter) (out system.Page[JobItem], err error) {
	switch in.Status {
	case "", "pending", "running", "failed", "succeeded", "dead_letter":
	default:
		return out, system.Invalid("任务状态无效")
	}
	if in.PageSize > 100 {
		return out, system.Invalid("每页最多 100 条")
	}
	err = s.read(ctx, func(q *gorm.DB) error {
		if in.Status != "" {
			q = q.Where("status = ?", in.Status)
		}
		if in.Kind != "" {
			q = q.Where("kind = ?", in.Kind)
		}
		if in.Keyword != "" {
			pattern := "%" + in.Keyword + "%"
			q = q.Where("(idem_key ILIKE ? OR last_error ILIKE ?)", pattern, pattern)
		}
		return system.List(q, in.Pagination, "created_at DESC, id DESC", &out)
	})
	return
}

func (s service) get(ctx context.Context, in key) (out JobItem, err error) {
	id, err := uuid.Parse(in.ID)
	if err != nil {
		return out, system.Invalid("任务编号无效")
	}
	err = s.read(ctx, func(q *gorm.DB) error { return q.Where("id = ?", id).Take(&out).Error })
	return
}

func (s service) replay(ctx context.Context, in key) (out JobItem, err error) {
	id, err := uuid.Parse(in.ID)
	if err != nil {
		return out, system.Invalid("任务编号无效")
	}
	// 在主库租户事务内锁定来源行，跨租户编号与不存在的编号均返回未找到。
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		var src JobItem
		if err := system.Table(tx, table).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id = ?", id).Take(&src).Error; err != nil {
			return err
		}
		// 锁定后只允许失败或死信任务重放，拒绝重复投递在途或已成功的任务。
		if src.Status != "failed" && src.Status != "dead_letter" {
			return apperr.Conflict("CONFLICT", "仅失败或死信任务可以重放")
		}
		var active int64
		if err := system.Table(tx, table).Where("replay_of = ? AND status IN ('pending','running','succeeded')", src.ID).Count(&active).Error; err != nil {
			return err
		}
		if active != 0 {
			return apperr.Conflict("CONFLICT", "已有在途或成功的重放任务")
		}
		// 并发插入触发唯一约束时，租户事务统一将 23505 映射为冲突。
		base := src.IdemKey
		if src.ReplayOf != nil {
			// 只移除本次执行生成的后缀，保留业务键自身的分隔符。
			base = strings.TrimSuffix(base, "#replay:"+src.ID[:8])
		}
		var e error
		out, e = enqueue(tx.Statement.Context, tx, tid, src.Kind, base, src.Payload, &src.ID)
		return e
	})
	return
}

// EnqueueJob 在调用方的租户事务中创建任务及发件箱事件，调用方须在出错时回滚事务。
func EnqueueJob(ctx context.Context, tx *gorm.DB, tenantID uint64, kind, idemKey string, payload any) (JobItem, error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return JobItem{}, err
	}
	return enqueue(ctx, tx, tenantID, kind, idemKey, raw, nil)
}

func enqueue(ctx context.Context, tx *gorm.DB, tid uint64, kind, base string, payload json.RawMessage, source *string) (JobItem, error) {
	if tenant, ok := db.TenantFromContext(ctx); !ok {
		return JobItem{}, db.ErrTenantRequired
	} else if tenant != tid {
		return JobItem{}, db.ErrTenantMismatch
	}
	// 队列的持久消费者名称只允许单段，保留业务类型并防止别名冲突。
	subjectKind := kind
	if kind == exportSubject {
		return JobItem{}, system.Invalid("任务类型为队列保留名称")
	}
	if kind == JobKindExportUsersCSV {
		subjectKind = exportSubject
	}
	if kind == "" || strings.ContainsAny(subjectKind, ".*>/\\ \t\r\n") || strings.TrimSpace(base) == "" || strings.ContainsAny(base, "\r\n") {
		return JobItem{}, system.Invalid("任务类型或幂等键无效")
	}
	// 每次执行分配新任务编号，重放后缀仅用于满足表内唯一约束，消费者始终收到原业务幂等键。
	id := uuid.NewString()
	key := base
	headers := map[string]string{queue.HeaderJobID: id, queue.HeaderIdemKey: base}
	if source != nil {
		key = fmt.Sprintf("%s#replay:%s", base, id[:8])
		headers["X-Replay-Of"] = *source
	}
	var item JobItem
	err := tx.WithContext(ctx).Raw(`INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status,payload,replay_of)
 VALUES(?,?,?,?,'pending',?::jsonb,?) RETURNING *`, id, tid, kind, key, string(payload), source).Scan(&item).Error
	if err != nil {
		return JobItem{}, err
	}
	// 新消息编号独立于任务编号，发件箱与任务使用同一事务，提交后才能投递。
	_, err = queue.WriteOutbox(ctx, tx, queue.Envelope{ID: uuid.New(), TenantID: &tid, Subject: "jobs.ready." + subjectKind, Payload: payload, Headers: headers})
	if err != nil {
		return JobItem{}, err
	}
	return item, nil
}

// SetResult 将结果写入指定租户的任务，拒绝覆盖其他租户的上下文。
func SetResult(ctx context.Context, d *db.DB, tenantID uint64, jobID uuid.UUID, result any) error {
	if tid, ok := db.TenantFromContext(ctx); ok && tid != tenantID {
		return db.ErrTenantMismatch
	}
	return (system.Store{DB: d}).Tenant(db.WithTenant(ctx, tenantID), func(tx *gorm.DB, tid uint64) error {
		return setResult(tx, tid, jobID, result)
	})
}

// 与文件登记和收件箱共用调用方事务。
func setResult(tx *gorm.DB, tid uint64, id uuid.UUID, result any) error {
	data, err := json.Marshal(result)
	if err != nil {
		return err
	}
	return system.Changed(tx.Exec("UPDATE sys_async_jobs SET result=?::jsonb,updated_at=now() WHERE tenant_id=? AND id=?", string(data), tid, id))
}
