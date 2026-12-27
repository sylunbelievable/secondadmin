package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"maps"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/stdlib"
	pgxvec "github.com/pgvector/pgvector-go/pgx"
	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
	"gorm.io/plugin/dbresolver"
)

type options struct {
	log          *zap.Logger
	metrics      *metrics.Registry
	vector       bool
	timeout      time.Duration
	tenantTables map[string]struct{}
}
type Option func(*options)

func WithLogger(l *zap.Logger) Option {
	return func(o *options) {
		if l != nil {
			o.log = l
		}
	}
}

func WithMetrics(m *metrics.Registry) Option { return func(o *options) { o.metrics = m } }
func WithRegisterVector(enabled bool) Option { return func(o *options) { o.vector = enabled } }
func WithPingTimeout(t time.Duration) Option {
	return func(o *options) {
		if t > 0 {
			o.timeout = t
		}
	}
}

func WithTenantTables(tables map[string]struct{}) Option {
	return func(o *options) {
		o.tenantTables = maps.Clone(tables)
	}
}

type DB struct {
	options
	enableRLS     bool
	primary, read *gorm.DB
	pools         []*sql.DB // writer first, then replicas in plan order
	policy        *HealthAwarePolicy
	mu            sync.RWMutex
	statuses      []ReplicaStatus
	cancel        context.CancelFunc
	wg            sync.WaitGroup
	once          sync.Once
	closeErr      error
}

func OpenDatabase(ctx context.Context, cfg config.Database, opts ...Option) (*DB, error) {
	plan, err := DeduplicateDSNs(cfg.WriteDSN, cfg.ReadDSNs)
	if err != nil {
		return nil, err
	}
	d := &DB{options: options{log: zap.NewNop(), vector: true, timeout: 5 * time.Second}}
	d.enableRLS = cfg.EnableRLS
	for _, opt := range opts {
		opt(&d.options)
	}
	ready := false
	defer func() {
		if !ready {
			d.Close()
		}
	}()
	var hooks []stdlib.OptionOpenDB
	if d.vector {
		hooks = append(hooks, stdlib.OptionAfterConnect(pgxvec.RegisterTypes))
	}
	dial := func(cc *pgx.ConnConfig) gorm.Dialector {
		pool := stdlib.OpenDB(*cc, hooks...)
		d.pools = append(d.pools, pool)
		pool.SetMaxOpenConns(cfg.MaxOpenConnections)
		pool.SetMaxIdleConns(cfg.MaxIdleConnections)
		pool.SetConnMaxLifetime(cfg.ConnectionMaxLifetime)
		pool.SetConnMaxIdleTime(cfg.ConnectionMaxIdleTime)
		return postgres.New(postgres.Config{Conn: pool})
	}
	primaryDial := dial(plan.Writer)
	openRoot := func() (*gorm.DB, error) {
		return gorm.Open(primaryDial, &gorm.Config{DisableAutomaticPing: true, TranslateError: true, Logger: logger.Discard})
	}
	d.primary, err = openRoot()
	if err != nil {
		return nil, err
	}
	if err = d.PingPrimary(ctx); err != nil {
		return nil, err
	}
	d.read = d.primary
	if len(plan.Replicas) > 0 {
		d.read, err = openRoot()
		if err != nil {
			return nil, err
		}
		var replicas []gorm.Dialector
		for i, cc := range plan.Replicas {
			replicas = append(replicas, dial(cc))
			d.statuses = append(d.statuses, ReplicaStatus{Label: plan.ReplicaLabels[i]})
		}
		d.policy = &HealthAwarePolicy{primary: d.PrimarySQLDB(), onFallback: d.fallback}
		// Omit Sources to reuse the writer. Padding with the same dialector prevents
		// dbresolver v1.6.2 from skipping Resolve when only one replica is configured.
		if err = d.read.Use(dbresolver.Register(dbresolver.Config{Replicas: append(replicas, primaryDial), Policy: d.policy})); err != nil {
			return nil, err
		}
	}
	if len(d.tenantTables) > 0 {
		if err = RegisterTenantCallbacks(d.primary, d.tenantTables); err != nil {
			return nil, err
		}
		if d.read != d.primary {
			if err = RegisterTenantCallbacks(d.read, d.tenantTables); err != nil {
				return nil, err
			}
		}
	}
	if d.policy != nil || d.metrics != nil {
		var bg context.Context
		bg, d.cancel = context.WithCancel(context.WithoutCancel(ctx))
		d.wg.Go(func() { d.monitor(bg, cfg) })
	}
	ready = true
	return d, nil
}

func (d *DB) Mode() string {
	if d.policy == nil {
		return "single"
	}
	return "split"
}

func (d *DB) ReplicaCount() int                        { return len(d.pools) - 1 }
func (d *DB) PrimarySQLDB() *sql.DB                    { return d.pools[0] }
func (d *DB) WithPrimary(ctx context.Context) *gorm.DB { return d.primary.WithContext(ctx) }
func (d *DB) Read(ctx context.Context) *gorm.DB        { return d.read.WithContext(ctx) }

// WithTx 在主库事务中执行回调，按配置绑定当前租户。
func (d *DB) WithTx(ctx context.Context, fn func(*gorm.DB) error) error {
	return d.transaction(ctx, d.WithPrimary(ctx), fn, nil)
}

// WithReadTx 在开启只读事务前选定读库，确保租户设置和查询使用同一连接。
func (d *DB) WithReadTx(ctx context.Context, fn func(*gorm.DB) error) error {
	return d.transaction(ctx, d.Read(ctx).Clauses(dbresolver.Read), fn, &sql.TxOptions{ReadOnly: true})
}

func (d *DB) PingPrimary(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, d.timeout)
	defer cancel()
	return d.PrimarySQLDB().PingContext(ctx)
}

func (d *DB) fallback(reason string) {
	if d.metrics != nil {
		d.metrics.DBReplicaFallbackTotal.WithLabelValues(reason).Inc()
	}
}

func transient(err error) bool {
	if err == nil || errors.Is(err, gorm.ErrRecordNotFound) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return strings.HasPrefix(pgErr.Code, "08") || pgErr.Code == "57P01" || pgErr.Code == "57P02" || pgErr.Code == "57P03"
	}
	var network net.Error
	return errors.As(err, &network) || errors.Is(err, driver.ErrBadConn) || errors.Is(err, sql.ErrConnDone) || errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, net.ErrClosed) || pgconn.SafeToRetry(err)
}

// ReadWithFallback may invoke fn twice. Callers must use idempotent reads.
func (d *DB) ReadWithFallback(ctx context.Context, fn func(*gorm.DB) error) error {
	err := fn(d.Read(ctx))
	if d.policy != nil && ctx.Err() == nil && transient(err) {
		d.fallback("probe_gap_retry")
		return fn(d.WithPrimary(ctx))
	}
	return err
}

func (d *DB) Close() error {
	d.once.Do(func() {
		if d.cancel != nil {
			d.cancel()
			d.wg.Wait()
		}
		seen := map[*sql.DB]bool{}
		for i := len(d.pools) - 1; i >= 0; i-- {
			pool := d.pools[i]
			if !seen[pool] {
				seen[pool] = true
				d.closeErr = errors.Join(d.closeErr, pool.Close())
			}
		}
	})
	return d.closeErr
}
