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

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

type ReadyCheck func(context.Context) error

func handler(cfg config.HTTP, reg *httpapi.Registry, log *zap.Logger, ready *atomic.Bool, checks []ReadyCheck) (http.Handler, error) {
	build, err := httpapi.SelectEngine(cfg.Engine)
	if err != nil {
		return nil, err
	}
	m := metrics.NewRegistry()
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
		httpapi.Route{Method: "GET", Path: "/metrics", H: promhttp.HandlerFor(m.Prom, promhttp.HandlerOpts{})})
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
	var ready atomic.Bool
	c := cfg.HTTP
	h, err := handler(c, reg, log, &ready, nil)
	if err != nil {
		return err
	}
	srv := &http.Server{Addr: c.Addr, Handler: h, ReadHeaderTimeout: c.ReadHeaderTimeout, ReadTimeout: c.ReadTimeout, WriteTimeout: c.WriteTimeout, IdleTimeout: c.IdleTimeout}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	done := make(chan error, 1)
	ready.Store(true)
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
		return errors.Join(err, srv.Close())
	}
	if err := <-done; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
