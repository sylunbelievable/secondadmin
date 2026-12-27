package audit

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/plugin/dbresolver"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

// Register 注册审计路由，权限由统一注册表校验。
func Register(r *httpapi.Registry, d *db.DB) error {
	s := service{Store: system.Store{DB: d}}
	return errors.Join(
		httpapi.Handle(r, httpapi.Operation{ID: "auditLogin", Method: "GET", Path: "/api/v1/audit/login-logs", Access: httpapi.AccessTenantAdmin, Tags: []string{"audit"}}, s.login),
		httpapi.Handle(r, httpapi.Operation{ID: "auditOperations", Method: "GET", Path: "/api/v1/audit/operation-logs", Access: httpapi.AccessTenantAdmin, Tags: []string{"audit"}}, s.operations),
		httpapi.Handle(r, httpapi.Operation{ID: "auditPlatform", Method: "GET", Path: "/api/v1/platform/audit-logs", Access: httpapi.AccessPlatformAdmin, Tags: []string{"audit"}}, s.platform),
	)
}

// BaseLog 保存请求来源和时间。
type BaseLog struct {
	ID        uint64    `json:"id,string"`
	RequestID string    `json:"requestId"`
	ClientIP  string    `json:"clientIp"`
	CreatedAt time.Time `json:"createdAt"`
}

// TenantLog 保存租户内操作人。
type TenantLog struct {
	BaseLog  `gorm:"embedded"`
	UserID   *uint64 `json:"userId,string"`
	Username string  `json:"username"`
}

type loginLog struct {
	TenantLog `gorm:"embedded"`
	Status    int    `json:"status"`
	Message   string `json:"message"`
	UserAgent string `json:"userAgent"`
}

type operationLog struct {
	TenantLog            `gorm:"embedded"`
	Method               string         `json:"method"`
	Path                 string         `json:"path"`
	RoutePattern         string         `json:"routePattern"`
	StatusCode           int            `json:"statusCode"`
	DurationMS           int64          `json:"durationMs" gorm:"column:duration_ms"`
	ActorPlatformAdminID *uint64        `json:"actorPlatformAdminId,string"`
	Detail               map[string]any `json:"detail" gorm:"serializer:json"`
}

type platformLog struct {
	BaseLog        `gorm:"embedded"`
	ActorID        uint64         `json:"actorId,string"`
	Action         string         `json:"action"`
	TargetTenantID *uint64        `json:"targetTenantId,string"`
	SubjectUserID  *uint64        `json:"subjectUserId,string"`
	Reason         string         `json:"reason"`
	Detail         map[string]any `json:"detail" gorm:"serializer:json"`
}

type loginFilter struct {
	system.Pagination
	Username  string `query:"username"`
	Status    *int   `query:"status"`
	StartTime string `query:"startTime"`
	EndTime   string `query:"endTime"`
}

type operationFilter struct {
	system.Pagination
	Username   string `query:"username"`
	Method     string `query:"method"`
	StatusCode *int   `query:"statusCode"`
	RequestID  string `query:"requestId"`
}

type platformFilter struct {
	system.Pagination
	Action         string  `query:"action"`
	TargetTenantID *uint64 `query:"targetTenantId" json:"targetTenantId,string"`
}

const recent = "created_at DESC,id DESC"

// 每次回退都在选中的连接上重建只读事务并设置租户，防止连接池复用泄露数据。
func (s service) read(ctx context.Context, table string, fn func(*gorm.DB) error) error {
	tid, ok := db.TenantFromContext(ctx)
	platform := table == "sys_platform_audit_logs"
	if !platform && !ok {
		return apperr.Unauthorized("")
	}
	ctx = db.WithSystemBypass(ctx, "")
	if platform {
		ctx = db.WithSystemBypass(ctx, "platform_audit")
	}
	return s.DB.ReadWithFallback(ctx, func(root *gorm.DB) error {
		return root.Clauses(dbresolver.Read).Transaction(func(tx *gorm.DB) error {
			if platform {
				return fn(tx.Table(table))
			}
			if err := db.SetTxTenantRLS(ctx, tx, tid); err != nil {
				return err
			}
			return fn(system.Table(tx, table))
		}, &sql.TxOptions{ReadOnly: true})
	})
}

func (s service) login(ctx context.Context, in loginFilter) (out system.Page[loginLog], err error) {
	err = s.read(ctx, "sys_login_logs", func(q *gorm.DB) error {
		if in.Username != "" {
			q = q.Where("username=?", in.Username)
		}
		if in.Status != nil {
			q = q.Where("status=?", *in.Status)
		}
		for op, raw := range map[string]string{"created_at >= ?": in.StartTime, "created_at <= ?": in.EndTime} {
			if raw != "" {
				v, err := time.Parse(time.RFC3339, raw)
				if err != nil {
					return system.Invalid("时间格式应为 RFC3339")
				}
				q = q.Where(op, v)
			}
		}
		return system.List(q, in.Pagination, recent, &out)
	})
	return
}

func (s service) operations(ctx context.Context, in operationFilter) (out system.Page[operationLog], err error) {
	err = s.read(ctx, "sys_operation_logs", func(q *gorm.DB) error {
		if in.Username != "" {
			q = q.Where("username=?", in.Username)
		}
		if in.Method != "" {
			q = q.Where("method=?", strings.ToUpper(in.Method))
		}
		if in.StatusCode != nil {
			q = q.Where("status_code=?", *in.StatusCode)
		}
		if in.RequestID != "" {
			q = q.Where("request_id=?", in.RequestID)
		}
		return system.List(q, in.Pagination, recent, &out)
	})
	return
}

func (s service) platform(ctx context.Context, in platformFilter) (out system.Page[platformLog], err error) {
	err = s.read(ctx, "sys_platform_audit_logs", func(q *gorm.DB) error {
		if in.Action != "" {
			q = q.Where("action=?", in.Action)
		}
		if in.TargetTenantID != nil {
			q = q.Where("target_tenant_id=?", *in.TargetTenantID)
		}
		return system.List(q, in.Pagination, recent, &out)
	})
	return
}
