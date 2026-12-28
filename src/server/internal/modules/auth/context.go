package auth

import (
	"context"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
)

// Principal 表示经签名和服务端会话共同确认的身份。
type Principal struct {
	UserID               uint64 `json:"userId,string"`
	TenantID             uint64 `json:"tenantId,string"`
	SessionID            string `json:"sessionId"`
	Username             string `json:"username"`
	IsPlatformAdmin      bool   `json:"isPlatformAdmin"`
	IsImpersonation      bool   `json:"isImpersonation"`
	ActorPlatformAdminID uint64 `json:"actorPlatformAdminId,string,omitempty"`
	ImpersonationReason  string `json:"impersonationReason,omitempty"`
}
type principalKey struct{}
type tokenExpiryKey struct{}

// WithPrincipal 同步数据库隔离范围与日志身份，代理会话仅拥有目标用户权限。
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	ctx = logger.WithUserID(ctx, p.UserID)
	if !p.IsPlatformAdmin && p.TenantID != 0 {
		ctx = db.WithTenant(ctx, p.TenantID)
		ctx = logger.WithTenantID(ctx, p.TenantID)
	}
	return context.WithValue(ctx, principalKey{}, p)
}

// PrincipalFromContext 提取已验证身份。
func PrincipalFromContext(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p, ok
}

// WithTokenExpiry 在请求上下文中记录访问令牌过期时间，供 SSE 等长连接绑定生命周期。
func WithTokenExpiry(ctx context.Context, exp time.Time) context.Context {
	return context.WithValue(ctx, tokenExpiryKey{}, exp)
}

// TokenExpiryFromContext 提取当前访问令牌过期时间。
func TokenExpiryFromContext(ctx context.Context) (time.Time, bool) {
	exp, ok := ctx.Value(tokenExpiryKey{}).(time.Time)
	return exp, ok && !exp.IsZero()
}
