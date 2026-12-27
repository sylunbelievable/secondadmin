package queue

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
)

// WriteOutbox 使用调用方的业务事务写入，提交后才对转发器可见。
func WriteOutbox(ctx context.Context, tx *gorm.DB, env Envelope) (uuid.UUID, error) {
	e, err := prepare(ctx, env)
	if err != nil {
		return uuid.Nil, err
	}
	h, err := json.Marshal(e.Headers)
	if err != nil {
		return uuid.Nil, err
	}
	err = tx.WithContext(ctx).Exec(`INSERT INTO sys_outbox_events(id,tenant_id,subject,payload,headers)
 VALUES(?,?,?,?::jsonb,?::jsonb)`, e.ID, e.TenantID, e.Subject, string(e.Payload), string(h)).Error
	return e.ID, err
}

// OutboxRelay 通过主库租约协调多个转发实例。
type OutboxRelay struct {
	db      *gorm.DB
	pub     Publisher
	cfg     config.NATS
	log     *zap.Logger
	metrics *metrics.Registry
	wake    chan struct{}
}

// NewOutboxRelay 构建转发器，数据库必须指向主库。
func NewOutboxRelay(primary *gorm.DB, pub Publisher, cfg config.NATS, log *zap.Logger) *OutboxRelay {
	if log == nil {
		log = zap.NewNop()
	}
	return &OutboxRelay{db: primary, pub: pub, cfg: cfg, log: log, wake: make(chan struct{}, 1)}
}

// SetMetrics 注入 Prometheus 指标注册表，用于在每轮扫描后上报未发布发件箱积压数。
func (r *OutboxRelay) SetMetrics(m *metrics.Registry) { r.metrics = m }

// Notify 在事务提交后唤醒转发器，合并重复通知。
func (r *OutboxRelay) Notify() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// PendingCount 包含等待重试和正在发布的记录。
func (r *OutboxRelay) PendingCount(ctx context.Context) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Raw("SELECT count(*) FROM sys_outbox_events WHERE published_at IS NULL").Scan(&n).Error
	return n, err
}

// Run 启动时立即扫描，数据库暂时不可用时留待下轮恢复。
func (r *OutboxRelay) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.cfg.OutboxPollInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := r.relay(ctx); err != nil && ctx.Err() == nil {
			r.log.Error("发件箱转发失败", zap.Error(err))
		}
		if r.metrics != nil {
			if n, err := r.PendingCount(ctx); err == nil {
				r.metrics.OutboxPendingEvents.Set(float64(n))
			}
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		case <-r.wake:
		}
	}
	return nil
}

type claimed struct {
	ID               uuid.UUID
	TenantID         *uint64
	Subject          string
	Payload, Headers []byte
	Attempts         int
}

func backoffWithJitter(n uint64) time.Duration {
	delay := time.Second << min(n, 9)
	return delay/2 + rand.N(delay/2)
}

func (r *OutboxRelay) relay(ctx context.Context) error {
	lease := uuid.New()
	var batch []claimed
	// 只在领租时加锁，跳过其他实例已锁定的行；崩溃后由租约超时回收。
	deadline := time.Now().Add(r.cfg.OutboxLeaseTTL)
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return tx.Raw(`UPDATE sys_outbox_events SET lease_id=?,lease_until=now()+? * interval '1 microsecond',attempts=attempts+1
 WHERE id IN (SELECT id FROM sys_outbox_events WHERE published_at IS NULL AND available_at<=now()
 AND (lease_until IS NULL OR lease_until<now()) ORDER BY available_at,id FOR UPDATE SKIP LOCKED LIMIT ?)
 RETURNING id,tenant_id,subject,payload,headers,attempts`, lease, r.cfg.OutboxLeaseTTL.Microseconds(), r.cfg.OutboxBatchSize).Scan(&batch).Error
	})
	if err != nil {
		return err
	}
	// 领租已提交，网络等待不占用事务；回写必须匹配本轮租约，避免覆盖新持有者。
	var failures error
	for _, row := range batch {
		if ctx.Err() != nil || time.Now().After(deadline) {
			break
		}
		e := Envelope{ID: row.ID, TenantID: row.TenantID, Subject: row.Subject, Payload: row.Payload}
		err = json.Unmarshal(row.Headers, &e.Headers)
		if err == nil {
			pubCtx, cancel := context.WithDeadline(ctx, deadline)
			err = r.pub.Publish(pubCtx, e)
			cancel()
		}
		primary := r.db.WithContext(ctx)
		if err == nil {
			err = primary.Exec(`UPDATE sys_outbox_events SET published_at=now(),lease_id=NULL,lease_until=NULL,last_error=''
 WHERE id=? AND lease_id=?`, row.ID, lease).Error
		} else {
			r.log.Warn("消息发布失败，等待重试", zap.String("id", row.ID.String()), zap.Error(err))
			err = primary.Exec(`UPDATE sys_outbox_events SET available_at=now()+? * interval '1 microsecond',
 lease_id=NULL,lease_until=NULL,last_error=? WHERE id=? AND lease_id=?`, backoffWithJitter(uint64(row.Attempts)).Microseconds(), err.Error(), row.ID, lease).Error
		}
		failures = errors.Join(failures, err)
	}
	return failures
}
