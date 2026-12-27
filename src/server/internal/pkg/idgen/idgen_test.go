package idgen

import (
	"context"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
)

// TestStatic 验证边界编号和并发取号的唯一性及各协程内的单调性。
func TestStatic(t *testing.T) {
	for _, id := range []int64{-1, 1024} {
		if _, err := NewStatic(id); err == nil {
			t.Fatal(id)
		}
	}
	for _, id := range []int64{0, 1023} {
		g, err := NewStatic(id)
		if err != nil {
			t.Fatal(err)
		}
		const workers, count = 8, 4096
		ids := make(chan uint64, workers*count)
		var wg sync.WaitGroup
		for range workers {
			wg.Go(func() {
				var prev uint64
				for range count {
					next := g.Next()
					if next <= prev {
						t.Errorf("编号未递增 %d %d", prev, next)
						return
					}
					ids <- next
					prev = next
				}
			})
		}
		wg.Wait()
		close(ids)
		seen := make(map[uint64]bool, len(ids))
		for next := range ids {
			if seen[next] || (next>>12)&1023 != uint64(id) {
				t.Fatal(next)
			}
			seen[next] = true
		}
		if err := g.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
}

// TestRedisLease 仅使用专用测试实例，模拟租约被其他进程接管。
func TestRedisLease(t *testing.T) {
	addr := os.Getenv("TEST_REDIS_ADDR")
	if addr == "" {
		t.Skip("需要独立的 TEST_REDIS_ADDR")
	}
	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()
	ctx := t.Context()
	const ttl = time.Second
	acquire := func() *Generator {
		t.Helper()
		g, err := NewWithRedisLease(ctx, rdb, ttl, nil)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	first := acquire()
	defer first.Close(ctx)
	second := acquire()
	defer second.Close(ctx)
	if first.lease.key == second.lease.key || first.Next() == second.Next() {
		t.Fatal("节点冲突")
	}
	time.Sleep(ttl + ttl/2)
	if val, err := rdb.Get(ctx, first.lease.key).Result(); err != nil || val != first.lease.token || first.Next() == 0 {
		t.Fatal("续租失败", err)
	}
	if err := second.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n, err := rdb.Exists(ctx, second.lease.key).Result(); err != nil || n != 0 {
		t.Fatal("释放失败", err)
	}

	key := first.lease.key
	if err := rdb.Set(ctx, key, "successor", 10*ttl).Err(); err != nil {
		t.Fatal(err)
	}
	defer rdb.Del(ctx, key)
	select {
	case <-first.lease.done:
	case <-time.After(2 * ttl):
		t.Fatal("失去所有权后仍在续租")
	}
	assertLost(t, first)
	if left, err := rdb.PTTL(ctx, key).Result(); err != nil || left <= ttl {
		t.Fatal("错误修改其他节点租期", left, err)
	}
	if err := first.Close(context.Background()); err != nil {
		t.Fatal(err)
	}
	if val, err := rdb.Get(ctx, key).Result(); err != nil || val != "successor" {
		t.Fatal("错误删除其他节点租约", err)
	}
	assertLost(t, first)
}

func assertLost(t *testing.T, g *Generator) {
	t.Helper()
	if err := g.Healthy(); err != ErrLeaseLost {
		t.Fatal(err)
	}
	if id, err := g.NextID(); id != 0 || err != ErrLeaseLost {
		t.Fatal(id, err)
	}
	if g.Next() != 0 {
		t.Fatal("失效后仍可取号")
	}
}

func TestLeaseExpiry(t *testing.T) {
	g, err := NewStatic(1)
	if err != nil {
		t.Fatal(err)
	}
	if id, err := g.NextID(); id == 0 || err != nil || g.Healthy() != nil {
		t.Fatal(id, err)
	}
	g.lease = &lease{until: time.Now().Add(-time.Second)}
	assertLost(t, g)
}
