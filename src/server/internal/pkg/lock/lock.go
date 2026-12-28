package lock

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/redis/go-redis/v9"
)

var (
	// ErrNotAcquired 表示锁已被占用。
	ErrNotAcquired = errors.New("锁已被占用")
	// ErrLockLost 表示租约已过期或持有者已改变。
	ErrLockLost = errors.New("已失去锁的所有权")
)

// Locker 使用独立前缀隔离业务锁。
type Locker struct {
	client redis.UniversalClient
	prefix string
}

// New 创建锁管理器，默认使用 lock: 前缀。
func New(rdb redis.UniversalClient, prefix string) *Locker {
	if prefix == "" {
		prefix = "lock:"
	}
	return &Locker{rdb, prefix}
}

// Lease 保存单次获取的凭证，互斥保护续期和释放状态。
type Lease struct {
	client     redis.UniversalClient
	key, token string
	mu         sync.Mutex
	ttl        time.Duration
	released   bool
}

// TryLock 原子写入随机凭证和毫秒过期时间。
func (lo *Locker) TryLock(ctx context.Context, key string, ttl time.Duration) (*Lease, error) {
	if lo.client == nil || strings.TrimSpace(key) == "" || ttl < time.Millisecond {
		return nil, errors.New("锁配置无效或租期不足一毫秒")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var b [16]byte
	rand.Read(b[:])
	l := &Lease{client: lo.client, key: lo.prefix + key, token: hex.EncodeToString(b[:]), ttl: ttl}
	err := lo.client.Do(ctx, "SET", l.key, l.token, "NX", "PX", ttl.Milliseconds()).Err()
	if errors.Is(err, redis.Nil) {
		return nil, ErrNotAcquired
	}
	if err != nil {
		return nil, err
	}
	return l, nil
}

// Acquire 仅在锁被占用时轮询，取消上下文立即结束等待。
func (lo *Locker) Acquire(ctx context.Context, key string, ttl, retryInterval time.Duration) (*Lease, error) {
	if retryInterval <= 0 {
		retryInterval = 50 * time.Millisecond
	}
	for {
		l, err := lo.TryLock(ctx, key, ttl)
		if !errors.Is(err, ErrNotAcquired) {
			return l, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryInterval):
		}
	}
}

// 所有权比较和写操作必须在同一个脚本中完成，避免误改后继租约。
var extend = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
return redis.call('PEXPIRE', KEYS[1], ARGV[2])`)
var unlock = redis.NewScript(`
if redis.call('GET', KEYS[1]) ~= ARGV[1] then return 0 end
return redis.call('DEL', KEYS[1])`)

// Extend 仅为当前持有者延长租期。
func (l *Lease) Extend(ctx context.Context, ttl time.Duration) error {
	if ttl < time.Millisecond {
		return errors.New("租期不足一毫秒")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return ErrLockLost
	}
	n, err := extend.Run(ctx, l.client, []string{l.key}, l.token, ttl.Milliseconds()).Int()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLockLost
	}
	l.ttl = ttl
	return nil
}

// Unlock 重复释放成功的租约返回空，过期或易主则返回 ErrLockLost。
func (l *Lease) Unlock(ctx context.Context) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.released {
		return nil
	}
	n, err := unlock.Run(ctx, l.client, []string{l.key}, l.token).Int()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrLockLost
	}
	l.released = true
	return nil
}

// WithLock 自动续租，回调必须在上下文取消后停止受保护的工作。
func (lo *Locker) WithLock(ctx context.Context, key string, ttl time.Duration, fn func(context.Context) error) (err error) {
	l, err := lo.Acquire(ctx, key, ttl, 50*time.Millisecond)
	if err != nil {
		return err
	}
	run, cancel := context.WithCancelCause(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(ttl / 3)
		defer ticker.Stop()
		for {
			select {
			case <-run.Done():
				return
			case <-ticker.C:
				renew, stop := context.WithTimeout(run, ttl/3)
				e := l.Extend(renew, ttl)
				stop()
				if e != nil {
					cancel(errors.Join(ErrLockLost, e))
					return
				}
			}
		}
	}()
	// 即使回调发生恐慌，也要先结束续租，再独立限时释放。
	defer func() {
		cancel(nil)
		<-done
		if cause := context.Cause(run); errors.Is(cause, ErrLockLost) {
			err = errors.Join(err, cause)
		}
		cleanup, stop := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		defer stop()
		if e := l.Unlock(cleanup); e != nil {
			err = errors.Join(err, e)
		}
	}()
	return fn(run)
}
