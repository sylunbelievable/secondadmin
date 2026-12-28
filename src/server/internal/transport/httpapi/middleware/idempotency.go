package middleware

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/wire"
)

// IdempotencyConfig 定义响应缓存和处理中凭证的有效期。
type IdempotencyConfig struct {
	Client redis.UniversalClient
	Prefix string
	TTL    time.Duration
	// LockTTL 应覆盖业务最长执行时间，过期后允许新请求接管。
	LockTTL       time.Duration
	MaxCacheBytes int
	RequireKey    bool
	// ScopeFunc 必须使用可信身份隔离租户和用户，匿名请求默认按地址隔离。
	ScopeFunc func(*http.Request) string
	Logger    *zap.Logger
}

func defaultScope(r *http.Request) string {
	tenant, _ := logger.TenantIDFromContext(r.Context())
	if user, ok := logger.UserIDFromContext(r.Context()); ok {
		return fmt.Sprintf("tenant:%d:user:%d", tenant, user)
	}
	return fmt.Sprintf("tenant:%d:ip:%s", tenant, KeyByIP(r))
}

type cachedResponse struct {
	Fingerprint string `json:"fingerprint"`
	Status      int    `json:"status"`
	ContentType string `json:"contentType"`
	Body        []byte `json:"bodyBase64"`
}

var keyPattern = regexp.MustCompile("^[A-Za-z0-9._:-]{8,128}$")

// 读取已有记录和抢占空键不可分割，空串表示本次成功抢占。
var claimKey = redis.NewScript(`
local old = redis.call('GET', KEYS[1])
if old then return old end
redis.call('SET', KEYS[1], ARGV[1], 'PX', ARGV[2])
return ''
`)

