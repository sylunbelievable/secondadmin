package main

import (
	"context"
	"errors"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
)

func TestProbes(t *testing.T) {
	var ready atomic.Bool
	var pg, nats error
	h := probes(&ready, func(context.Context) error { return pg }, func(context.Context) error { return nats }, metrics.NewRegistry())
	check := func(path string, want int) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != want {
			t.Fatalf("%s: %d", path, w.Code)
		}
	}
	check("/readyz", 503)
	check("/healthz", 200)
	check("/metrics", 200)
	ready.Store(true)
	check("/readyz", 200)
	nats = errors.New("offline")
	check("/readyz", 503)
	pg, nats = nats, nil
	check("/readyz", 503)
}
