package auth

import (
	"context"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

// SetLockoutPolicy 在启动阶段设置失败阈值和计数、锁定时长。
func (s *Service) SetLockoutPolicy(maxFailures int, window time.Duration) {
	if maxFailures > 0 && window >= time.Millisecond {
		s.maxFailures, s.window = maxFailures, window
	}
}

func failureKey(tid uint64, name string) string {
	if tid == 0 {
		return "auth:loginfail:platform:" + normalize(name)
	}
	return "auth:loginfail:t:" + decimal(tid) + ":" + normalize(name)
}

// 计数达到阈值时重新开始完整锁定期。并发验证结束后复查锁，锁定期间不续期。
var loginAttempt = redis.NewScript(`
local count = tonumber(redis.call('GET',KEYS[1]) or '0')
local limit = tonumber(ARGV[1])
if count >= limit then return 1 end
if ARGV[3]=='failure' then
 count = redis.call('INCR',KEYS[1])
 if count==1 or count==limit then redis.call('PEXPIRE',KEYS[1],ARGV[2]) end
elseif ARGV[3]=='success' then
 redis.call('DEL',KEYS[1])
end
return 0`)

func (s *Service) locked(ctx context.Context, key, action string) (bool, error) {
	n, err := loginAttempt.Run(ctx, s.rdb, []string{key}, s.maxFailures, s.window.Milliseconds(), action).Int()
	if err != nil {
		return false, apperr.ServiceUnavailable("", err)
	}
	return n == 1, nil
}

// UnlockAccount 清除指定身份域的失败计数和锁定，零租户表示平台。
func (s *Service) UnlockAccount(ctx context.Context, tenantID uint64, username string) error {
	return s.rdb.Del(ctx, failureKey(tenantID, username)).Err()
}
