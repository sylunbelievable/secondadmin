package auth

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/authz"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type identityKey struct{}

func reject(w http.ResponseWriter, r *http.Request, err error) {
	e := apperr.From(err)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(e.HTTPStatus)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": e.Code, "message": e.PublicMessage(), "requestId": logger.RequestIDFromContext(r.Context())})
}

// 双提交校验要求非空唯一请求头，并以常量时间比较 Cookie。
func csrf(r *http.Request) error {
	c, err := r.Cookie("csrf_token")
	h := r.Header.Values("X-CSRF-Token")
	if err != nil || c.Value == "" || len(h) != 1 || subtle.ConstantTimeCompare([]byte(c.Value), []byte(h[0])) != 1 {
		return apperr.Forbidden("invalid CSRF token")
	}
	return nil
}

// checkSessionBinding 在 Cookie 认证请求携带页面已确认的 X-Session-ID 时，强制校验其与当前认证会话一致，
// 防止另一标签页晚到的刷新响应覆写共享 Cookie 后导致跨租户/跨身份误提交。
func checkSessionBinding(r *http.Request, sessionID string) error {
	h := r.Header.Values("X-Session-ID")
	if len(h) == 0 {
		return nil
	}
	if len(h) != 1 || sessionID == "" || subtle.ConstantTimeCompare([]byte(h[0]), []byte(sessionID)) != 1 {
		return apperr.Conflict("SESSION_MISMATCH", "session mismatch")
	}
	return nil
}

// 显式认证头优先，任何格式错误均拒绝，禁止回退到浏览器凭证。
func access(r *http.Request) (string, bool, error) {
	if h := r.Header.Values("Authorization"); len(h) > 0 {
		if len(h) != 1 || !strings.HasPrefix(h[0], "Bearer ") {
			return "", false, apperr.Unauthorized("")
		}
		return strings.TrimPrefix(h[0], "Bearer "), false, nil
	}
	cookie, err := r.Cookie("access_token")
	if err != nil {
		return "", false, apperr.Unauthorized("")
	}
	return cookie.Value, true, nil
}

func (s *Service) authenticate(r *http.Request, platform bool) (identity, time.Time, error) {
	raw, cookie, err := access(r)
	if err != nil {
		return identity{}, time.Time{}, err
	}
	c, err := s.verify(raw)
	if err != nil {
		return identity{}, time.Time{}, err
	}
	if c.Platform != platform {
		return identity{}, time.Time{}, apperr.Forbidden("")
	}
	if cookie {
		if err := checkSessionBinding(r, c.SessionID); err != nil {
			return identity{}, time.Time{}, err
		}
		if r.Method != "GET" && r.Method != "HEAD" && r.Method != "OPTIONS" {
			if err := csrf(r); err != nil {
				return identity{}, time.Time{}, err
			}
		}
	}
	// 只接受签名声明与服务器会话一致的身份，不读取外部租户请求头。
	p, ver, err := s.session(r.Context(), c.TenantID, c.SessionID)
	if err != nil {
		return identity{}, time.Time{}, err
	}
	if p.UserID != c.UserID || p.IsImpersonation != c.Impersonation || ver != c.sessionVersions {
		return identity{}, time.Time{}, apperr.Unauthorized("")
	}
	me, err := s.current(r.Context(), p, ver)
	if err != nil {
		return identity{}, time.Time{}, err
	}
	return me, time.Unix(c.Expires, 0), nil
}

func (s *Service) authenticateMiddleware(platform bool) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			me, exp, err := s.authenticate(r, platform)
			if err != nil {
				reject(w, r, err)
				return
			}
			ctx := WithTokenExpiry(WithPrincipal(r.Context(), me.Principal), exp)
			next.ServeHTTP(w, r.WithContext(context.WithValue(ctx, identityKey{}, me)))
		})
	}
}

// TenantAuthMiddleware 仅允许普通和代理租户会话。
func (s *Service) TenantAuthMiddleware() httpapi.Middleware { return s.authenticateMiddleware(false) }

// PlatformAuthMiddleware 仅允许独立平台会话。
func (s *Service) PlatformAuthMiddleware() httpapi.Middleware { return s.authenticateMiddleware(true) }

// CasbinMiddleware 仅授权租户用户，策略服务异常时拒绝放行。
func CasbinMiddleware(a *authz.Authorizer) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			p, ok := PrincipalFromContext(r.Context())
			if !ok || p.IsPlatformAdmin || p.TenantID == 0 {
				reject(w, r, apperr.Forbidden(""))
				return
			}
			if a == nil {
				reject(w, r, apperr.ServiceUnavailable("", nil))
				return
			}
			allowed, err := a.Enforce(r.Context(), p.TenantID, p.UserID, r.URL.Path, r.Method)
			if err != nil {
				reject(w, r, apperr.ServiceUnavailable("", err))
				return
			}
			if !allowed {
				reject(w, r, apperr.Forbidden(""))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
