package db

import (
	"context"
	"database/sql"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

type HealthAwarePolicy struct {
	primary    gorm.ConnPool
	live       atomic.Pointer[[]gorm.ConnPool]
	seq        atomic.Uint64
	onFallback func(string)
}

func (p *HealthAwarePolicy) Resolve(_ []gorm.ConnPool) gorm.ConnPool {
	s := p.live.Load()
	if s == nil || len(*s) == 0 {
		if p.onFallback != nil {
			p.onFallback("no_healthy_replica")
		}
		return p.primary
	}
	return (*s)[(p.seq.Add(1)-1)%uint64(len(*s))]
}

type ReplicaStatus struct {
	Label         string
	Healthy       bool
	ConsecutiveOK int
	LagBytes      int64
	LastProbe     time.Time
}

func (d *DB) ReplicaStatuses() []ReplicaStatus {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return slices.Clone(d.statuses)
}

func (d *DB) recordProbe(i int, ok bool, lag int64) {
	d.mu.Lock()
	defer d.mu.Unlock()
	s := &d.statuses[i]
	s.LastProbe = time.Now()
	s.LagBytes = lag
	if ok {
		s.ConsecutiveOK++
	} else {
		s.ConsecutiveOK = 0
	}
	healthy := s.ConsecutiveOK >= 2
	if healthy != s.Healthy {
		s.Healthy = healthy
		live := make([]gorm.ConnPool, 0, len(d.statuses))
		for j, r := range d.statuses {
			if r.Healthy {
				live = append(live, d.pools[j+1])
			}
		}
		d.policy.live.Store(&live)
		d.log.Info("replica health changed", zap.String("replica", s.Label), zap.Bool("healthy", healthy))
	}
	if m := d.metrics; m != nil {
		value := 0.0
		if healthy {
			value = 1
		}
		m.DBReplicaHealthy.WithLabelValues(s.Label).Set(value)
		m.DBReplicaLagBytes.WithLabelValues(s.Label).Set(float64(lag))
	}
}

func probe(ctx context.Context, primary, pool *sql.DB, maxLag int64) (bool, int64) {
	var one int
	if maxLag <= 0 {
		err := pool.QueryRowContext(ctx, "SELECT 1").Scan(&one)
		return err == nil && one == 1, 0
	}
	var writerLSN string
	if err := primary.QueryRowContext(ctx, "SELECT pg_current_wal_lsn()::text").Scan(&writerLSN); err != nil || writerLSN == "" {
		return false, -1
	}
	var recovery bool
	var lag sql.NullInt64
	err := pool.QueryRowContext(ctx, `SELECT 1, pg_is_in_recovery(),
pg_wal_lsn_diff($1::pg_lsn, pg_last_wal_replay_lsn())::bigint`, writerLSN).Scan(&one, &recovery, &lag)
	if err != nil || one != 1 || !recovery || !lag.Valid || lag.Int64 < 0 {
		return false, -1
	}
	return lag.Int64 <= maxLag, lag.Int64
}

func (d *DB) monitor(ctx context.Context, cfg config.Database) {
	if cfg.ProbeInterval <= 0 {
		cfg.ProbeInterval = 5 * time.Second
	}
	if cfg.ProbeTimeout <= 0 {
		cfg.ProbeTimeout = time.Second
	}
	ticker := time.NewTicker(cfg.ProbeInterval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		var pass sync.WaitGroup
		for i := range d.statuses {
			pass.Go(func() {
				probeCtx, cancel := context.WithTimeout(ctx, cfg.ProbeTimeout)
				defer cancel()
				ok, lag := probe(probeCtx, d.pools[0], d.pools[i+1], cfg.MaxReplicaLagBytes)
				if ctx.Err() == nil {
					d.recordProbe(i, ok, lag)
				}
			})
		}
		pass.Wait()
		if m := d.metrics; m != nil {
			for i, pool := range d.pools {
				label := "primary"
				if i > 0 {
					label = d.statuses[i-1].Label
				}
				stats := pool.Stats()
				m.DBPoolWaitCountTotal.WithLabelValues(label).Set(float64(stats.WaitCount))
				m.DBPoolWaitDurationSec.WithLabelValues(label).Set(stats.WaitDuration.Seconds())
				m.DBPoolOpenConnections.WithLabelValues(label).Set(float64(stats.OpenConnections))
				m.DBPoolInUseConnections.WithLabelValues(label).Set(float64(stats.InUse))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
