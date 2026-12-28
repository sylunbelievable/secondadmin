package middleware

import (
	"crypto/rand"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func testRedis(t *testing.T) *redis.Client {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未配置测试 Redis")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { client.Close() })
	return client
}

func serve(h http.Handler, r *http.Request) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func request(key, body string) *http.Request {
	r := httptest.NewRequest("POST", "/test", strings.NewReader(body))
	if key != "" {
		r.Header.Set("Idempotency-Key", key)
	}
	return r
}

func TestRateLimit(t *testing.T) {
	c := RateLimitConfig{Client: testRedis(t), Prefix: rand.Text(), Window: 300 * time.Millisecond, Limit: 2}
	h := RateLimit(c)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) }))
	for i, status := range []int{204, 204, 429, 204} {
		if i == 3 {
			time.Sleep(c.Window + 50*time.Millisecond)
		}
		w := serve(h, request("", ""))
		if w.Code != status || w.Header().Get("X-RateLimit-Limit") != "2" || w.Header().Get("X-RateLimit-Remaining") != strconv.Itoa([]int{1, 0, 0, 1}[i]) {
			t.Fatal(i, w)
		}
		if status == 429 && (w.Header().Get("Retry-After") != "1" || !strings.Contains(w.Body.String(), "请求过于频繁")) {
			t.Fatal(w)
		}
	}
}

func TestRateLimitFailure(t *testing.T) {
	client := redis.NewClient(&redis.Options{Addr: "127.0.0.1:1"})
	client.Close()
	for open, status := range map[bool]int{true: 404, false: 503} {
		h := RateLimit(RateLimitConfig{Client: client, Limit: 1, Window: time.Second, FailOpen: open})(http.NotFoundHandler())
		if w := serve(h, request("", "")); w.Code != status {
			t.Fatal(w)
		}
	}
}

func TestKeys(t *testing.T) {
	r := request("", "")
	r.RemoteAddr = "127.0.0.1:42"
	key := KeyByScope("test", KeyByHeaderOrIP("X-User"))
	if key(r) != "test:127.0.0.1" {
		t.Fatal(key(r))
	}
	r.Header.Set("X-Forwarded-For", "192.0.2.1")
	real, err := RealIP([]string{"127.0.0.1"})
	if err != nil {
		t.Fatal(err)
	}
	serve(real(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key(r) != "test:192.0.2.1" {
			t.Fatal(key(r))
		}
		r.Header.Set("X-User", "alice")
		if key(r) != "test:alice" {
			t.Fatal(key(r))
		}
	})), r)
}

func TestIdempotencyEngines(t *testing.T) {
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			c := IdempotencyConfig{Client: testRedis(t), Prefix: rand.Text(), MaxCacheBytes: 8}
			var calls atomic.Int32
			started, release := make(chan struct{}), make(chan struct{})
			defer close(release)
			handler := Idempotency(c)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				body, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
				}
				w.Header().Set("Content-Type", "application/example")
				switch string(body) {
				case "wait":
					select {
					case started <- struct{}{}:
					case <-time.After(time.Second):
						t.Error("等待超时")
						return
					}
					<-release
				case "fail":
					w.WriteHeader(500)
					return
				case "bad":
					w.WriteHeader(422)
				default:
					w.WriteHeader(201)
				}
				w.Write(body)
			}))
			build, err := httpapi.SelectEngine(engine)
			if err != nil {
				t.Fatal(err)
			}
			h, err := build([]httpapi.Route{{Path: "/test", Method: "POST", H: handler}})
			if err != nil {
				t.Fatal(err)
			}
			run := func(body string, tenant, user uint64) *httptest.ResponseRecorder {
				r := request("test-key", body)
				ctx := logger.WithUserID(logger.WithTenantID(r.Context(), tenant), user)
				return serve(h, r.WithContext(ctx))
			}
			first := run("hello", 1, 2)
			again := run("hello", 1, 2)
			if first.Code != 201 || again.Code != 201 || again.Body.String() != "hello" || again.Header().Get("Content-Type") != "application/example" || again.Header().Get("X-Idempotency-Replayed") != "true" || calls.Load() != 1 {
				t.Fatal(first, again, calls.Load())
			}
			if w := run("other", 1, 2); w.Code != 409 || !strings.Contains(w.Body.String(), "IDEMPOTENCY_KEY_REUSED") {
				t.Fatal(w)
			}
			if run("hello", 2, 2).Code != 201 || run("hello", 1, 3).Code != 201 || calls.Load() != 3 {
				t.Fatal("身份隔离失败")
			}
			for range 2 {
				if w := serve(h, request("fail-key", "fail")); w.Code != 500 {
					t.Fatal(w)
				}
				if w := serve(h, request("long-key", "123456789")); w.Body.String() != "123456789" {
					t.Fatal(w)
				}
				if w := serve(h, request("bad-input", "bad")); w.Code != 422 {
					t.Fatal(w)
				}
			}
			if calls.Load() != 8 {
				t.Fatal(calls.Load())
			}
			done := make(chan *httptest.ResponseRecorder, 1)
			go func() { done <- serve(h, request("wait-key", "wait")) }()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("请求未启动")
			}
			w := serve(h, request("wait-key", "wait"))
			if w.Code != 409 || !strings.Contains(w.Body.String(), "IDEMPOTENCY_IN_PROGRESS") {
				t.Fatal(w)
			}
			release <- struct{}{}
			if w := <-done; w.Code != 200 || calls.Load() != 9 {
				t.Fatal(w, calls.Load())
			}
		})
	}
}

