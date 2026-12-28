package lock

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

func testLocker(t *testing.T) *Locker {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("未配置测试 Redis")
	}
	client := redis.NewClient(&redis.Options{Addr: addr})
	t.Cleanup(func() { client.Close() })
	return New(client, rand.Text()+":")
}

func TestLease(t *testing.T) {
	lo := testLocker(t)
	ctx := t.Context()
	l, err := lo.TryLock(ctx, "test", time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = lo.TryLock(ctx, "test", time.Second); !errors.Is(err, ErrNotAcquired) {
		t.Fatal(err)
	}
	wait, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	if _, err = lo.Acquire(wait, "test", time.Second, time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	if err = l.Extend(ctx, 5*time.Second); err != nil || lo.client.PTTL(ctx, l.key).Val() < 3*time.Second {
		t.Fatal(err)
	}
	if err = lo.client.Set(ctx, l.key, "other", time.Second).Err(); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(l.Unlock(ctx), ErrLockLost) || !errors.Is(l.Extend(ctx, time.Second), ErrLockLost) || lo.client.Get(ctx, l.key).Val() != "other" {
		t.Fatal("错误持有者修改了锁")
	}
	l, err = lo.Acquire(ctx, "second", time.Second, time.Millisecond)
	if err != nil || l.Unlock(ctx) != nil || l.Unlock(ctx) != nil || l.Extend(ctx, time.Second) != ErrLockLost {
		t.Fatal(err)
	}
}

func TestWatchdog(t *testing.T) {
	lo := testLocker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	err := lo.WithLock(ctx, "job", 300*time.Millisecond, func(run context.Context) error {
		time.Sleep(700 * time.Millisecond)
		if _, err := lo.TryLock(ctx, "job", time.Second); !errors.Is(err, ErrNotAcquired) {
			t.Fatalf("续期失败 %v", err)
		}
		if err := lo.client.Set(ctx, lo.prefix+"job", "next", time.Second).Err(); err != nil {
			t.Fatal(err)
		}
		<-run.Done()
		if !errors.Is(context.Cause(run), ErrLockLost) {
			t.Fatal(context.Cause(run))
		}
		return run.Err()
	})
	if !errors.Is(err, ErrLockLost) || lo.client.Get(ctx, lo.prefix+"job").Val() != "next" {
		t.Fatal(err)
	}
}

func TestDetachedRelease(t *testing.T) {
	lo := testLocker(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	err := lo.WithLock(ctx, "job", time.Second, func(run context.Context) error { cancel(); return run.Err() })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if n, err := lo.client.Exists(t.Context(), lo.prefix+"job").Result(); err != nil || n != 0 {
		t.Fatal(n, err)
	}
}
