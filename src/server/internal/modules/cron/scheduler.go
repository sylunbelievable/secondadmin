package cron

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"go.uber.org/zap"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
)

// Scheduler 通过数据库行锁在多个副本间分配到期任务。
type Scheduler struct {
	d          *db.DB
	cat        *Catalog
	log        *zap.Logger
	interval   time.Duration
	staleLease time.Duration
}

// NewScheduler 创建调度器，默认每五秒扫描一次，平台运行中租约默认三分钟后自动回收。
func NewScheduler(d *db.DB, cat *Catalog, log *zap.Logger, pollInterval time.Duration) *Scheduler {
	if pollInterval <= 0 {
		pollInterval = 5 * time.Second
	}
	if cat == nil {
		cat = DefaultCatalog()
	}
	if log == nil {
		log = zap.NewNop()
	}
	return &Scheduler{d: d, cat: cat, log: log, interval: pollInterval, staleLease: 3 * time.Minute}
}

// WithStaleLease 调整平台运行中任务的异常租约回收时间（须大于处理器单次超时）。
func (s *Scheduler) WithStaleLease(d time.Duration) *Scheduler {
	if d > 0 {
		s.staleLease = d
	}
	return s
}

// Run 启动即扫描，单次失败留待下轮重试。
func (s *Scheduler) Run(ctx context.Context) error {
	ticker := time.NewTicker(s.interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		if err := s.tick(ctx); err != nil && ctx.Err() == nil {
			s.log.Error("定时任务扫描失败", zap.Error(err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
	}
	return nil
}

func (s *Scheduler) tick(ctx context.Context) error {
	rows, err := s.claimPlatform(ctx)
	// 平台函数在提交后运行，不占用租户扫描的连接或锁。
	var wg sync.WaitGroup
	for _, row := range rows {
		wg.Go(func() { s.execute(ctx, row) })
	}
	defer wg.Wait()
	var tenants []uint64
	admin := db.WithSystemBypass(db.WithTenant(ctx, 0), "枚举启用租户")
	if e := s.d.WithPrimary(admin).Table("sys_tenants").Where("status=1").Order("id").Pluck("id", &tenants).Error; e != nil {
		return errors.Join(err, e)
	}
	for _, tid := range tenants {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if e := s.scheduleTenant(ctx, tid); e != nil {
			err = errors.Join(err, fmt.Errorf("租户 %d 调度失败: %w", tid, e))
		}
	}
	return err
}

type dueJob struct {
	CronJobItem
	ClaimedAt time.Time
}

// 跳过其他调度器持有的行锁；平台任务排除仍在租约期内的 running 记录，手动触发不受启用开关限制。
func due(tx *gorm.DB, tid uint64) (rows []dueJob, err error) {
	q := scoped(tx, tid).Select("sys_cron_jobs.*,now() AS claimed_at")
	if tid == 0 {
		q = q.Where("last_status <> 'running'")
	}
	err = q.Where("((enabled=true AND next_run_at<=now()) OR trigger_now=true)").Order("next_run_at,id").Limit(10).
		Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Find(&rows).Error
	return
}

func advance(row CronJobItem, now time.Time, clearTrigger bool) (map[string]any, error) {
	u := map[string]any{"last_run_at": now, "updated_at": now, "last_error": ""}
	if clearTrigger {
		u["trigger_now"] = false
	}
	if row.Enabled {
		next, err := nextRun(row.CronExpr, row.Timezone, now)
		if err != nil {
			return nil, err
		}
		u["next_run_at"] = next
	}
	return u, nil
}

func (s *Scheduler) claimPlatform(ctx context.Context) ([]CronJobItem, error) {
	var rows []CronJobItem
	err := platformTx(ctx, s.d, func(tx *gorm.DB) error {
		// 回收进程异常崩溃遗留的超期 running 租约；未清除的 trigger_now 将在本轮立即重新领取，避免暂停任务丢触发。
		if err := scoped(tx, 0).Where("last_status='running' AND updated_at <= now() - ? * interval '1 microsecond'", s.staleLease.Microseconds()).
			Updates(map[string]any{"last_status": "failed", "last_error": "执行租约超时，等待重试", "updated_at": gorm.Expr("now()")}).Error; err != nil {
			return err
		}
		claims, err := due(tx, 0)
		if err != nil {
			return err
		}
		// 使用与到期判定相同的数据库时钟，避免副本时钟偏差造成重复调度。
		// 平台任务在执行完成前保留 trigger_now，崩溃后租约过期即可安全重跑。
		for _, claim := range claims {
			row, now := claim.CronJobItem, claim.ClaimedAt
			u, e := advance(row, now, false)
			if e != nil {
				return e
			}
			row.LastRunAt = &now
			rows = append(rows, row)
			u["last_status"] = "running"
			if e = system.Changed(scoped(tx, 0).Where("id=?", row.ID).Updates(u)); e != nil {
				return e
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

func (s *Scheduler) invoke(ctx context.Context, row CronJobItem) (err error) {
	defer func() {
		if recover() != nil {
			err = errors.New("平台任务执行异常")
		}
	}()
	s.cat.mu.RLock()
	fn := s.cat.runners[row.Kind]
	s.cat.mu.RUnlock()
	if fn == nil {
		return errors.New("平台处理器未注册")
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err = fn(ctx, row.Payload); err != nil {
		return err
	}
	return ctx.Err()
}

func (s *Scheduler) execute(ctx context.Context, row CronJobItem) {
	status, message := "succeeded", ""
	if err := s.invoke(ctx, row); err != nil {
		status, message = "failed", err.Error()
	}
	// 仅回写本次领取的结果并清除 trigger_now，避免慢任务覆盖后续执行。
	write, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := platformTx(write, s.d, func(tx *gorm.DB) error {
		return scoped(tx, 0).Where("id=? AND last_run_at=? AND last_status='running'", row.ID, *row.LastRunAt).
			Updates(map[string]any{"last_status": status, "last_error": message, "trigger_now": false, "updated_at": gorm.Expr("now()")}).Error
	}); err != nil {
		s.log.Error("平台任务结果写入失败", zap.Uint64("id", row.ID), zap.Error(err))
	}
}

func (s *Scheduler) scheduleTenant(ctx context.Context, tid uint64) error {
	ctx = db.WithTenant(db.WithSystemBypass(ctx, ""), tid)
	return s.d.WithTx(ctx, func(tx *gorm.DB) error {
		rows, err := due(tx, tid)
		if err != nil {
			return err
		}
		for _, claim := range rows {
			row := claim.CronJobItem
			if s.cat.specs[row.Kind].Scope != tenant {
				return system.Invalid("未知租户任务类型")
			}
			u, e := advance(row, claim.ClaimedAt, true)
			if e != nil {
				return e
			}
			key := fmt.Sprintf("cron:%d:%d", row.ID, row.NextRunAt.Unix())
			if e = enqueue(tx, tid, 0, row, key, u); e != nil {
				return e
			}
			if e = system.Changed(scoped(tx, tid).Where("id=?", row.ID).Updates(u)); e != nil {
				return e
			}
		}
		return nil
	})
}