// 随机凭证防止旧请求覆盖或删除过期后同一指纹的新请求。
var finishKey = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
if ARGV[2] == '' then return redis.call('DEL', KEYS[1]) end
redis.call('SET', KEYS[1], ARGV[2], 'PX', ARGV[3])
return 1
`)

// Idempotency 在鉴权和请求体大小限制之后执行，仅缓存非安全方法的有限响应。
func Idempotency(c IdempotencyConfig) httpapi.Middleware {
	if c.Prefix == "" {
		c.Prefix = "idem:"
	}
	if c.TTL <= 0 {
		c.TTL = 24 * time.Hour
	}
	if c.LockTTL <= 0 {
		c.LockTTL = 30 * time.Second
	}
	if c.MaxCacheBytes <= 0 {
		c.MaxCacheBytes = 1 << 20
	}
	if c.ScopeFunc == nil {
		c.ScopeFunc = defaultScope
	}
	if c.Logger == nil {
		c.Logger = zap.NewNop()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.Method {
			case "GET", "HEAD", "OPTIONS", "TRACE":
				next.ServeHTTP(w, r)
				return
			}
			values := r.Header.Values("Idempotency-Key")
			if len(values) == 0 && !c.RequireKey {
				next.ServeHTTP(w, r)
				return
			}
			key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
			if len(values) != 1 || !keyPattern.MatchString(key) {
				wire.Error(w, r, apperr.BadRequest("INVALID_IDEMPOTENCY_KEY", "幂等键缺失或格式不正确"))
				return
			}
			scope := c.ScopeFunc(r)
			if scope == "" || c.Client == nil {
				wire.Error(w, r, apperr.ServiceUnavailable("幂等服务配置无效", nil))
				return
			}
			h := sha256.New()
			fmt.Fprintf(h, "%s\n%s\n", r.Method, r.URL.Path)
			if r.Body != nil {
				body, err := io.ReadAll(r.Body)
				r.Body.Close()
				if err != nil {
					var tooLarge *http.MaxBytesError
					if errors.As(err, &tooLarge) {
						wire.Error(w, r, apperr.PayloadTooLarge("请求体过大"))
					} else {
						wire.Error(w, r, apperr.BadRequest("INVALID_BODY", "请求体读取失败"))
					}
					return
				}
				h.Write(body)
				r.Body = io.NopCloser(bytes.NewReader(body))
			}
			fp := fmt.Sprintf("%x", h.Sum(nil))
			redisKey := c.Prefix + fmt.Sprintf("%x", sha256.Sum256([]byte(scope+":"+r.Method+":"+r.URL.Path+":"+key)))
			claim := "pending:" + fp + ":" + rand.Text()
			keys := []string{redisKey}
			old, err := claimKey.Run(r.Context(), c.Client, keys, claim, max(1, c.LockTTL.Milliseconds())).Text()
			if err != nil {
				c.Logger.Error("幂等键获取失败", zap.Error(err))
				wire.Error(w, r, apperr.ServiceUnavailable("幂等服务不可用", err))
				return
			}
			if old != "" {
				replay(w, r, old, fp)
				return
			}
			rec := &captureWriter{ResponseWriter: w, limit: c.MaxCacheBytes}
			// 缓存处理完成后再发送小响应，避免客户端立即重试时读到处理中状态。
			completed := false
			defer func() {
				if completed && !rec.overflow {
					rec.flush()
				}
			}()
			var payload []byte
			// 异常退出、服务端错误或超限时用空载荷释放凭证，不拦截异常。
			defer func() {
				ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 2*time.Second)
				defer cancel()
				n, err := finishKey.Run(ctx, c.Client, keys, claim, payload, max(1, c.TTL.Milliseconds())).Int()
				if err != nil || n == 0 {
					c.Logger.Warn("幂等记录写入失败或凭证已过期", zap.Error(err))
				}
			}()
			next.ServeHTTP(rec, r)
			completed = true
			if rec.status == 0 {
				rec.WriteHeader(http.StatusOK)
			}
			if rec.status < 500 && !rec.overflow {
				payload, err = json.Marshal(cachedResponse{fp, rec.status, rec.contentType, rec.body.Bytes()})
				if err != nil {
					c.Logger.Error("幂等响应编码失败", zap.Error(err))
				}
			}
		})
	}
}

func replay(w http.ResponseWriter, r *http.Request, old, fp string) {
	if strings.HasPrefix(old, "pending:") {
		wire.Error(w, r, apperr.Conflict("IDEMPOTENCY_IN_PROGRESS", "相同请求正在处理中，请稍后重试"))
		return
	}
	var record cachedResponse
	if err := json.Unmarshal([]byte(old), &record); err != nil || record.Status < 200 || record.Status >= 500 {
		wire.Error(w, r, apperr.ServiceUnavailable("幂等记录无效", err))
		return
	}
	if record.Fingerprint != fp {
		wire.Error(w, r, apperr.Conflict("IDEMPOTENCY_KEY_REUSED", "幂等键已被不同参数的请求使用"))
		return
	}
	w.Header().Set("X-Idempotency-Replayed", "true")
	if record.ContentType != "" {
		w.Header().Set("Content-Type", record.ContentType)
	}
	w.WriteHeader(record.Status)
	if len(record.Body) > 0 {
		_, _ = w.Write(record.Body)
	}
}

// 小响应在写入缓存后发送，超限后切换为直接转发。
type captureWriter struct {
	http.ResponseWriter
	status, limit int
	contentType   string
	body          bytes.Buffer
	overflow      bool
}

func (w *captureWriter) WriteHeader(status int) {
	if w.status != 0 {
		return
	}
	if status >= 200 {
		w.status = status
		w.contentType = w.Header().Get("Content-Type")
		return
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *captureWriter) flush() {
	w.ResponseWriter.WriteHeader(w.status)
	if w.body.Len() > 0 {
		_, _ = w.body.WriteTo(w.ResponseWriter)
	}
}

func (w *captureWriter) Write(p []byte) (int, error) {
	if w.status == 0 {
		if len(p) > 0 && w.Header().Get("Content-Type") == "" && w.Header().Get("Content-Encoding") == "" {
			w.Header().Set("Content-Type", http.DetectContentType(p))
		}
		w.WriteHeader(http.StatusOK)
	}
	if !w.overflow {
		if len(p) <= w.limit-w.body.Len() {
			return w.body.Write(p)
		}
		w.overflow = true
		w.flush()
	}
	return w.ResponseWriter.Write(p)
}
