package notification

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
)

type subscriberKey struct{ tenantID, userID uint64 }
type client struct{ frames chan []byte }

// Hub 将租户事件分发给本实例的在线用户，连接由调用方持有。
type Hub struct {
	nc           *nats.Conn
	log          *zap.Logger
	mu           sync.RWMutex
	clients      map[subscriberKey]map[*client]struct{}
	sub          *nats.Subscription
	stop         func() bool
	closed       bool
	pingInterval time.Duration
}

// NewHub 创建独立的订阅表，空连接可用于本地测试。
func NewHub(nc *nats.Conn, log *zap.Logger) *Hub {
	if log == nil {
		log = zap.NewNop()
	}
	return &Hub{nc: nc, log: log, clients: make(map[subscriberKey]map[*client]struct{}), pingInterval: 25 * time.Second}
}

// Start 使用普通订阅接收 JetStream 发布时的实时副本，每个实例均能收到。
func (h *Hub) Start(ctx context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return errors.New("通知中心已关闭")
	}
	if h.stop != nil {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if h.nc != nil {
		sub, err := h.nc.Subscribe(EventSubjectPrefix+"*", h.receive)
		if err != nil {
			return err
		}
		if err = h.nc.FlushTimeout(5 * time.Second); err != nil {
			_ = sub.Unsubscribe()
			return err
		}
		h.sub = sub
	}
	h.stop = context.AfterFunc(ctx, h.Close)
	return nil
}

// Close 在写锁下关闭所有通道，避免与分发并发写入。
func (h *Hub) Close() {
	h.mu.Lock()
	if h.closed {
		h.mu.Unlock()
		return
	}
	h.closed = true
	for _, group := range h.clients {
		for c := range group {
			close(c.frames)
		}
	}
	h.clients = nil
	sub, stop := h.sub, h.stop
	h.mu.Unlock()
	if stop != nil {
		stop()
	}
	if sub != nil {
		if err := sub.Unsubscribe(); err != nil {
			h.log.Warn("取消通知订阅失败", zap.Error(err))
		}
	}
}

func (h *Hub) subscribe(k subscriberKey) (*client, func()) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed {
		return nil, nil
	}
	c := &client{frames: make(chan []byte, 32)}
	if h.clients[k] == nil {
		h.clients[k] = make(map[*client]struct{})
	}
	h.clients[k][c] = struct{}{}
	return c, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.clients[k], c)
		if len(h.clients[k]) == 0 {
			delete(h.clients, k)
		}
	}
}

func (h *Hub) receive(m *nats.Msg) {
	var ev event
	if json.Unmarshal(m.Data, &ev) != nil || ev.Type != "notification.created" || ev.TenantID == 0 || m.Subject != EventSubjectPrefix+strconv.FormatUint(ev.TenantID, 10) || len(ev.UserIDs) != len(ev.NotificationIDs) {
		h.log.Warn("忽略无效通知事件")
		return
	}
	for i, uid := range ev.UserIDs {
		key := subscriberKey{ev.TenantID, uid}
		h.mu.RLock()
		group := h.clients[key]
		if len(group) > 0 {
			// 不向浏览器暴露其他收件人及其通知编号。
			data, err := json.Marshal(struct {
				Type           string     `json:"type"`
				NotificationID uint64     `json:"notificationId,string"`
				Category       string     `json:"category"`
				Priority       string     `json:"priority"`
				Title          string     `json:"title"`
				DueAt          *time.Time `json:"dueAt"`
				RemindAt       *time.Time `json:"remindAt"`
			}{ev.Type, ev.NotificationIDs[i], ev.Category, ev.Priority, ev.Title, ev.DueAt, ev.RemindAt})
			if err == nil {
				for c := range group {
					c.offer(data)
				}
			}
		}
		h.mu.RUnlock()
	}
}

// 慢客户端只保留最新事件，任何时候都不阻塞订阅回调。
func (c *client) offer(data []byte) {
	select {
	case c.frames <- data:
		return
	default:
	}
	select {
	case <-c.frames:
	default:
	}
	select {
	case c.frames <- data:
	default:
	}
}
