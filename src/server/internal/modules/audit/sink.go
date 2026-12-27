package audit

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

// Record 由认证后的中间件补充身份和实际路径，不从请求头推断租户。
type Record struct {
	middleware.AuditRecord
	TenantID             uint64 `json:"tenantId,string"`
	UserID               uint64 `json:"userId,string"`
	ActorPlatformAdminID uint64 `json:"actorPlatformAdminId,string"`
	Username             string
	Path                 string
	CreatedAt            time.Time
}

// OperationLogSink 通过有界队列异步保存操作日志。
type OperationLogSink struct {
	store   system.Store
	records chan Record
	mu      sync.RWMutex
	closed  bool
	done    chan struct{}
	err     error
}

// NewOperationLogSink 启动单个后台写入协程。
func NewOperationLogSink(d *db.DB, ids *idgen.Generator, capacity int) *OperationLogSink {
	s := &OperationLogSink{store: system.Store{DB: d, IDs: ids}, records: make(chan Record, max(1, capacity)), done: make(chan struct{})}
	go s.run()
	return s
}

// TryWrite 不阻塞请求，队列满、已关闭或缺少租户时返回失败。
func (s *OperationLogSink) TryWrite(r Record) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.closed || r.TenantID == 0 {
		return false
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = time.Now()
	}
	select {
	case s.records <- r:
		return true
	default:
		return false
	}
}

// Close 阻止新记录入队，等待已接收的记录全部处理并返回首个写入错误。
func (s *OperationLogSink) Close() error {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		close(s.records)
	}
	s.mu.Unlock()
	<-s.done
	return s.err
}

func (s *OperationLogSink) run() {
	defer close(s.done)
	for r := range s.records {
		if err := s.persist(r); err != nil {
			if s.err == nil {
				s.err = err
			}
			slog.Error("操作日志写入失败", "requestId", r.RequestID, "error", err)
		}
	}
}

func (s *OperationLogSink) persist(r Record) error {
	// 独立于请求生命周期，每条记录单独绑定租户和超时。
	ctx, cancel := context.WithTimeout(db.WithTenant(context.Background(), r.TenantID), 5*time.Second)
	defer cancel()
	if r.Path == "" {
		r.Path = r.Route
	}
	id, err := s.store.IDs.NextID()
	if err != nil {
		return err
	}
	return s.store.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		values := map[string]any{
			"id": id, "tenant_id": tid, "username": r.Username, "method": r.Method,
			"path": r.Path, "route_pattern": r.Route, "status_code": r.Status, "duration_ms": r.Duration.Milliseconds(),
			"request_id": r.RequestID, "client_ip": r.ClientIP, "created_at": r.CreatedAt,
			"detail": gorm.Expr("jsonb_build_object('engine',?::text,'bytes',?::bigint)", r.Engine, r.Bytes),
		}
		if r.UserID != 0 {
			values["user_id"] = r.UserID
		}
		if r.ActorPlatformAdminID != 0 {
			values["actor_platform_admin_id"] = r.ActorPlatformAdminID
		}
		return system.Table(tx, "sys_operation_logs").Create(values).Error
	})
}
