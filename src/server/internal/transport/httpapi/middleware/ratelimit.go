package middleware

import (
	"crypto/rand"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/internal/wire"
)

// RateLimitConfig 定义滑动窗口，默认按客户端地址限流。
type RateLimitConfig struct {
	Client  redis.UniversalClient
	Prefix  string
	Limit   int
	Window  time.Duration
	KeyFunc func(*http.Request) string
	// FailOpen 仅在 Redis 故障时放行，默认拒绝请求并返回 503。
	FailOpen bool
	Logger   *zap.Logger
}

// KeyByIP 优先使用可信代理解析结果，回退时去掉客户端端口。
func KeyByIP(r *http.Request) string {
	if ip := ClientIPFromContext(r.Context()); ip != "" {
		return ip
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// KeyByHeaderOrIP 使用可信来源的请求头，缺失时回退到客户端地址。
func KeyByHeaderOrIP(header string) func(*http.Request) string {
	return func(r *http.Request) string {
		if v := strings.TrimSpace(r.Header.Get(header)); v != "" {
			return v
		}
		return KeyByIP(r)
	}
}

// KeyByScope 为不同业务操作划分独立窗口。
func KeyByScope(scope string, keyFn func(*http.Request) string) func(*http.Request) string {
	if keyFn == nil {
		keyFn = KeyByIP
	}
	return func(r *http.Request) string { return scope + ":" + keyFn(r) }
}

// 使用 Redis 时钟避免实例间时差，随机成员使同一毫秒的请求独立计数。
var slidingWindow = redis.NewScript(`
local tm = redis.call('TIME')
local now = tm[1]*1000 + math.floor(tm[2]/1000)
local window, limit = tonumber(ARGV[1]), tonumber(ARGV[2])
redis.call('ZREMRANGEBYSCORE', KEYS[1], '-inf', now-window)
local count = redis.call('ZCARD', KEYS[1])
local allowed = 0
if count < limit then
  redis.call('ZADD', KEYS[1], now, ARGV[3])
  redis.call('PEXPIRE', KEYS[1], window)
  count = count+1
  allowed = 1
end
local first = redis.call('ZRANGE', KEYS[1], 0, 0, 'WITHSCORES')
return {allowed, math.max(0,limit-count), first[2]+window-now}
`)

// RateLimit 原子检查窗口额度，拒绝时提示最早重试时间。
func RateLimit(c RateLimitConfig) httpapi.Middleware {
	if c.Limit <= 0 || c.Window <= 0 || c.Client == nil {
		panic("限流配置无效")
	}
	if c.Prefix == "" {
		c.Prefix = "rl:"
	}
	if c.KeyFunc == nil {
		c.KeyFunc = KeyByIP
	}
	if c.Logger == nil {
		c.Logger = zap.NewNop()
	}
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-RateLimit-Limit", strconv.Itoa(c.Limit))
			w.Header().Set("X-RateLimit-Remaining", "0")
			key := c.Prefix + c.KeyFunc(r)
			result, err := slidingWindow.Run(r.Context(), c.Client, []string{key}, max(1, c.Window.Milliseconds()), c.Limit, rand.Text()).Int64Slice()
			if err != nil {
				c.Logger.Error("读取限流窗口失败", zap.Error(err))
				if c.FailOpen {
					next.ServeHTTP(w, r)
				} else {
					wire.Error(w, r, apperr.ServiceUnavailable("限流服务不可用", err))
				}
				return
			}
			w.Header().Set("X-RateLimit-Remaining", strconv.FormatInt(result[1], 10))
			if result[0] == 0 {
				w.Header().Set("Retry-After", strconv.FormatInt(max(1, (result[2]+999)/1000), 10))
				wire.Error(w, r, apperr.TooManyRequests("请求过于频繁，请稍后重试"))
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}
