package routing

import (
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/wire"
)

type Route struct {
	Method, Path string
	H            http.Handler
}

var param = regexp.MustCompile(`^\{[a-zA-Z][a-zA-Z0-9_]*\}$`)
var method = regexp.MustCompile(`^[A-Z]+$`)

func Validate(routes []Route) error {
	seen := map[string]bool{}
	prefixes := map[string]string{}
	for _, rt := range routes {
		p := rt.Path
		if rt.H == nil || !method.MatchString(rt.Method) || !strings.HasPrefix(p, "/") || strings.ContainsAny(p, ":*?#%\\ \t\r\n") {
			return fmt.Errorf("invalid route %s %q", rt.Method, p)
		}
		names := map[string]bool{}
		parts := strings.Split(p, "/")
		for i, s := range parts[1:] {
			if param.MatchString(s) && !names[s] {
				// Gin shares parameter nodes across routes with a common prefix.
				prefix := rt.Method + " " + strings.Join(parts[:i+1], "/")
				if old, ok := prefixes[prefix]; ok && old != s {
					return fmt.Errorf("conflicting parameters %s and %s below %s", old, s, prefix)
				}
				prefixes[prefix] = s
				names[s] = true
				parts[i+1] = "{}"
				continue
			}
			if strings.ContainsAny(s, "{}") || s == "." || s == ".." || s == "" && p != "/" {
				return fmt.Errorf("invalid route segment %q in %q", s, p)
			}
		}
		key := rt.Method + " " + strings.Join(parts, "/")
		if seen[key] {
			return fmt.Errorf("duplicate route %s", key)
		}
		seen[key] = true
	}
	return nil
}

// Only scan templates on misses and OPTIONS. Neither router owns error payloads.
func Fallback(routes []Route) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Del("Allow")
		parts := strings.Split(r.URL.Path, "/")
		var allow []string
	outer:
		for _, rt := range routes {
			tpl := strings.Split(rt.Path, "/")
			if len(parts) != len(tpl) {
				continue
			}
			for i, s := range tpl {
				if s != parts[i] && !(strings.HasPrefix(s, "{") && parts[i] != "") {
					continue outer
				}
			}
			allow = append(allow, rt.Method)
		}
		if len(allow) == 0 {
			wire.Error(w, r, apperr.NotFound(""))
			return
		}
		slices.Sort(allow)
		w.Header().Set("Allow", strings.Join(slices.Compact(allow), ", "))
		if r.Method == "OPTIONS" {
			w.WriteHeader(204)
			return
		}
		wire.Error(w, r, apperr.MethodNotAllowed(""))
	}
}

func Guard(h http.Handler, miss http.HandlerFunc) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Pattern = ""
		p := r.URL.Path
		raw := strings.ToLower(r.URL.EscapedPath())
		if strings.Contains(raw, "%2f") || strings.Contains(raw, "%5c") || strings.Contains(p, "\\") || strings.Contains(p, "//") || strings.Contains(p+"/", "/../") || strings.Contains(p+"/", "/./") {
			wire.Error(w, r, apperr.BadRequest("INVALID_PATH", "invalid request path"))
			return
		}
		if r.Method == "OPTIONS" || len(p) > 1 && strings.HasSuffix(p, "/") {
			miss(w, r)
			return
		}
		h.ServeHTTP(w, r)
	})
}
