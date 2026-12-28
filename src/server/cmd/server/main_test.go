package main

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
)

func TestServer(t *testing.T) {
	for _, engine := range []string{"gin", "iris14"} {
		c := config.Config{Environment: "dev", HTTP: config.HTTP{Engine: engine, RequestTimeout: time.Second, MaxBodyBytes: 128}}
		reg, err := operations(c, appDeps{ExportOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		doc, err := reg.OpenAPI31(info)
		if err != nil {
			t.Fatal(err)
		}
		file, err := os.ReadFile("../../docs/openapi.json")
		if err != nil || !bytes.Equal(doc, file) {
			t.Fatal("regenerate docs/openapi.json", err)
		}
		var ready atomic.Bool
		var dependency error
		h, err := handler(c.HTTP, reg, zap.NewNop(), nil, &ready, []ReadyCheck{func(context.Context) error { return dependency }})
		if err != nil {
			t.Fatal(err)
		}
		get := func(path string, status int, want string) {
			t.Helper()
			r := httptest.NewRequest("GET", path, nil)
			r.Header.Set("X-Request-ID", "fixed")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != status || !strings.Contains(w.Body.String(), want) {
				t.Errorf("%s %s %d %s", engine, path, w.Code, w.Body.String())
			}
		}
		get("/healthz", 200, "")
		get("/readyz", 503, "")
		ready.Store(true)
		get("/readyz", 200, "")
		dependency = errors.New("offline")
		get("/readyz", 503, "")
		get("/api/v1/system/ping", 200, `{"code":"OK","data":{"status":"ok","engine":"`+engine+`","environment":"dev","tenancyMode":"multi"},"requestId":"fixed"}`)
		get("/metrics", 200, `route="/api/v1/system/ping"`)
	}
}

func TestUploadIdempotencyTTL(t *testing.T) {
	cases := []struct {
		presign, pending, want time.Duration
	}{
		{15 * time.Minute, time.Hour, 5 * time.Minute},
		{15 * time.Minute, time.Minute, 30 * time.Second},
		{2 * time.Minute, time.Hour, time.Minute},
		{time.Second, 15 * time.Minute, 500 * time.Millisecond},
		{0, 0, 0},
	}
	for _, tc := range cases {
		ttl := uploadIdempotencyTTL(tc.presign, tc.pending)
		if ttl != tc.want {
			t.Fatalf("uploadIdempotencyTTL(%v, %v) = %v, want %v", tc.presign, tc.pending, ttl, tc.want)
		}
		if tc.want > 0 {
			effective := min(tc.presign, tc.pending)
			if ttl >= effective {
				t.Fatalf("ttl %v must be strictly shorter than effective %v", ttl, effective)
			}
		}
	}
}
