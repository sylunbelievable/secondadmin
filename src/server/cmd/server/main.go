package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/audit"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/notification"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/tenant"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/authz"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

// ReadyCheck 定义 /readyz 依赖就绪检查函数。
type ReadyCheck func(context.Context) error

// handler 组装可替换双引擎路由、健康探针、Prometheus 指标与统一外层中间件链。
func handler(cfg config.HTTP, reg *httpapi.Registry, log *zap.Logger, m *metrics.Registry, ready *atomic.Bool, checks []ReadyCheck, extra ...httpapi.Route) (http.Handler, error) {
	build, err := httpapi.SelectEngine(cfg.Engine)
	if err != nil {
		return nil, err
	}
	if m == nil {
		m = metrics.NewRegistry()
	}
	health := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) })
	readiness := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		for _, check := range checks {
			if check(r.Context()) != nil {
				http.Error(w, "not ready", http.StatusServiceUnavailable)
				return
			}
		}
		w.WriteHeader(http.StatusOK)
	})
	routes := append(reg.Routes(),
		httpapi.Route{Method: http.MethodGet, Path: "/healthz", H: health},
		httpapi.Route{Method: http.MethodGet, Path: "/readyz", H: readiness},
		httpapi.Route{Method: http.MethodGet, Path: "/metrics", H: m.Handler()},
	)
	routes = append(routes, extra...)
	h, err := build(routes)
	if err != nil {
		return nil, err
	}
	return middleware.Chain(h, cfg, log, m, nil)
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run() error {
	export := flag.String("export-openapi", "", "导出 OpenAPI 3.1 JSON 文档并退出")
	flag.Parse()
	if *export != "" {
		reg, err := operations(config.Config{}, appDeps{ExportOnly: true})
		if err != nil {
			return err
		}
		doc, err := reg.OpenAPI31(info)
		if err != nil {
			return err
		}
		return os.WriteFile(*export, doc, 0o644)
	}

	cfg, err := config.Load()
	if err != nil {
		return err
	}
	log, err := logger.New(cfg.Log)
	if err != nil {
		return err
	}
	defer log.Sync()

	m := metrics.NewRegistry()

	// 1. 初始化 PostgreSQL 17 + pgvector 业务连接池（挂载全量租户表防串租守卫）
	initCtx, initCancel := context.WithTimeout(context.Background(), 10*time.Second)
	database, err := db.OpenDatabase(initCtx, cfg.Database,
		db.WithLogger(log),
		db.WithMetrics(m),
		db.WithTenantTables(db.TenantTableNames()),
	)
	initCancel()
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if closeErr := database.Close(); closeErr != nil {
			log.Error("关闭数据库连接池失败", zap.Error(closeErr))
		}
	}()

	// 2. 初始化 Redis 7 会话与缓存连接并执行启动探活
	if strings.TrimSpace(cfg.Redis.Addr) == "" {
		return errors.New("redis.addr (REDIS_ADDR) is required")
	}
	rdb := redis.NewClient(&redis.Options{
		Addr:     cfg.Redis.Addr,
		Password: cfg.Redis.Password,
		DB:       cfg.Redis.Database,
	})
	defer func() {
		if closeErr := rdb.Close(); closeErr != nil {
			log.Error("关闭 Redis 连接失败", zap.Error(closeErr))
		}
	}()
	pingCtx, pingCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := rdb.Ping(pingCtx).Err(); err != nil {
		pingCancel()
		return fmt.Errorf("ping redis: %w", err)
	}
	pingCancel()

	// 3. 初始化雪花算法主键生成器（支持静态节点或 Redis 租约动态抢占）
	var ids *idgen.Generator
	if cfg.ID.UseRedisLease {
		leaseCtx, leaseCancel := context.WithTimeout(context.Background(), 5*time.Second)
		ids, err = idgen.NewWithRedisLease(leaseCtx, rdb, cfg.ID.LeaseTTL, log)
		leaseCancel()
	} else {
		ids, err = idgen.NewStatic(cfg.ID.WorkerID)
	}
	if err != nil {
		return fmt.Errorf("init idgen: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if closeErr := ids.Close(closeCtx); closeErr != nil {
			log.Error("释放雪花节点租约失败", zap.Error(closeErr))
		}
	}()

	// 4. 初始化 Casbin Domains 授权器并从主库加载一致快照
	authorizer := authz.NewAuthorizer(authz.PrimaryDBStore{DB: database})
	reloadCtx, reloadCancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := authorizer.Reload(reloadCtx); err != nil {
		reloadCancel()
		return fmt.Errorf("initial authz reload: %w", err)
	}
	reloadCancel()

	// 5. 连接 NATS JetStream（API 端支持短暂降级：若 NATS 暂不可达仍可通过 Outbox + 定时校准运行）
	var natsClient *queue.Client
	var natsConn *nats.Conn
	if strings.TrimSpace(cfg.NATS.URL) != "" {
		natsCtx, natsCancel := context.WithTimeout(context.Background(), 3*time.Second)
		nc, natsErr := queue.Connect(natsCtx, cfg.NATS, log)
		if natsErr != nil {
			log.Warn("NATS 暂不可用，API 将以降级模式运行（依赖 Outbox 与周期权限校准）", zap.Error(natsErr))
		} else {
			if topoErr := nc.EnsureTopology(natsCtx); topoErr != nil {
				log.Warn("初始化 JetStream 拓扑失败，稍后由 Worker 重试", zap.Error(topoErr))
			}
			natsClient = nc
			natsConn = nc.Conn()
		}
		natsCancel()
	}

	syncCtx, syncCancel := context.WithCancel(context.Background())
	if err := authorizer.StartSync(syncCtx, natsConn, 30*time.Second); err != nil {
		syncCancel()
		return fmt.Errorf("start authz sync: %w", err)
	}

	// 独立周期采样 Outbox 未发布积压数，确保 Worker 宕机时 API /metrics 仍可观测积压并触发告警
	var bgWG sync.WaitGroup
	bgWG.Add(1)
	go func() {
		defer bgWG.Done()
		outboxMetricLoop(syncCtx, database, m, log)
	}()
	stopBackground := func() {
		syncCancel()
		authorizer.Wait()
		bgWG.Wait()
	}

	// 6. 初始化 S3 兼容对象存储（可选：未配置桶时降级，文件直传接口将返回 503）
	var storeProvider storage.Provider
	if strings.TrimSpace(cfg.Storage.Bucket) != "" {
		sp, spErr := storage.NewS3Provider(cfg.Storage)
		if spErr != nil {
			stopBackground()
			return fmt.Errorf("init storage provider: %w", spErr)
		}
		// 非生产环境自动确保目标存储桶存在，避免 local-s3 / 开发环境冷启动上传报错
		if cfg.Environment != "prod" {
			ensureBucketWithRetry(syncCtx, sp, log)
		}
		storeProvider = sp
	} else {
		log.Warn("未配置 storage.bucket，文件直传模块将以不可用状态运行")
	}

	// 7. 装配业务服务、实时通知 SSE Hub、异步操作审计队列与全部路由
	auditSink := audit.NewOperationLogSink(database, ids, 1024)
	authSvc := auth.NewService(cfg.Auth, database, rdb, ids)
	authSvc.SetStorage(storeProvider)
	notifyHub := notification.NewHub(natsConn, log)
	notifyHub.SetSessionChecker(authSvc.ValidateActiveSession)
	if err := notifyHub.Start(syncCtx); err != nil {
		log.Warn("启动实时通知中心失败，客户端将自动降级为轮询", zap.Error(err))
	}
	tenantSvc := tenant.NewService(database, ids, authSvc)

	reg, err := operations(cfg, appDeps{
		DB:         database,
		Redis:      rdb,
		Logger:     log,
		IDs:        ids,
		Auth:       authSvc,
		Tenant:     tenantSvc,
		Authorizer: authorizer,
		AuditSink:  auditSink,
		Storage:    storeProvider,
	})
	if err != nil {
		notifyHub.Close()
		stopBackground()
		_ = auditSink.Close()
		return err
	}

	// /readyz 检查节点租约、主库与 Redis，从库故障或 NATS 短暂抖动不拖垮 API 就绪探针
	redisReady := func(ctx context.Context) error {
		c, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		return rdb.Ping(c).Err()
	}
	var ready atomic.Bool
	c := cfg.HTTP
	streamRoute := notification.StreamRoute(notifyHub, authSvc.TenantAuthMiddleware())
	h, err := handler(c, reg, log, m, &ready, []ReadyCheck{func(context.Context) error { return ids.Healthy() }, database.PingPrimary, redisReady}, streamRoute)
	if err != nil {
		notifyHub.Close()
		stopBackground()
		_ = auditSink.Close()
		return err
	}

	srv := &http.Server{
		Addr:              c.Addr,
		Handler:           h,
		ReadHeaderTimeout: c.ReadHeaderTimeout,
		ReadTimeout:       c.ReadTimeout,
		WriteTimeout:      c.WriteTimeout,
		IdleTimeout:       c.IdleTimeout,
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	ready.Store(true)
	log.Info("HTTP 服务启动",
		zap.String("engine", c.Engine),
		zap.String("addr", c.Addr),
		zap.String("db_mode", database.Mode()),
		zap.Int("db_replicas", database.ReplicaCount()),
	)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		notifyHub.Close()
		stopBackground()
		_ = auditSink.Close()
		if natsClient != nil {
			_ = natsClient.Drain()
		}
		return err
	case <-ctx.Done():
		// 优雅停机顺序：撤 readiness -> 关闭 SSE 长连接 -> 摘流等待 -> 限时 Shutdown -> 停权限同步与指标采样 -> 排空审计 -> Drain NATS -> 关池
		ready.Store(false)
		notifyHub.Close()
	}
	time.Sleep(c.DrainDelay)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), c.ShutdownTimeout)
	defer cancel()
	var shutdownErr error
	if err := srv.Shutdown(shutdownCtx); err != nil {
		shutdownErr = errors.Join(shutdownErr, err, srv.Close())
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		shutdownErr = errors.Join(shutdownErr, err)
	}
	stopBackground()
	shutdownErr = errors.Join(shutdownErr, auditSink.Close())
	if natsClient != nil {
		shutdownErr = errors.Join(shutdownErr, natsClient.Drain())
	}
	return shutdownErr
}

