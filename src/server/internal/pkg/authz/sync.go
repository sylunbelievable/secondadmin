package authz

import (
	"context"
	"log/slog"
	"time"

	"github.com/nats-io/nats.go"
)

// EventAuthzChanged 是所有实例独立订阅的权限变更主题。
const EventAuthzChanged = "events.authz.changed"

// AuthzChangedEvent 通知租户权限变更，实际策略以主库为准。
type AuthzChangedEvent struct {
	TenantID      uint64 `json:"tenant_id"`
	PolicyVersion int64  `json:"policy_version"`
	Reason        string `json:"reason"`
}

// StartSync 启动实例级广播订阅和周期校准。传入空连接时仅校准，连接由调用方管理。
func (a *Authorizer) StartSync(ctx context.Context, nc *nats.Conn, reconcileInterval time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if reconcileInterval <= 0 {
		reconcileInterval = 30 * time.Second
	}
	// 加载期间只保留一次后续刷新信号，避免阻塞消息回调或遗漏加载中发生的变更。
	changed := make(chan struct{}, 1)
	var sub *nats.Subscription
	if nc != nil {
		var err error
		sub, err = nc.Subscribe(EventAuthzChanged, func(*nats.Msg) {
			select {
			case changed <- struct{}{}:
			default:
			}
		})
		if err != nil {
			return err
		}
	}
	a.workers.Go(func() {
		if sub != nil {
			defer sub.Unsubscribe()
		}
		ticker := time.NewTicker(reconcileInterval)
		defer ticker.Stop()
		for ctx.Err() == nil {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			case <-changed:
			}
			if err := a.Reload(ctx); err != nil && ctx.Err() == nil {
				slog.ErrorContext(ctx, "重载授权策略失败", "error", err)
			}
		}
	})
	return nil
}

// Wait 在取消同步上下文后等待所有同步任务退出并取消订阅。
func (a *Authorizer) Wait() { a.workers.Wait() }
