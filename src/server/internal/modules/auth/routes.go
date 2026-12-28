package auth

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type exchange struct {
	request *http.Request
	writer  http.ResponseWriter
}
type exchangeKey struct{}

func exchangeFrom(ctx context.Context) exchange { return ctx.Value(exchangeKey{}).(exchange) }

// 仅在认证路由注册期间接入请求和响应，兼容仅带 Cookie 的空刷新请求。
func withExchange(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/api/v1/auth/refresh" && r.ContentLength == 0 {
			r.Body = io.NopCloser(strings.NewReader("{}"))
		}
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), exchangeKey{}, exchange{r, w})))
	})
}

func (s *Service) cookies(ctx context.Context, out Tokens) {
	cfg := s.cfg.Cookie
	mode := http.SameSiteLaxMode
	switch normalize(cfg.SameSite) {
	case "strict":
		mode = http.SameSiteStrictMode
	case "none":
		mode = http.SameSiteNoneMode
	}
	set := func(name, value string, age int64) {
		if value == "" {
			age = -1
		}
		http.SetCookie(exchangeFrom(ctx).writer, &http.Cookie{Name: name, Value: value, Path: "/", Domain: cfg.Domain, Secure: cfg.Secure, SameSite: mode, HttpOnly: name != "csrf_token", MaxAge: int(age)})
	}
	set("access_token", out.AccessToken, seconds(s.cfg.AccessTokenTTL))
	set("refresh_token", out.RefreshToken, seconds(s.cfg.RefreshTokenTTL))
	set("csrf_token", out.CSRFToken, seconds(s.cfg.RefreshTokenTTL))
}

type refreshInput struct {
	Token string `json:"refreshToken"`
}

func (s *Service) refresh(ctx context.Context, in refreshInput) (Tokens, error) {
	r := exchangeFrom(ctx).request
	explicit := len(r.Header.Values("Authorization")) > 0
	token, _, err := access(r)
	if err != nil && explicit {
		return Tokens{}, apperr.Unauthorized("")
	}
	if err == nil {
		c, err := s.verify(token)
		if err != nil && explicit {
			return Tokens{}, apperr.Unauthorized("")
		}
		if err == nil && c.Impersonation {
			return Tokens{}, apperr.Forbidden("")
		}
	}
	raw := in.Token
	usedCookie := false
	if c, err := r.Cookie("refresh_token"); err == nil {
		if err := csrf(r); err != nil {
			return Tokens{}, err
		}
		if raw != "" && raw != c.Value {
			return Tokens{}, apperr.Forbidden("")
		}
		raw = c.Value
		usedCookie = true
	}
	tid, sid, err := s.locator(raw)
	if err != nil {
		return Tokens{}, err
	}
	if usedCookie {
		if err := checkSessionBinding(r, sid); err != nil {
			return Tokens{}, err
		}
	}
	p, ver, err := s.session(ctx, tid, sid)
	if err != nil {
		return Tokens{}, err
	}
	if p.IsImpersonation {
		return Tokens{}, apperr.Forbidden("")
	}
	if _, err := s.current(ctx, p, ver); err != nil {
		return Tokens{}, err
	}
	out, err := s.issue(p, ver)
	if err != nil {
		return Tokens{}, err
	}
	if err := s.rotate(ctx, p, raw, out.RefreshToken); err != nil {
		return Tokens{}, err
	}
	s.cookies(ctx, out)
	return out, nil
}

func (s *Service) logout(ctx context.Context, _ struct{}) error {
	p, ok := PrincipalFromContext(ctx)
	if !ok {
		return apperr.Unauthorized("")
	}
	s.cookies(ctx, Tokens{})
	return s.RevokeSession(ctx, p)
}

func (s *Service) me(ctx context.Context) (identity, error) {
	v, ok := ctx.Value(identityKey{}).(identity)
	if !ok {
		return identity{}, apperr.Unauthorized("")
	}
	// 仅在读取资料时生成短期链接，普通鉴权无需访问存储。
	if v.Avatar.Type == "image" && s.provider != nil && v.Principal.TenantID != 0 {
		err := s.transaction(ctx, v.Principal.TenantID, func(tx *gorm.DB) error {
			v.AvatarURL = ResolveAvatarURL(ctx, tx, s.provider, v.Principal.TenantID, v.Principal.UserID, v.Avatar)
			return nil
		})
		if err != nil {
			v.AvatarURL = ""
		}
	}
	return v, nil
}

