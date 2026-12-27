package queue

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
)

// 消息头统一使用协议规定的大小写。
const (
	HeaderTenantID       = "X-Tenant-ID"
	HeaderRequestID      = "X-Request-ID"
	HeaderTraceID        = "X-Trace-ID"
	HeaderJobID          = "X-Job-ID"
	HeaderIdemKey        = "X-Idem-Key"
	HeaderMsgID          = "Nats-Msg-Id"
	HeaderSchedule       = "Nats-Schedule"
	HeaderScheduleTarget = "Nats-Schedule-Target"
	HeaderScheduleTTL    = "Nats-Schedule-TTL"
)

// Envelope 保存可跨事务重试的消息及其上下文。
type Envelope struct {
	ID       uuid.UUID
	TenantID *uint64
	Subject  string
	Payload  json.RawMessage
	Headers  map[string]string
}

// Publisher 仅在收到流的持久化确认后返回成功。
type Publisher interface {
	Publish(context.Context, Envelope) error
}

type traceKey struct{}

// WithTraceID 将链路标识传给下游消息。
func WithTraceID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, traceKey{}, id)
}

func prepare(ctx context.Context, e Envelope) (Envelope, error) {
	if e.ID == uuid.Nil {
		e.ID = uuid.New()
	}
	h := map[string]string{}
	maps.Copy(h, e.Headers)
	e.Headers = h
	if e.TenantID == nil {
		id, ok := db.TenantFromContext(ctx)
		if !ok {
			id, ok = logger.TenantIDFromContext(ctx)
		}
		if ok {
			e.TenantID = &id
		}
	}
	if e.TenantID != nil {
		h[HeaderTenantID] = strconv.FormatUint(*e.TenantID, 10)
	}
	if id := logger.RequestIDFromContext(ctx); id != "" && h[HeaderRequestID] == "" {
		h[HeaderRequestID] = id
	}
	if id, _ := ctx.Value(traceKey{}).(string); id != "" && h[HeaderTraceID] == "" {
		h[HeaderTraceID] = id
	}
	h[HeaderMsgID] = e.ID.String()
	// 调度生成的任务默认仅保留五分钟，必须显式关闭该过期时间。
	if _, scheduled := h[HeaderSchedule]; scheduled || strings.HasPrefix(e.Subject, "jobs.schedule.") {
		target := h[HeaderScheduleTarget]
		if h[HeaderSchedule] == "" || !strings.HasPrefix(target, "jobs.ready.") || !validKind(strings.TrimPrefix(target, "jobs.ready.")) {
			return e, errors.New("invalid job schedule or target")
		}
		h[HeaderScheduleTTL] = "never"
	}
	for k, v := range h {
		if strings.ContainsAny(k, "\r\n:") || strings.ContainsAny(v, "\r\n") {
			return e, errors.New("invalid message header")
		}
	}
	return e, nil
}

func validKind(kind string) bool { return kind != "" && !strings.ContainsAny(kind, ".*>/\\ \t\r\n") }

// Publish 同步投递，重试时使用同一消息编号去重。
func (c *Client) Publish(ctx context.Context, env Envelope) error {
	e, err := prepare(ctx, env)
	if err != nil {
		return err
	}
	m := nats.NewMsg(e.Subject)
	m.Data = e.Payload
	for k, v := range e.Headers {
		m.Header.Set(k, v)
	}
	_, err = c.js.PublishMsg(ctx, m)
	return err
}

// PublishScheduledJob 以独立调度主题触发指定任务。
func (c *Client) PublishScheduledJob(ctx context.Context, uniqueScheduleID, scheduleExpr, targetKind string, payload any, tenantID *uint64) error {
	if !validKind(uniqueScheduleID) {
		return errors.New("invalid schedule id")
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	return c.Publish(ctx, Envelope{Subject: "jobs.schedule." + uniqueScheduleID, TenantID: tenantID, Payload: data, Headers: map[string]string{HeaderSchedule: scheduleExpr, HeaderScheduleTarget: "jobs.ready." + targetKind}})
}
