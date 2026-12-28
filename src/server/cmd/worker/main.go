package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/cron"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/file"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/job"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func probes(ready *atomic.Bool, primary, js func(context.Context) error, m *metrics.Registry) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", m.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		if !ready.Load() || primary(ctx) != nil || js(ctx) != nil || !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	return mux
}

func run() (result error) {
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
	signals, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	initCtx, finish := context.WithTimeout(signals, 15*time.Second)
	defer finish()
	database, err := db.OpenDatabase(initCtx, cfg.Database, db.WithLogger(log), db.WithMetrics(m))
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, database.Close()) }()
	client, err := queue.Connect(initCtx, cfg.NATS, log)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, client.Drain()) }()
	if err = client.EnsureTopology(initCtx); err != nil {
		return err
	}

	// 初始化雪花主键生成器（多副本开启 Redis 租约，避免异步导出写 sys_files 时节点碰撞）
	var ids *idgen.Generator
	if cfg.ID.UseRedisLease {
		if strings.TrimSpace(cfg.Redis.Addr) == "" {
			return errors.New("redis.addr (REDIS_ADDR) is required when id.useRedisLease is true")
		}
		rdb := redis.NewClient(&redis.Options{
			Addr:     cfg.Redis.Addr,
			Password: cfg.Redis.Password,
			DB:       cfg.Redis.Database,
		})
		defer func() { result = errors.Join(result, rdb.Close()) }()
		if err = rdb.Ping(initCtx).Err(); err != nil {
			return fmt.Errorf("ping redis: %w", err)
		}
		ids, err = idgen.NewWithRedisLease(initCtx, rdb, cfg.ID.LeaseTTL, log)
	} else {
		ids, err = idgen.NewStatic(cfg.ID.WorkerID)
	}
	if err != nil {
		return fmt.Errorf("init idgen: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		result = errors.Join(result, ids.Close(closeCtx))
	}()
	// 幂等补齐默认平台级过期文件清理计划，确保仅执行 migrate up 升级的既有环境不会丢失定时清理
	if defaultCronID, idErr := ids.NextID(); idErr != nil {
		return fmt.Errorf("allocate default platform cron id: %w", idErr)
	} else if cronErr := cron.EnsureDefaultPlatformCronDB(initCtx, database, defaultCronID); cronErr != nil {
		return fmt.Errorf("ensure default platform cron: %w", cronErr)
	}
	finish()

	addr := os.Getenv("WORKER_PROBE_ADDR")
	if addr == "" {
		addr = ":8081"
	}
	var ready atomic.Bool
	primaryReady := func(ctx context.Context) error {
		if err := ids.Healthy(); err != nil {
			return err
		}
		return database.PingPrimary(ctx)
	}
	srv := &http.Server{Addr: addr, Handler: probes(&ready, primaryReady, client.Ping, m), ReadHeaderTimeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	primary := database.WithPrimary(ctx)
	relay := queue.NewOutboxRelay(primary, client, cfg.NATS, log)
	relay.SetMetrics(m)
	worker := queue.NewWorker(client, primary)

	// 配置对象存储后注册文件异步 GC 消费者
	var storeProvider storage.Provider
	if strings.TrimSpace(cfg.Storage.Bucket) != "" {
		sp, spErr := storage.NewS3Provider(cfg.Storage)
		if spErr != nil {
			return fmt.Errorf("init storage provider: %w", spErr)
		}
		storeProvider = sp
		if err = file.RegisterGCHandler(worker, storeProvider, database); err != nil {
			return fmt.Errorf("register file gc handler: %w", err)
		}
	}
	// 注册租户异步导出用户 CSV 处理器（未配置存储时将在消费阶段明确返回永久 503）
	if err = job.RegisterExportUsersHandler(worker, database, ids, storeProvider, cfg.Storage); err != nil {
		return fmt.Errorf("register export users handler: %w", err)
	}

	// 初始化极薄分布式 Cron 调度器：收编平台级过期文件扫表，并周期扫描租户定时计划写入 Outbox
	cronCat := cron.DefaultCatalog()
	if err = cronCat.RegisterPlatformHandler("file.sweep_pending", func(runCtx context.Context, _ json.RawMessage) error {
		if storeProvider == nil {
			log.Warn("未配置对象存储，跳过过期未完成上传文件清理")
			return nil
		}
		n, sweepErr := file.SweepExpiredPending(runCtx, database, storeProvider, 100)
		if sweepErr == nil && n > 0 {
			log.Info("定时清理过期未完成上传记录完成", zap.Int("count", n))
		}
		return sweepErr
	}); err != nil {
		return fmt.Errorf("register platform cron handler: %w", err)
	}
	scheduler := cron.NewScheduler(database, cronCat, log, 5*time.Second)

	remaining := 4
	done := make(chan error, remaining)
	ready.Store(true)
	go func() { done <- srv.ListenAndServe() }()
	go func() { done <- relay.Run(ctx) }()
	go func() { done <- worker.Run(ctx) }()
	go func() { done <- scheduler.Run(ctx) }()
	select {
	case result = <-done:
		remaining--
	case <-signals.Done():
	}
	// 先摘除就绪状态，再停止领取；在途任务全部退出后按逆序排空连接、关闭主库并刷新日志。
	ready.Store(false)
	cancel()
	shutdown, end := context.WithTimeout(context.Background(), cfg.HTTP.ShutdownTimeout)
	defer end()
	if err = srv.Shutdown(shutdown); err != nil {
		result = errors.Join(result, err, srv.Close())
	}
	for range remaining {
		if err = <-done; err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, context.Canceled) {
			result = errors.Join(result, err)
		}
	}
	return result
}
