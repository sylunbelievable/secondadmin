package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
)

// TryConsumeInbox 与业务修改共用事务，回滚时同步撤销去重标记。
func TryConsumeInbox(ctx context.Context, tx *gorm.DB, consumer string, eventID uuid.UUID, tenantID *uint64) (bool, error) {
	result := tx.WithContext(ctx).Exec(`INSERT INTO sys_inbox_events(consumer,event_id,tenant_id) VALUES(?,?,?)
 ON CONFLICT (consumer,event_id) DO NOTHING`, consumer, eventID, tenantID)
	return result.RowsAffected == 1, result.Error
}

// JobMeta 包含已校验的租户与本次投递信息。
type JobMeta struct {
	JobID                             uuid.UUID
	TenantID                          uint64
	Kind, IdemKey, RequestID, TraceID string
	NumDelivered, StreamSeq           uint64
}

// JobHandler 接收已解码的任务负载。
type JobHandler[T any] func(context.Context, JobMeta, T) error

type permanent struct{ error }

func (p permanent) Unwrap() error { return p.error }

// PermanentError 标记不可重试的业务失败。
func PermanentError(err error) error {
	if err == nil {
		return nil
	}
	return permanent{err}
}

// Worker 为每种任务维护独立的拉取循环。
type Worker struct {
	c        *Client
	db       *gorm.DB
	handlers map[string]JobHandler[[]byte]
}

// NewWorker 使用主库核验任务并写入死信。
func NewWorker(c *Client, primary *gorm.DB) *Worker {
	return &Worker{c, primary, make(map[string]JobHandler[[]byte])}
}

// Register 在启动前注册，每个任务类型只允许一个处理函数。
func Register[T any](w *Worker, kind string, fn JobHandler[T]) error {
	if !validKind(kind) || fn == nil || w.handlers[kind] != nil {
		return errors.New("invalid or duplicate job handler")
	}
	w.handlers[kind] = func(ctx context.Context, m JobMeta, data []byte) error {
		var payload T
		if err := json.Unmarshal(data, &payload); err != nil {
			return PermanentError(err)
		}
		return fn(ctx, m, payload)
	}
	return nil
}

// Run 先订阅超限通知；停机时停止拉取并等待在途任务及续期协程退出。
func (w *Worker) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	var wg sync.WaitGroup
	defer wg.Wait()
	defer stop()
	stream, err := w.c.js.Stream(ctx, "JOBS")
	if err != nil {
		return err
	}
	sub, err := w.c.js.CreateOrUpdateConsumer(ctx, "ADVISORIES", jetstream.ConsumerConfig{Durable: "jobs-archive", FilterSubject: advisorySubject, AckPolicy: jetstream.AckExplicitPolicy})
	if err != nil {
		return err
	}
	wg.Go(func() { w.advisories(ctx, sub, stream) })
	for kind, handler := range w.handlers {
		consumer, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			Durable: kind, FilterSubject: "jobs.ready." + kind, AckPolicy: jetstream.AckExplicitPolicy, AckWait: w.c.cfg.AckWait, MaxDeliver: w.c.cfg.MaxDeliver})
		if err != nil {
			return err
		}
		wg.Go(func() {
			for ctx.Err() == nil {
				msg, err := consumer.Next(jetstream.FetchContext(ctx))
				if err != nil {
					if ctx.Err() != nil {
						return
					}
					if !errors.Is(err, nats.ErrTimeout) {
						w.c.log.Warn("任务拉取失败", zap.Error(err))
						select {
						case <-ctx.Done():
							return
						case <-time.After(time.Second):
						}
					}
					continue
				}
				if err := w.process(context.WithoutCancel(ctx), msg, kind, handler); err != nil {
					w.c.log.Error("任务确认失败", zap.Error(err))
				}
			}
		})
	}
	<-ctx.Done()
	return nil
}

func (w *Worker) process(ctx context.Context, msg jetstream.Msg, kind string, handler JobHandler[[]byte]) error {
	md, err := msg.Metadata()
	if err != nil {
		return err
	}
	h := msg.Headers()
	m := JobMeta{Kind: kind, StreamSeq: md.Sequence.Stream, NumDelivered: md.NumDelivered, IdemKey: h.Get(HeaderIdemKey), RequestID: h.Get(HeaderRequestID), TraceID: h.Get(HeaderTraceID)}
	err = w.execute(ctx, msg, &m, handler)
	if err == nil {
		return msg.Ack()
	}
	if errors.Is(err, errJobCommit) || !errors.As(err, new(permanent)) && m.NumDelivered < uint64(w.c.cfg.MaxDeliver) {
		return msg.NakWithDelay(backoffWithJitter(m.NumDelivered))
	}
	if err = w.deadLetter(ctx, m, msg, err); err != nil {
		return err
	}
	return msg.Term()
}

