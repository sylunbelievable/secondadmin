package main

import (
	"context"
	"net/http"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	apimod "github.com/sylunbelievable/secondadmin/server/internal/modules/api"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/audit"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/cron"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/department"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/dictionary"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/file"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/job"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/menu"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/notification"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/setting"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/tenant"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/user"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/authz"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

var info = httpapi.OpenAPIInfo{Title: "SecondAdmin API", Version: "2.0.0"}

// Ping 表示系统健康、运行引擎与租户运行模式响应。
type Ping struct {
	Status      string `json:"status"`
	Engine      string `json:"engine"`
	Environment string `json:"environment"`
	TenancyMode string `json:"tenancyMode"`
}

// EchoInput 表示系统回显契约测试入参。
type EchoInput struct {
	ID      uint64 `path:"id"`
	Message string `json:"message" required:"true"`
}

// Echo 表示系统回显契约测试响应。
type Echo struct {
	ID      uint64 `json:"id,string"`
	Message string `json:"message"`
}

// appDeps 汇总路由装配所需的业务与基础设施依赖；在仅导出 OpenAPI 模式下可为空。
type appDeps struct {
	DB         *db.DB
	Redis      redis.UniversalClient
	Logger     *zap.Logger
	IDs        *idgen.Generator
	Auth       *auth.Service
	Tenant     *tenant.Service
	Authorizer *authz.Authorizer
	AuditSink  *audit.OperationLogSink
	Storage    storage.Provider
	ExportOnly bool
}

// operations 注册全部 HTTP 契约路由与对应访问级别中间件。
func operations(c config.Config, deps appDeps) (*httpapi.Registry, error) {
	reg := httpapi.NewRegistry()

	if deps.ExportOnly {
		// 仅导出 OpenAPI 契约时挂载占位中间件，确保满足非公开路由强制声明中间件的启动不变量。
		noop := func(next http.Handler) http.Handler { return next }
		reg.AccessMiddleware[httpapi.AccessAccount] = []httpapi.Middleware{noop}
		reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{noop}
		reg.AccessMiddleware[httpapi.AccessPlatformAdmin] = []httpapi.Middleware{noop}
	} else {
		tenantAuth := deps.Auth.TenantAuthMiddleware()
		platformAuth := deps.Auth.PlatformAuthMiddleware()
		opAudit := operationLogMiddleware(deps.AuditSink, c.HTTP.Engine)

		reg.AccessMiddleware[httpapi.AccessAccount] = []httpapi.Middleware{tenantAuth, opAudit}
		reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{tenantAuth, opAudit, auth.CasbinMiddleware(deps.Authorizer)}
		reg.AccessMiddleware[httpapi.AccessPlatformAdmin] = []httpapi.Middleware{platformAuth}

		// 按操作挂载 Redis 滑动窗口限流与 HTTP Idempotency-Key 幂等防重
		if deps.Redis != nil {
			rl := func(scope string, limit int, window time.Duration) httpapi.Middleware {
				return middleware.RateLimit(middleware.RateLimitConfig{
					Client:  deps.Redis,
					Limit:   limit,
					Window:  window,
					KeyFunc: middleware.KeyByScope(scope, middleware.KeyByIP),
					Logger:  deps.Logger,
				})
			}
			reg.OperationMiddleware["authLogin"] = []httpapi.Middleware{rl("auth_login", 20, time.Minute)}
			reg.OperationMiddleware["platformLogin"] = []httpapi.Middleware{rl("platform_login", 10, time.Minute)}
			reg.OperationMiddleware["authRefresh"] = []httpapi.Middleware{rl("auth_refresh", 60, time.Minute)}
			reg.OperationMiddleware["platformImpersonate"] = []httpapi.Middleware{rl("platform_impersonate", 10, time.Minute)}
			reg.OperationMiddleware["userReset"] = []httpapi.Middleware{rl("user_reset", 20, time.Minute)}

			lockTTL := max(30*time.Second, c.HTTP.RequestTimeout+5*time.Second)
			idem := middleware.Idempotency(middleware.IdempotencyConfig{
				Client:  deps.Redis,
				TTL:     24 * time.Hour,
				LockTTL: lockTTL,
				Logger:  deps.Logger,
			})
			for _, opID := range []string{
				"jobExportUsers",
				"jobReplay",
				"cronTenantCreate",
				"cronTenantRunNow",
				"platformCronCreate",
				"platformCronRunNow",
				"userCreate",
				"roleCreate",
				"createTenant",
				"deptCreate",
				"notificationDispatch",
				"settingCreate",
				"platformSettingCreate",
			} {
				reg.OperationMiddleware[opID] = append(reg.OperationMiddleware[opID], idem)
			}
			// 预签名直传 URL 的实际有效受 min(PresignPutTTL, PendingTTL) 约束，幂等回放窗口必须严格短于该有效时长。
			if uploadTTL := uploadIdempotencyTTL(c.Storage.PresignPutTTL, c.Storage.PendingTTL); uploadTTL > 0 {
				uploadIdem := middleware.Idempotency(middleware.IdempotencyConfig{
					Client:  deps.Redis,
					TTL:     uploadTTL,
					LockTTL: lockTTL,
					Logger:  deps.Logger,
				})
				reg.OperationMiddleware["fileInitUpload"] = append(reg.OperationMiddleware["fileInitUpload"], uploadIdem)
			}
		}
	}

	// 系统基础契约端点
	if err := httpapi.HandleNoInput(reg, httpapi.Operation{
		ID:      "systemPing",
		Method:  "GET",
		Path:    "/api/v1/system/ping",
		Access:  httpapi.AccessPublic,
		Summary: "查询服务运行状态与当前 HTTP 引擎",
		Tags:    []string{"system"},
	}, func(context.Context) (Ping, error) {
		mode := c.Auth.TenancyMode
		if mode == "" {
			mode = config.TenancyMulti
		}
		return Ping{Status: "ok", Engine: c.HTTP.Engine, Environment: c.Environment, TenancyMode: mode}, nil
	}); err != nil {
		return nil, err
	}
	if err := httpapi.Handle(reg, httpapi.Operation{
		ID:      "systemEcho",
		Method:  "POST",
		Path:    "/api/v1/system/echo/{id}",
		Access:  httpapi.AccessPublic,
		Summary: "校验路径 uint64 参数与请求体编解码",
		Tags:    []string{"system"},
	}, func(ctx context.Context, in EchoInput) (Echo, error) {
		return Echo{ID: in.ID, Message: in.Message}, nil
	}); err != nil {
		return nil, err
	}

	// 认证与平台租户控制面路由
	authSvc := deps.Auth
	if authSvc == nil {
		authSvc = auth.NewService(c.Auth, nil, nil, nil)
	}
	if err := authSvc.RegisterRoutes(reg); err != nil {
		return nil, err
	}
	if err := authSvc.RegisterSessionAdminRoutes(reg); err != nil {
		return nil, err
	}
	tenantSvc := deps.Tenant
	if tenantSvc == nil {
		tenantSvc = tenant.NewService(nil, nil, nil)
	}
	if err := tenantSvc.RegisterRoutes(reg); err != nil {
		return nil, err
	}

	// 租户 RBAC 与系统业务模块路由
	var revoker user.SessionRevoker
	if deps.Auth != nil {
		revoker = deps.Auth
	}
	if err := user.Register(reg, deps.DB, deps.IDs, revoker, deps.Storage); err != nil {
		return nil, err
	}
	if err := department.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	if err := role.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	if err := menu.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	if err := apimod.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	if err := dictionary.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	if err := audit.Register(reg, deps.DB); err != nil {
		return nil, err
	}
	if err := file.Register(reg, deps.DB, deps.IDs, deps.Storage, c.Storage); err != nil {
		return nil, err
	}
	if err := job.Register(reg, deps.DB); err != nil {
		return nil, err
	}
	if err := cron.Register(reg, deps.DB, deps.IDs, nil); err != nil {
		return nil, err
	}
	if err := notification.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	if err := setting.Register(reg, deps.DB, deps.IDs); err != nil {
		return nil, err
	}
	return reg, nil
}

// uploadIdempotencyTTL 计算预签名上传接口的幂等缓存有效期，严格按 min(PresignPutTTL, PendingTTL) 的一半且封顶 5 分钟。
func uploadIdempotencyTTL(presignTTL, pendingTTL time.Duration) time.Duration {
	effective := presignTTL
	if pendingTTL > 0 && (effective <= 0 || pendingTTL < effective) {
		effective = pendingTTL
	}
	if effective <= 0 {
		return 0
	}
	return min(effective/2, 5*time.Minute)
}

// operationLogMiddleware 在租户认证通过后异步记录写操作审计日志，不阻塞业务请求。
func operationLogMiddleware(sink *audit.OperationLogSink, engine string) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if sink == nil || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
				next.ServeHTTP(w, r)
				return
			}
			start := time.Now()
			rw, ok := w.(httpapi.ResponseWriter)
			if !ok {
				rw = httpapi.NewResponseWriter(w)
			}
			next.ServeHTTP(rw, r)
			p, ok := auth.PrincipalFromContext(r.Context())
			if !ok || p.IsPlatformAdmin || p.TenantID == 0 {
				return
			}
			sink.TryWrite(audit.Record{
				AuditRecord: middleware.AuditRecord{
					RequestID: logger.RequestIDFromContext(r.Context()),
					Engine:    engine,
					Method:    r.Method,
					Route:     r.Pattern,
					ClientIP:  middleware.ClientIPFromContext(r.Context()),
					Status:    rw.Status(),
					Bytes:     rw.BytesWritten(),
					Duration:  time.Since(start),
				},
				TenantID:             p.TenantID,
				UserID:               p.UserID,
				ActorPlatformAdminID: p.ActorPlatformAdminID,
				Username:             p.Username,
				Path:                 r.URL.Path,
				CreatedAt:            time.Now(),
			})
		})
	}
}