// RegisterRoutes 注册认证操作，复用调用者已配置的访问中间件链。
func (s *Service) RegisterRoutes(r *httpapi.Registry) error {
	for _, level := range []httpapi.AccessLevel{httpapi.AccessPublic, httpapi.AccessAccount, httpapi.AccessPlatformAdmin} {
		old, ok := r.AccessMiddleware[level]
		if level != httpapi.AccessPublic && len(old) == 0 {
			return errors.New("missing authentication middleware")
		}
		r.AccessMiddleware[level] = append([]httpapi.Middleware{withExchange}, old...)
		defer func() {
			if ok {
				r.AccessMiddleware[level] = old
			} else {
				delete(r.AccessMiddleware, level)
			}
		}()
	}
	op := func(id, method, path string, access httpapi.AccessLevel) httpapi.Operation {
		return httpapi.Operation{ID: id, Method: method, Path: "/api/v1/" + path, Access: access, Tags: []string{"auth"}}
	}
	return errors.Join(
		httpapi.HandleNoInput(r, op("authListSessions", "GET", "auth/sessions", httpapi.AccessAccount), s.personalSessions),
		httpapi.HandleNoOutput(r, op("authRevokeSession", "DELETE", "auth/sessions/{sessionId}", httpapi.AccessAccount), s.revokePersonal),
		httpapi.HandleNoOutput(r, op("authRevokeOtherSessions", "DELETE", "auth/sessions", httpapi.AccessAccount), s.revokeOthers),
		httpapi.HandleNoInput(r, op("platformListSessions", "GET", "platform/auth/sessions", httpapi.AccessPlatformAdmin), s.personalSessions),
		httpapi.HandleNoOutput(r, op("platformRevokeSession", "DELETE", "platform/auth/sessions/{sessionId}", httpapi.AccessPlatformAdmin), s.revokePersonal),
		httpapi.HandleNoOutput(r, op("platformRevokeOtherSessions", "DELETE", "platform/auth/sessions", httpapi.AccessPlatformAdmin), s.revokeOthers),
		httpapi.Handle(r, op("authUpdateProfile", "PATCH", "auth/profile", httpapi.AccessAccount), s.updateProfile),
		httpapi.Handle(r, op("platformUpdateProfile", "PATCH", "platform/auth/profile", httpapi.AccessPlatformAdmin), s.updateProfile),
		httpapi.Handle(r, op("authLogin", "POST", "auth/login", httpapi.AccessPublic), func(ctx context.Context, in loginInput) (Tokens, error) { return s.login(ctx, in, false) }),
		httpapi.Handle(r, op("authRefresh", "POST", "auth/refresh", httpapi.AccessPublic), s.refresh),
		httpapi.HandleNoOutput(r, op("authLogout", "POST", "auth/logout", httpapi.AccessAccount), s.logout),
		httpapi.HandleNoInput(r, op("authMe", "GET", "auth/me", httpapi.AccessAccount), s.me),
		httpapi.HandleNoOutput(r, op("authChangePassword", "POST", "auth/change-password", httpapi.AccessAccount), s.changePassword),
		httpapi.Handle(r, op("platformLogin", "POST", "platform/auth/login", httpapi.AccessPublic), func(ctx context.Context, in loginInput) (Tokens, error) { return s.login(ctx, in, true) }),
		httpapi.HandleNoOutput(r, op("platformLogout", "POST", "platform/auth/logout", httpapi.AccessPlatformAdmin), s.logout),
		httpapi.HandleNoInput(r, op("platformMe", "GET", "platform/auth/me", httpapi.AccessPlatformAdmin), s.me),
		httpapi.Handle(r, op("platformImpersonate", "POST", "platform/impersonations", httpapi.AccessPlatformAdmin), s.impersonate),
	)
}
