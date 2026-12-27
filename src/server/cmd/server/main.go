package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"sync/atomic"
	"syscall"
	"time"

	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

type ReadyCheck func(context.Context) error

func handler(cfg config.HTTP, reg *httpapi.Registry, log *zap.Logger, m *metrics.Registry, ready *atomic.Bool, checks []ReadyCheck) (http.Handler, error) {
	build, err := httpapi.SelectEngine(cfg.Engine)
	if err != nil {
		return nil, err
	}
	if m == nil {
		m = metrics.NewRegistry()
	}
	health := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	readiness := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !ready.Load() {
			http.Error(w, "not ready", 503)
			return
		}
		for _, check := range checks {
			if check(r.Context()) != nil {
				http.Error(w, "not ready", 503)
				return
			}
		}
		w.WriteHeader(200)
	})
	routes := append(reg.Routes(),
		httpapi.Route{Method: "GET", Path: "/healthz", H: health},
		httpapi.Route{Method: "GET", Path: "/readyz", H: readiness},
		httpapi.Route{Method: "GET", Path: "/metrics", H: m.Handler()})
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
	export := flag.String("export-openapi", "", "write OpenAPI JSON and exit")
	flag.Parse()
	if *export != "" {
		reg, err := operations(config.Config{})
		if err != nil {
			return err
		}
		doc, err := reg.OpenAPI31(info)
		if err != nil {
			return err
		}
		return os.WriteFile(*export, doc, 0644)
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
	reg, err := operations(cfg)
	if err != nil {
		return err
	}
	m := metrics.NewRegistry()
	initCtx, initCancel := context.WithTimeout(context.Background(), 10*time.Second)
	database, err := db.OpenDatabase(initCtx, cfg.Database, db.WithLogger(log), db.WithMetrics(m))
	initCancel()
	if err != nil {
		return fmt.Errorf("open database: %w", err)
	}
	defer func() {
		if closeErr := database.Close(); closeErr != nil {
			log.Error("close database failed", zap.Error(closeErr))
		}
	}()
	var ready atomic.Bool
	c := cfg.HTTP
	h, err := handler(c, reg, log, m, &ready, []ReadyCheck{database.PingPrimary})
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: c.Addr, Handler: h, ReadHeaderTimeout: c.ReadHeaderTimeout, ReadTimeout: c.ReadTimeout, WriteTimeout: c.WriteTimeout, IdleTimeout: c.IdleTimeout}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	ready.Store(true)
	log.Info("http server starting",
		zap.String("engine", c.Engine),
		zap.String("addr", c.Addr),
		zap.String("db_mode", database.Mode()),
		zap.Int("db_replicas", database.ReplicaCount()),
	)
	go func() { done <- srv.ListenAndServe() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		ready.Store(false)
	}
	time.Sleep(c.DrainDelay)
	shutdown, cancel := context.WithTimeout(context.Background(), c.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(shutdown); err != nil {
		return errors.Join(err, srv.Close(), database.Close())
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(err, database.Close())
	}
	return database.Close()
}