func (w *Worker) execute(ctx context.Context, msg jetstream.Msg, m *JobMeta, handler JobHandler[[]byte]) error {
	// 从查库到提交成功状态持续续期，确认消息前等待最后一次续期完成。
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		ticker := time.NewTicker(max(time.Nanosecond, w.c.cfg.AckWait/3))
		defer ticker.Stop()
		for {
			select {
			case <-done:
				return
			case <-ticker.C:
				if err := msg.InProgress(); err != nil {
					w.c.log.Warn("任务续期失败", zap.Error(err))
				}
			}
		}
	})
	defer wg.Wait()
	defer close(done)
	h := msg.Headers()
	tenant, err := strconv.ParseUint(h.Get(HeaderTenantID), 10, 63)
	if err != nil || tenant == 0 || len(h.Values(HeaderTenantID)) != 1 {
		return PermanentError(db.ErrTenantRequired)
	}
	m.TenantID = tenant
	if values := h.Values(HeaderJobID); len(values) > 0 {
		id, err := uuid.Parse(values[0])
		if len(values) != 1 || err != nil || id == uuid.Nil {
			return PermanentError(errors.New("invalid job id"))
		}
		m.JobID = id
		// 原子抢占非终态任务；若消息在写入 succeeded 后丢 Ack 重投，直接跳过执行并确认，防止重复副作用。
		terminal, err := w.claimJob(ctx, *m)
		if err != nil {
			return err
		}
		if terminal {
			w.c.log.Info("跳过已终态任务的重复投递", zap.String("job_id", id.String()), zap.String("kind", m.Kind))
			return nil
		}
	}
	ctx = logger.WithRequestID(WithTraceID(ctx, m.TraceID), m.RequestID)
	if err := handler(db.WithTenant(logger.WithTenantID(ctx, tenant), tenant), *m, msg.Data()); err != nil {
		return err
	}
	if m.JobID != uuid.Nil {
		if err := w.updateJob(ctx, *m, "succeeded"); err != nil {
			w.c.log.Error("任务成功状态写入失败", zap.Error(err))
			return errors.Join(errJobCommit, err)
		}
	}
	return nil
}

// claimJob 原子将非终态任务标记为 running；若任务已处于 succeeded 或 dead_letter 终态，返回 terminal=true 避免重投重复执行。
func (w *Worker) claimJob(ctx context.Context, m JobMeta) (bool, error) {
	var terminal bool
	err := w.jobTx(ctx, m.TenantID, func(tx *gorm.DB) error {
		result := tx.Exec(`UPDATE sys_async_jobs SET status='running',attempts=?,stream_seq=?,updated_at=now()
 WHERE tenant_id=? AND id=? AND status NOT IN ('succeeded','dead_letter')`, m.NumDelivered, m.StreamSeq, m.TenantID, m.JobID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected == 1 {
			return nil
		}
		var status string
		q := tx.Raw(`SELECT status FROM sys_async_jobs WHERE tenant_id=? AND id=?`, m.TenantID, m.JobID).Scan(&status)
		if q.Error != nil {
			return q.Error
		}
		if q.RowsAffected == 1 && (status == "succeeded" || status == "dead_letter") {
			terminal = true
			return nil
		}
		return PermanentError(errJobNotFound)
	})
	return terminal, err
}

func (w *Worker) updateJob(ctx context.Context, m JobMeta, status string) error {
	return w.jobTx(ctx, m.TenantID, func(tx *gorm.DB) error {
		result := tx.Exec(`UPDATE sys_async_jobs SET status=?,attempts=?,stream_seq=?,
 last_error=CASE WHEN ?='succeeded' THEN '' ELSE last_error END,updated_at=now()
 WHERE tenant_id=? AND id=?`, status, m.NumDelivered, m.StreamSeq, status, m.TenantID, m.JobID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return PermanentError(errJobNotFound)
		}
		return nil
	})
}

var errJobCommit = errors.New("任务成功状态写入失败")
var errJobNotFound = errors.New("job not found for tenant")

// jobTx 将租户绑定限制在当前事务，避免连接复用时泄漏。
func (w *Worker) jobTx(ctx context.Context, tenant uint64, fn func(*gorm.DB) error) error {
	ctx = db.WithTenant(ctx, tenant)
	return w.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := db.SetTxTenantRLS(ctx, tx, tenant); err != nil {
			return err
		}
		return fn(tx)
	})
}
