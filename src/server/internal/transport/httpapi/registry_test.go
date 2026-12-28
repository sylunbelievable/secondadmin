package httpapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func TestRouteTemplates(t *testing.T) {
	for _, engine := range []string{"gin", "iris14"} {
		build, err := httpapi.SelectEngine(engine)
		check(t, err)
		route := func(path string) httpapi.Route {
			return httpapi.Route{Method: "GET", Path: path, H: http.NotFoundHandler()}
		}
		if _, err := build([]httpapi.Route{route("/a/{id}/x"), route("/a/{name}/y")}); err == nil {
			t.Error("conflicting parameters accepted")
		}
		for _, path := range []string{"/a/{id:uint64}", "/a/{x}/{x}", "/a/:x", "/a//b", "/a/*", "/a/{a}b", "/a/"} {
			if _, err := build([]httpapi.Route{route(path)}); err == nil {
				t.Error(path)
			}
		}
	}
}

func TestRegistration(t *testing.T) {
	for _, name := range []string{"", "other"} {
		if _, err := httpapi.SelectEngine(name); err == nil {
			t.Errorf("accepted engine %q", name)
		}
	}
	r := httpapi.NewRegistry()
	add := func(id, path string, a httpapi.AccessLevel) error {
		return httpapi.HandleNoInput(r, httpapi.Operation{ID: id, Path: path, Method: "GET", Access: a}, func(context.Context) (string, error) { return "", nil })
	}
	check(t, add("root", "/", httpapi.AccessPublic))
	if add("root", "/other", httpapi.AccessPublic) == nil || add("duplicate", "/", httpapi.AccessPublic) == nil || add("missing", "/access", 0) == nil {
		t.Fatal("bad metadata accepted")
	}
	if add("unprotected", "/account", httpapi.AccessAccount) == nil || add("unprotected-admin", "/admin", httpapi.AccessTenantAdmin) == nil {
		t.Fatal("non-public operation accepted without access middleware")
	}
	for _, p := range []string{"", "a", "/a/", "/a//b", "/:id", "/{id:uint64}", "/a{b}", "/{a}.json", "/{a}/{a}", "/*", "/{9a}", "/{_a}", "/{id", "/../a"} {
		if err := add("invalid", p, httpapi.AccessPublic); err == nil {
			t.Errorf("accepted %q", p)
		}
	}
}

type Embedded struct {
	Text string `json:"text" required:"true"`
}

type typedInput struct {
	Embedded
	Code string `path:"code"`
	ID   uint64 `query:"id" required:"true"`
}

type output struct {
	ID     uint64                  `json:"id,string"`
	Events map[string][]*time.Time `json:"events,omitempty"`
}

func TestContract(t *testing.T) {
	reg := httpapi.NewRegistry()
	reg.AccessMiddleware[httpapi.AccessAccount] = []httpapi.Middleware{func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Header().Set("Checked", "yes"); next.ServeHTTP(w, r) })
	}}
	op := httpapi.Operation{ID: "typed", Method: "POST", Path: "/typed/{code}", Access: httpapi.AccessAccount}
	check(t, httpapi.Bind(reg, op, func(ctx context.Context, in typedInput) (output, error) {
		if in.Code != "dict" || in.Text != "ok" {
			t.Error(in)
		}
		return output{ID: in.ID}, nil
	}))
	for _, engine := range []string{"gin", "iris14"} {
		build, err := httpapi.SelectEngine(engine)
		check(t, err)
		h, err := build(reg.Routes())
		check(t, err)
		for id, status := range map[string]int{"0": 400, "bad": 400, "18446744073709551616": 400, "42": 200} {
			r := httptest.NewRequest("POST", "/typed/dict?id="+id, strings.NewReader(`{"text":"ok"}`))
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != status || w.Header().Get("Checked") != "yes" {
				t.Error(w)
			}
		}
	}
	info := httpapi.OpenAPIInfo{Title: "Test", Version: "1"}
	a, err := reg.OpenAPI31(info)
	check(t, err)
	b, err := reg.OpenAPI31(info)
	check(t, err)
	if !bytes.Equal(a, b) {
		t.Fatal("unstable OpenAPI")
	}
	var d map[string]any
	check(t, json.Unmarshal(a, &d))
	type obj = map[string]any
	components := d["components"].(obj)
	operation := d["paths"].(obj)[op.Path].(obj)["post"].(obj)
	schema := operation["requestBody"].(obj)["content"].(obj)["application/json"].(obj)["schema"].(obj)
	out := components["schemas"].(obj)["output"].(obj)
	if d["openapi"] != "3.1.0" || len(components["securitySchemes"].(obj)) != 2 || len(operation["security"].([]any)) != 2 || len(operation["parameters"].([]any)) != 2 || schema["required"].([]any)[0] != "text" || len(schema["properties"].(obj)) != 1 || out["properties"].(obj)["id"].(obj)["type"] != "string" || len(out["required"].([]any)) != 1 || !bytes.Contains(a, []byte("date-time")) {
		t.Fatal(string(a))
	}
}

func TestWriter(t *testing.T) {
	raw := httptest.NewRecorder()
	w := httpapi.NewResponseWriter(raw)
	if w.Committed() || w.Unwrap() != raw {
		t.Fatal("initial state")
	}
	_, err := w.Write([]byte("abc"))
	check(t, err)
	w.WriteHeader(403)
	w.(http.Flusher).Flush()
	if !raw.Flushed || !w.Committed() || w.Status() != 200 || w.BytesWritten() != 3 || raw.Code != 200 {
		t.Fatal("tracking")
	}
	if _, ok := w.(http.Hijacker); ok {
		t.Fatal("unexpected hijacker")
	}
	plain := struct{ http.ResponseWriter }{raw}
	if _, ok := httpapi.NewResponseWriter(plain).(http.Flusher); ok {
		t.Fatal("unexpected flusher")
	}
	both := struct {
		http.ResponseWriter
		http.Hijacker
	}{plain, nil}
	if _, ok := httpapi.NewResponseWriter(both).(http.Hijacker); !ok {
		t.Fatal("lost hijacker")
	}
}

func TestOperationMiddlewareOrder(t *testing.T) {
	for _, access := range []httpapi.AccessLevel{httpapi.AccessPublic, httpapi.AccessAccount} {
		reg := httpapi.NewRegistry()
		var order strings.Builder
		mark := func(name string) httpapi.Middleware {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					order.WriteString(name)
					next.ServeHTTP(w, r)
				})
			}
		}
		reg.AccessMiddleware[access] = []httpapi.Middleware{mark("A"), mark("B")}
		reg.OperationMiddleware["test"] = []httpapi.Middleware{mark("C"), mark("D")}
		op := httpapi.Operation{ID: "test", Method: "GET", Path: "/", Access: access, Middleware: []httpapi.Middleware{mark("E"), mark("F")}}
		check(t, httpapi.HandleNoInput(reg, op, func(context.Context) (string, error) { order.WriteString("H"); return "", nil }))
		reg.Routes()[0].H.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", "/", nil))
		if order.String() != "ABCDEFH" {
			t.Fatal(access, order.String())
		}
	}
}
