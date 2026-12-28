package middleware

import (
	"context"
	"net/http"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/metrics"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/wire"
)

type AuditRecord struct {
	RequestID, Engine, Method, Route, ClientIP string
	Status                                     int
	Bytes                                      int64
	Duration                                   time.Duration
}

func Chain(h http.Handler, c config.HTTP, l *zap.Logger, m *metrics.Registry, audit chan<- AuditRecord) (http.Handler, error) {
	ip, err := RealIP(c.TrustedProxies)
	if err != nil {
		return nil, err
	}
	stack := []httpapi.Middleware{
		RequestID,
		AccessLogAndMetrics(c.Engine, l, m, audit),
		Recover(l),
		Timeout(c.RequestTimeout),
		BodyLimit(c.MaxBodyBytes),
		ip,
		CORS(c.CORSOrigins),
	}
	for i := len(stack) - 1; i >= 0; i-- {
		h = stack[i](h)
	}
	return h, nil
}

var validID = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func metricMethod(method string) string {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions:
		return method
	default:
		return "OTHER"
	}
}

func RequestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := r.Header.Get("X-Request-ID")
		if !validID.MatchString(id) || len(r.Header.Values("X-Request-ID")) != 1 {
			id = uuid.NewString()
		}
		w.Header().Set("X-Request-ID", id)
		next.ServeHTTP(w, r.WithContext(logger.WithRequestID(r.Context(), id)))
	})
}

func AccessLogAndMetrics(engine string, l *zap.Logger, m *metrics.Registry, audit chan<- AuditRecord) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			rw := httpapi.NewResponseWriter(w)
			next.ServeHTTP(rw, r)
			route := r.Pattern
			if route == "" {
				route = "unmatched"
			}
			duration := time.Since(start)
			log := logger.FromContext(r.Context(), l)
			log.Info("http request", zap.String("engine", engine), zap.String("method", r.Method), zap.String("route", route), zap.Int("status", rw.Status()), zap.Int64("bytes", rw.BytesWritten()), zap.Duration("duration", duration))
			if m != nil {
				method := metricMethod(r.Method)
				m.HTTPRequestsTotal.WithLabelValues(engine, method, route, strconv.Itoa(rw.Status())).Inc()
				m.HTTPRequestDuration.WithLabelValues(engine, method, route).Observe(duration.Seconds())
			}
			if audit != nil {
				record := AuditRecord{logger.RequestIDFromContext(r.Context()), engine, r.Method, route, ClientIPFromContext(r.Context()), rw.Status(), rw.BytesWritten(), duration}
				select {
				case audit <- record:
				default:
					log.Warn("audit queue full")
				}
			}
		})
	}
}

func Recover(log *zap.Logger) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rw, ok := w.(httpapi.ResponseWriter)
			if !ok {
				rw = httpapi.NewResponseWriter(w)
			}
			defer func() {
				if p := recover(); p != nil {
					logger.FromContext(r.Context(), log).Error("request panic", zap.Any("panic", p), zap.ByteString("stack", debug.Stack()))
					if !rw.Committed() {
						wire.Error(rw, r, apperr.Internal(nil))
					}
				}
			}()
			next.ServeHTTP(rw, r)
		})
	}
}

func Timeout(d time.Duration) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// 事件流由连接和服务生命周期控制，普通请求仍受超时保护。
			if r.Method == http.MethodGet && (r.URL.Path == "/api/v1/notifications/stream" || strings.Contains(r.Header.Get("Accept"), "text/event-stream")) {
				next.ServeHTTP(w, r)
				return
			}
			ctx, cancel := context.WithTimeout(r.Context(), d)
			defer cancel()
			// 仅修改请求副本，便于访问日志读取路由。
			*r = *r.WithContext(ctx)
			next.ServeHTTP(w, r)
		})
	}
}

func BodyLimit(n int64) httpapi.Middleware {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Body != nil {
				r.Body = http.MaxBytesReader(w, r.Body, n)
			}
			next.ServeHTTP(w, r)
		})
	}
}
