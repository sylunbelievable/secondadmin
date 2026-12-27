package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
)

// TestPrincipalScope 验证数据库与日志共享已认证的租户身份。
func TestPrincipalScope(t *testing.T) {
	p := Principal{UserID: 17, TenantID: 23}
	ctx := WithPrincipal(t.Context(), p)
	got, ok := PrincipalFromContext(ctx)
	tid, _ := db.TenantFromContext(ctx)
	logged, _ := logger.TenantIDFromContext(ctx)
	uid, _ := logger.UserIDFromContext(ctx)
	if !ok || got != p || tid != p.TenantID || logged != tid || uid != p.UserID {
		t.Fatal("租户身份未同步")
	}
	req := httptest.NewRequest("GET", "/", nil).WithContext(ctx)
	w := httptest.NewRecorder()
	CasbinMiddleware(nil)(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("授权异常时放行") })).ServeHTTP(w, req)
	if w.Code != 503 {
		t.Fatal(w.Code)
	}
}

// TestStrictHeader 确认错误、空白和重复认证头均不能使用已有 Cookie。
func TestStrictHeader(t *testing.T) {
	for _, headers := range [][]string{{""}, {"Basic abc"}, {"Bearer abc", "Bearer def"}} {
		req := httptest.NewRequest("GET", "/", nil)
		req.AddCookie(&http.Cookie{Name: "access_token", Value: "cookie"})
		req.Header["Authorization"] = headers
		if _, _, err := access(req); err == nil {
			t.Fatal("错误认证头被接受")
		}
	}
}

// TestTokenBinding 验证刷新凭证不可篡改，访问凭证保留大整数精度。
func TestTokenBinding(t *testing.T) {
	s := NewService(config.Auth{JWTSecret: "test-only-key-01234567890123456789", AccessTokenTTL: time.Minute}, nil, nil, nil)
	p := Principal{UserID: 1<<60 + 1, TenantID: 1<<60 + 3, SessionID: newSID()}
	ver := sessionVersions{1700000000000000001, 2, 3}
	tokens, err := s.issue(p, ver)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := s.verify(tokens.AccessToken)
	if err != nil || claims.sessionVersions != ver || claims.UserID != p.UserID || claims.TenantID != p.TenantID {
		t.Fatal("身份精度丢失")
	}
	if _, _, err := s.locator(tokens.RefreshToken + "A"); err == nil {
		t.Fatal("接受了篡改的刷新凭证")
	}
}

// TestSessionBindingHeader 验证 Cookie 请求携带 X-Session-ID 时必须与认证主体一致。
func TestSessionBindingHeader(t *testing.T) {
	req := httptest.NewRequest("POST", "/api/v1/users", nil)
	if err := checkSessionBinding(req, "sid-a"); err != nil {
		t.Fatalf("未携带 X-Session-ID 时应兼容放行: %v", err)
	}
	req.Header.Set("X-Session-ID", "sid-a")
	if err := checkSessionBinding(req, "sid-a"); err != nil {
		t.Fatalf("一致的 X-Session-ID 应通过: %v", err)
	}
	req.Header.Set("X-Session-ID", "sid-b")
	if err := checkSessionBinding(req, "sid-a"); err == nil {
		t.Fatal("不一致的 X-Session-ID（跨标签 Cookie 覆写竞态）未被拦截")
	}
	req.Header.Add("X-Session-ID", "sid-a")
	if err := checkSessionBinding(req, "sid-a"); err == nil {
		t.Fatal("重复 X-Session-ID 请求头未被拦截")
	}
}
