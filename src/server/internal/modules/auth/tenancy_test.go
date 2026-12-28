package auth

import (
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

// TestSingleTenantResolveRejectsOtherTenants 验证单租户模式下拒绝非绑定租户编码以及空配置。
func TestSingleTenantResolveRejectsOtherTenants(t *testing.T) {
	svc := NewService(config.Auth{
		JWTSecret:        "0123456789abcdef0123456789abcdef",
		TenancyMode:      config.TenancySingle,
		SingleTenantCode: "default",
	}, nil, nil, nil)

	if _, err := svc.resolve(t.Context(), "localhost:8080", "other"); err == nil || apperr.From(err).HTTPStatus != 400 {
		t.Fatalf("单租户模式应拒绝其他租户编码，实际: %v", err)
	}

	emptyCfg := NewService(config.Auth{
		JWTSecret:   "0123456789abcdef0123456789abcdef",
		TenancyMode: config.TenancySingle,
	}, nil, nil, nil)
	if _, err := emptyCfg.resolve(t.Context(), "localhost:8080", ""); err == nil || apperr.From(err).HTTPStatus != 400 {
		t.Fatalf("缺少默认租户编码时应拒绝登录，实际: %v", err)
	}
}