func TestIdempotencyValidation(t *testing.T) {
	h := Idempotency(IdempotencyConfig{RequireKey: true})(http.NotFoundHandler())
	for _, key := range []string{"", "short", "bad key!", "  ", strings.Repeat("a", 129), "duplicate"} {
		r := request(key, "")
		if key == "duplicate" {
			r.Header.Add("Idempotency-Key", key)
		}
		if w := serve(h, r); w.Code != 400 || !strings.Contains(w.Body.String(), "INVALID_IDEMPOTENCY_KEY") {
			t.Fatal(w)
		}
	}
	for _, method := range []string{"GET", "HEAD", "OPTIONS"} {
		if w := serve(h, httptest.NewRequest(method, "/test", nil)); w.Code != 404 {
			t.Fatal(w)
		}
	}
	if w := serve(Idempotency(IdempotencyConfig{})(http.NotFoundHandler()), request("", "")); w.Code != 404 {
		t.Fatal(w)
	}
}

func TestPanicAndBodyLimit(t *testing.T) {
	c := IdempotencyConfig{Client: testRedis(t), Prefix: rand.Text(), ScopeFunc: KeyByIP}
	h := BodyLimit(5)(Idempotency(c)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("测试") })))
	if w := serve(h, request("test-key", "123456")); w.Code != 413 {
		t.Fatal(w)
	}
	for range 2 {
		func() {
			defer func() {
				if recover() != "测试" {
					t.Fatal("请求未执行")
				}
			}()
			serve(h, request("test-key", "12345"))
		}()
	}
}

func TestExpiredClaimCannotOverwriteSuccessor(t *testing.T) {
	client := testRedis(t)
	c := IdempotencyConfig{Client: client, Prefix: rand.Text(), LockTTL: 50 * time.Millisecond}
	var h http.Handler
	calls := 0
	h = Idempotency(c)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			// 模拟旧请求尚未完成，同一载荷已被新请求接管。
			time.Sleep(100 * time.Millisecond)
			if got := serve(h, request("same-key", "same")).Body.String(); got != "new" {
				t.Fatal(got)
			}
			w.Write([]byte("old"))
			return
		}
		w.Write([]byte("new"))
	}))
	if got := serve(h, request("same-key", "same")).Body.String(); got != "old" {
		t.Fatal(got)
	}
	if got := serve(h, request("same-key", "same")).Body.String(); got != "new" || calls != 2 {
		t.Fatal(got, calls)
	}
}

func TestCORSAllowsIdempotencyKey(t *testing.T) {
	h := CORS([]string{"https://admin.example.com"})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(200)
	}))
	req := httptest.NewRequest(http.MethodOptions, "/api/v1/jobs/exports/users", nil)
	req.Header.Set("Origin", "https://admin.example.com")
	w := serve(h, req)
	if w.Code != 204 {
		t.Fatalf("expected 204, got %d", w.Code)
	}
	if !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "Idempotency-Key") {
		t.Fatalf("missing Idempotency-Key in Allow-Headers: %q", w.Header().Get("Access-Control-Allow-Headers"))
	}
	if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "X-Idempotency-Replayed") {
		t.Fatalf("missing X-Idempotency-Replayed in Expose-Headers: %q", w.Header().Get("Access-Control-Expose-Headers"))
	}
}
