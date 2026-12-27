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
	sub, err := w.c.nc.QueueSubscribeSync(advisorySubject, "jobs-archive")
	if err != nil {
		return err
	}
	defer sub.Unsubscribe()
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
	if !errors.As(err, new(permanent)) && m.NumDelivered < uint64(w.c.cfg.MaxDeliver) {
		return msg.NakWithDelay(backoffWithJitter(m.NumDelivered))
	}
	if err = w.deadLetter(ctx, m, msg, err); err != nil {
		return err
	}
	return msg.Term()
}

func (w *Worker) execute(ctx context.Context, msg jetstream.Msg, m *JobMeta, handler JobHandler[[]byte]) error {
	// 从查库开始续期，处理函数返回即停止，并等待最后一次续期完成。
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
	if raw := h.Get(HeaderJobID); raw != "" {
		id, err := uuid.Parse(raw)
		if err != nil || id == uuid.Nil {
			return PermanentError(errors.New("invalid job id"))
		}
		m.JobID = id
		var persisted uint64
		result := w.db.WithContext(ctx).Raw("SELECT tenant_id FROM sys_async_jobs WHERE id=?", id).Scan(&persisted)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected > 0 && persisted != tenant {
			return PermanentError(db.ErrTenantMismatch)
		}
	}
	ctx = logger.WithRequestID(WithTraceID(ctx, m.TraceID), m.RequestID)
	return handler(db.WithTenant(logger.WithTenantID(ctx, tenant), tenant), *m, msg.Data())
}
