package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/file"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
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
	finish()

	addr := os.Getenv("WORKER_PROBE_ADDR")
	if addr == "" {
		addr = ":8081"
	}
	var ready atomic.Bool
	srv := &http.Server{Addr: addr, Handler: probes(&ready, database.PingPrimary, client.Ping, m), ReadHeaderTimeout: 5 * time.Second}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	primary := database.WithPrimary(ctx)
	relay := queue.NewOutboxRelay(primary, client, cfg.NATS, log)
	relay.SetMetrics(m)
	worker := queue.NewWorker(client, primary)

	// 配置对象存储后注册文件异步 GC 消费者与过期 pending 定时清理协程。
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

	remaining := 3
	if storeProvider != nil {
		remaining = 4
	}
	done := make(chan error, remaining)
	ready.Store(true)
	go func() { done <- srv.ListenAndServe() }()
	go func() { done <- relay.Run(ctx) }()
	go func() { done <- worker.Run(ctx) }()
	if storeProvider != nil {
		go func() {
			done <- sweepLoop(ctx, database, storeProvider, log)
		}()
	}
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

// sweepLoop 周期扫描超时的 pending 上传记录并释放预占配额，直到上下文取消后立即退出。
func sweepLoop(ctx context.Context, database *db.DB, provider storage.Provider, log *zap.Logger) error {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
			sweepCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
			if n, err := file.SweepExpiredPending(sweepCtx, database, provider, 100); err != nil && ctx.Err() == nil {
				log.Warn("清理过期未完成上传记录失败", zap.Error(err))
			} else if n > 0 {
				log.Info("已清理过期未完成上传记录", zap.Int("count", n))
			}
			cancel()
		}
	}
}
