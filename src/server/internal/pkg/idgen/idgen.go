// Package idgen 提供静态节点和 Redis 租约节点的雪花编号生成器。
package idgen

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/bwmarrin/snowflake"
	"github.com/redis/go-redis/v9"
	"go.uber.org/zap"
)

const maxWorkerID = 1023

// Generator 可供多个协程并发取号。
type Generator struct {
	node  *snowflake.Node
	lease *lease
}

type lease struct {
	client     redis.UniversalClient
	key, token string
	ttl        time.Duration
	cancel     context.CancelFunc
	done       chan struct{}

	// 锁保护本地有效期与取号边界，不跨 Redis 网络调用持有。
	mu     sync.Mutex
	until  time.Time
	closed bool
}

// NewStatic 创建静态节点，调用方负责保证节点编号独占。
func NewStatic(workerID int64) (*Generator, error) {
	if workerID < 0 || workerID > maxWorkerID {
		return nil, fmt.Errorf("节点编号 %d 超出范围 [0,1023]", workerID)
	}
	node, err := snowflake.NewNode(workerID)
	if err != nil {
		return nil, err
	}
	return &Generator{node: node}, nil
}

// 比较令牌与续租或删除在 Redis 内原子完成，防止误操作已转让的节点。
var renewScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('PEXPIRE', KEYS[1], ARGV[2])
end
return 0`)

var releaseScript = redis.NewScript(`
if redis.call('GET', KEYS[1]) == ARGV[1] then
    return redis.call('DEL', KEYS[1])
end
return 0`)

// NewWithRedisLease 依次抢占空闲节点，成功后持续续租直到调用 Close。
func NewWithRedisLease(ctx context.Context, rdb redis.UniversalClient, ttl time.Duration, log *zap.Logger) (*Generator, error) {
	if rdb == nil || ttl < time.Millisecond {
		return nil, errors.New("需要 Redis 客户端和至少一毫秒的租期")
	}
	if log == nil {
		log = zap.NewNop()
	}
	// 与 Redis 毫秒精度对齐，以请求发出时间保守计算本地有效期。
	ttl = ttl.Truncate(time.Millisecond)
	token := rand.Text()
	for id := int64(0); id <= maxWorkerID; id++ {
		key := fmt.Sprintf("secondadmin:idgen:worker:%d", id)
		until := time.Now().Add(ttl)
		ok, err := rdb.SetNX(ctx, key, token, ttl).Result()
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		g, err := NewStatic(id)
		if err != nil {
			return nil, err
		}
		if !time.Now().Before(until) {
			return nil, errors.New("获取节点时租约已过期")
		}
		bg, cancel := context.WithCancel(context.WithoutCancel(ctx))
		l := &lease{client: rdb, key: key, token: token, ttl: ttl, until: until, cancel: cancel, done: make(chan struct{})}
		g.lease = l
		go l.renew(bg, log.With(zap.Int64("worker_id", id)))
		return g, nil
	}
	return nil, errors.New("无可用雪花节点")
}

func (l *lease) renew(ctx context.Context, log *zap.Logger) {
	defer close(l.done)
	tick := time.NewTicker(l.ttl / 3)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			until := time.Now().Add(l.ttl)
			ok, err := renewScript.Run(ctx, l.client, []string{l.key}, l.token, l.ttl.Milliseconds()).Int()
			if ctx.Err() != nil {
				return
			}
			if err != nil {
				// 临时故障保留上次确认的截止时间，下一周期再试。
				log.Warn("节点续租失败", zap.Error(err))
				continue
			}
			l.mu.Lock()
			if ok == 0 {
				l.until = time.Time{}
			} else {
				l.until = until
			}
			l.mu.Unlock()
			if ok == 0 {
				log.Error("节点租约已失效")
				return
			}
		}
	}
}

// ErrLeaseLost 表示节点租约已过期、被接管或已释放。
var ErrLeaseLost = errors.New("雪花节点租约已失效")

// 调用方须持有租约锁。
func (l *lease) check() error {
	if l.closed || !time.Now().Before(l.until) {
		return ErrLeaseLost
	}
	return nil
}

// Healthy 检查本地租约有效期，静态节点始终可用。
func (g *Generator) Healthy() error {
	if l := g.lease; l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		return l.check()
	}
	return nil
}

// NextID 在取号后再次检查有效期，避免等待序列期间租约过期。
func (g *Generator) NextID() (uint64, error) {
	if l := g.lease; l != nil {
		l.mu.Lock()
		defer l.mu.Unlock()
		if err := l.check(); err != nil {
			return 0, err
		}
		id := g.node.Generate()
		if err := l.check(); err != nil {
			return 0, err
		}
		return uint64(id), nil
	}
	return uint64(g.node.Generate()), nil
}

// Next 兼容旧调用，租约失效时返回零。租约节点应使用 NextID。
func (g *Generator) Next() uint64 {
	id, _ := g.NextID()
	return id
}

// Close 等待续租协程退出后释放当前令牌持有的节点，静态节点无需释放。
func (g *Generator) Close(ctx context.Context) error {
	l := g.lease
	if l == nil {
		return nil
	}
	// 即使调用方提前取消等待，也要立即禁止新取号。
	l.mu.Lock()
	l.closed = true
	l.mu.Unlock()
	l.cancel()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-l.done:
	}
	// 跨过最后取号的毫秒，避免节点立即复用时序列从零重新开始。
	time.Sleep(time.Millisecond)
	return releaseScript.Run(ctx, l.client, []string{l.key}, l.token).Err()
}
