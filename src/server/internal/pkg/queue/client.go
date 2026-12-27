// Package queue 提供任务投递、事务发件箱与消费端去重。
package queue

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
)

// Client 共享连接和流管理接口。
type Client struct {
	nc     *nats.Conn
	js     jetstream.JetStream
	cfg    config.NATS
	log    *zap.Logger
	closed chan struct{}
}

// Connect 建立连接，断线后持续重连，未确认的消息由发件箱重试。
func Connect(ctx context.Context, cfg config.NATS, log *zap.Logger) (*Client, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if log == nil {
		log = zap.NewNop()
	}
	c := &Client{cfg: cfg, log: log, closed: make(chan struct{})}
	opts := []nats.Option{nats.MaxReconnects(-1), nats.ReconnectBufSize(-1),
		nats.DisconnectErrHandler(func(_ *nats.Conn, e error) { log.Warn("消息连接断开", zap.Error(e)) }),
		nats.ReconnectHandler(func(_ *nats.Conn) { log.Info("消息连接已恢复") }),
		nats.ClosedHandler(func(_ *nats.Conn) { close(c.closed) })}
	if deadline, ok := ctx.Deadline(); ok {
		opts = append(opts, nats.Timeout(min(2*time.Second, time.Until(deadline))))
	}
	if cfg.Token != "" {
		opts = append(opts, nats.Token(cfg.Token))
	} else if cfg.User != "" {
		opts = append(opts, nats.UserInfo(cfg.User, cfg.Password))
	}
	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, err
	}
	c.nc = nc
	c.js, err = jetstream.New(nc)
	if err == nil {
		err = ctx.Err()
	}
	if err != nil {
		nc.Close()
		return nil, err
	}
	return c, nil
}

// EnsureTopology 任务按工作队列独占消费，事件与死信按时间保留供重复读取。
func (c *Client) EnsureTopology(ctx context.Context) error {
	for _, s := range []jetstream.StreamConfig{
		{Name: "JOBS", Subjects: []string{"jobs.>"}, Retention: jetstream.WorkQueuePolicy, Discard: jetstream.DiscardNew, MaxAge: c.cfg.StreamMaxAge, AllowMsgSchedules: true, AllowMsgTTL: true},
		{Name: "ADVISORIES", Subjects: []string{advisorySubject}, Retention: jetstream.LimitsPolicy, MaxAge: max(7*24*time.Hour, c.cfg.StreamMaxAge)},
		{Name: "EVENTS", Subjects: []string{"events.>"}, Retention: jetstream.LimitsPolicy, MaxAge: c.cfg.StreamMaxAge},
		{Name: "DLQ", Subjects: []string{"dlq.>"}, Retention: jetstream.LimitsPolicy, MaxAge: max(30*24*time.Hour, c.cfg.StreamMaxAge)},
	} {
		s.Storage = jetstream.FileStorage
		s.Replicas = c.cfg.StreamReplicas
		_, err := c.js.CreateOrUpdateStream(ctx, s)
		// 2.14 拒绝调度与丢弃新消息并用，仅对此冲突回退，其他配置错误直接上报。
		var api *jetstream.APIError
		if s.Name == "JOBS" && errors.As(err, &api) && api.Description == "message scheduling cannot use discard new" {
			c.log.Warn("服务端不支持调度与丢弃新消息并用，任务流改为丢弃旧消息", zap.Error(err))
			s.Discard = jetstream.DiscardOld
			_, err = c.js.CreateOrUpdateStream(ctx, s)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Conn 返回底层 NATS 连接，供实例级事件订阅（如权限热重载）复用。
func (c *Client) Conn() *nats.Conn { return c.nc }

// Ping 同时检查底层连接和流服务。
func (c *Client) Ping(ctx context.Context) error {
	if !c.nc.IsConnected() {
		return nats.ErrDisconnected
	}
	_, err := c.js.AccountInfo(ctx)
	return err
}

// Drain 等待异步排空结束，确保最后的确认已发送。
func (c *Client) Drain() error {
	if err := c.nc.Drain(); err != nil {
		c.nc.Close()
		return err
	}
	<-c.closed
	return nil
}
