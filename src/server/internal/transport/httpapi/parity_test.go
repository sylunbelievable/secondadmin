package httpapi_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

type input struct {
	ID      uint64 `path:"id"`
	Message string `json:"message" required:"true"`
}

type result struct {
	ID      uint64 `json:"id,string"`
	Message string `json:"message"`
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func fixture(t *testing.T, engine string, audit chan middleware.AuditRecord) http.Handler {
	reg := httpapi.NewRegistry()
	check(t, httpapi.Handle(reg, httpapi.Operation{ID: "echo", Access: httpapi.AccessPublic, Method: "POST", Path: "/echo/{id}"}, func(ctx context.Context, in input) (result, error) { return result{in.ID, in.Message}, nil }))
	check(t, httpapi.HandleNoInput(reg, httpapi.Operation{ID: "ping", Access: httpapi.AccessPublic, Method: "GET", Path: "/ping"}, func(context.Context) (string, error) { return "pong", nil }))
	check(t, httpapi.HandleNoInput(reg, httpapi.Operation{ID: "internal", Access: httpapi.AccessPublic, Method: "GET", Path: "/internal"}, func(context.Context) (string, error) { return "", apperr.Internal(errors.New("secret db error")) }))
	routes := append(reg.Routes(),
		httpapi.Route{Method: "DELETE", Path: "/echo/{id}", H: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })},
		httpapi.Route{Method: "GET", Path: "/panic", H: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { panic("secret") })},
		httpapi.Route{Method: "GET", Path: "/partial", H: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(202)
			fmt.Fprint(w, "part")
			panic("secret")
		})},
		httpapi.Route{Method: "GET", Path: "/ip", H: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, middleware.ClientIPFromContext(r.Context()))
		})},
		httpapi.Route{Method: "GET", Path: "/timeout", H: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-r.Context().Done():
				fmt.Fprint(w, r.Context().Err())
			case <-time.After(time.Second):
				t.Error("missing deadline")
			}
		})},
	)
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	h, err := build(routes)
	check(t, err)
	h, err = middleware.Chain(h, config.HTTP{Engine: engine, RequestTimeout: 20 * time.Millisecond, MaxBodyBytes: 48, TrustedProxies: []string{"10.0.0.0/8", "127.0.0.1"}, CORSOrigins: []string{"https://allowed.test"}}, zap.NewNop(), metrics.NewRegistry(), audit)
	check(t, err)
	return h
}

func TestParity(t *testing.T) {
	type response struct {
		status  int
		body    string
		headers http.Header
	}
	gold := map[string]response{}
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			audit := make(chan middleware.AuditRecord, 1)
			h := fixture(t, engine, audit)
			request := func(method, path, body, id, addr, origin string) *httptest.ResponseRecorder {
				r := httptest.NewRequest(method, path, strings.NewReader(body))
				r.RemoteAddr = addr
				r.Header.Set("X-Request-ID", id)
				r.Header.Set("X-Forwarded-For", "192.0.2.42, 10.1.1.1")
				if origin != "" {
					r.Header.Set("Origin", origin)
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				return w
			}
			const valid = `{"message":"hello"}`
			const internal = `{"code":"INTERNAL_ERROR","message":"internal server error","requestId":"a.B-1_"}`
			for _, tc := range []struct {
				method, path, body string
				status             int
				want               string
			}{
				{"POST", "/echo/42", valid, 200, `{"code":"OK","data":{"id":"42","message":"hello"},"requestId":"a.B-1_"}`},
				{"GET", "/ping", "", 200, `{"code":"OK","data":"pong","requestId":"a.B-1_"}`},
				{"POST", "/echo/0", valid, 400, "INVALID_PATH_PARAM"},
				{"POST", "/echo/abc", valid, 400, "INVALID_PATH_PARAM"},
				{"POST", "/echo/-1", valid, 400, "INVALID_PATH_PARAM"},
				{"POST", "/echo/42", `{"id":1,"message":"hello"}`, 400, "INVALID_JSON"},
				{"POST", "/echo/42", valid + "{}", 400, "INVALID_JSON"},
				{"POST", "/echo/42", "{", 400, "INVALID_JSON"},
				{"POST", "/echo/42", "{}", 400, "INVALID_JSON"},
				{"POST", "/echo/42", valid + strings.Repeat(" ", 60), 413, "PAYLOAD_TOO_LARGE"},
				{"GET", "/missing", "", 404, "NOT_FOUND"},
				{"GET", "/echo/42", "", 405, "METHOD_NOT_ALLOWED"},
				{"OPTIONS", "/echo/42", "", 204, ""},
				{"GET", "/ping/", "", 404, "NOT_FOUND"},
				{"GET", "/ping%2F", "", 400, "INVALID_PATH"},
				{"GET", "/pi%2fng", "", 400, "INVALID_PATH"},
				{"GET", "/pi%5Cng", "", 400, "INVALID_PATH"},
				{"GET", "/a/%2e%2e/ping", "", 400, "INVALID_PATH"},
				{"GET", "/panic", "", 500, internal},
				{"GET", "/partial", "", 202, "part"},
				{"GET", "/internal", "", 500, internal},
				{"GET", "/timeout", "", 200, "context deadline exceeded"},
			} {
				t.Run(tc.method+tc.path, func(t *testing.T) {
					w := request(tc.method, tc.path, tc.body, "a.B-1_", "127.0.0.1:80", "")
					got := response{w.Code, w.Body.String(), w.Result().Header}
					if got.status != tc.status || !strings.Contains(got.body, tc.want) || (strings.HasPrefix(tc.want, "{") || tc.status == 202 || tc.status == 204) && got.body != tc.want || got.headers.Get("X-Request-ID") != "a.B-1_" {
						t.Errorf("unexpected %+v", got)
					}
					if (tc.status == 405 || tc.status == 204) && got.headers.Get("Allow") != "DELETE, POST" {
						t.Error(got.headers)
					}
					key := tc.method + tc.path + tc.body
					if engine == "gin" {
						gold[key] = got
					} else if !reflect.DeepEqual(gold[key], got) {
						t.Errorf("gin %+v iris %+v", gold[key], got)
					}
				})
			}
			select {
			case record := <-audit:
				if record.Route != "/echo/{id}" || record.Status != 200 || record.Bytes == 0 || record.ClientIP != "192.0.2.42" {
					t.Error(record)
				}
			default:
				t.Error("no audit")
			}
			for _, id := range []string{"bad value", "", strings.Repeat("x", 65)} {
				w := request("GET", "/ping", "", id, "", "")
				u, err := uuid.Parse(w.Header().Get("X-Request-ID"))
				if err != nil || u.Version() != 4 || !strings.Contains(w.Body.String(), u.String()) {
					t.Error(w)
				}
			}
			for addr, want := range map[string]string{"10.2.2.2:80": "192.0.2.42", "192.0.2.9:80": "192.0.2.9"} {
				if got := request("GET", "/ip", "", "id", addr, "").Body.String(); got != want {
					t.Error(got)
				}
			}
			origin := "https://allowed.test"
			w := request("OPTIONS", "/ping", "", "id", "", origin)
			if w.Code != 204 || w.Header().Get("Access-Control-Allow-Origin") != origin || w.Header().Get("Access-Control-Allow-Credentials") != "true" || w.Header().Get("Vary") != "Origin" {
				t.Error(w)
			}
			w = request("GET", "/ping", "", "id", "", "https://evil.test")
			if w.Code != 403 || w.Header().Get("Access-Control-Allow-Origin") != "" {
				t.Error(w)
			}
		})
	}
}