// outboxMetricLoop 定期从主库统计未发布 Outbox 事件数并写入 Prometheus 指标。
// 该采样独立于 Worker 进程，确保 Worker 离线时仍能通过 API /metrics 发现积压。
func outboxMetricLoop(ctx context.Context, database *db.DB, m *metrics.Registry, log *zap.Logger) {
	sample := func() {
		sampleCtx, cancel := context.WithTimeout(db.WithSystemBypass(ctx, "metrics_outbox_pending"), 3*time.Second)
		defer cancel()
		var n int64
		if err := database.WithPrimary(sampleCtx).Raw("SELECT count(*) FROM sys_outbox_events WHERE published_at IS NULL").Scan(&n).Error; err != nil {
			if ctx.Err() == nil {
				log.Warn("采样 Outbox 待发布事件数失败", zap.Error(err))
			}
			return
		}
		m.OutboxPendingEvents.Set(float64(n))
	}
	sample()
	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			sample()
		}
	}
}

// ensureBucketWithRetry 在非生产环境启动时幂等初始化目标 S3 存储桶，兼容本地对象存储冷启动竞态。
func ensureBucketWithRetry(ctx context.Context, sp *storage.S3Provider, log *zap.Logger) {
	var lastErr error
	for attempt := range 3 {
		bucketCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		lastErr = sp.EnsureBucket(bucketCtx)
		cancel()
		if lastErr == nil {
			return
		}
		if attempt < 2 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
		}
	}
	log.Warn("初始化对象存储桶失败，请确认存储服务已启动并提前创建目标桶",
		zap.String("bucket", sp.Bucket()),
		zap.Error(lastErr),
	)
}
