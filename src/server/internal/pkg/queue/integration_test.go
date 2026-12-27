package queue

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, ok func() bool) {
	t.Helper()
	for until := time.Now().Add(12 * time.Second); time.Now().Before(until); time.Sleep(40 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timeout")
}

func container(t *testing.T, port string, args ...string) (string, string) {
	t.Helper()
	id, err := exec.Command("docker", append([]string{"run", "-d", "-p", "127.0.0.1::" + port}, args...)...).Output()
	must(t, err)
	name := strings.TrimSpace(string(id))
	t.Cleanup(func() {
		if err := exec.Command("docker", "rm", "-f", "-v", name).Run(); err != nil {
			t.Error(err)
		}
	})
	out, err := exec.Command("docker", "port", name, port).Output()
	must(t, err)
	return name, strings.TrimSpace(string(out))
}

const schema = `
CREATE TABLE sys_outbox_events(id UUID PRIMARY KEY, tenant_id BIGINT NULL, subject TEXT NOT NULL, payload JSONB NOT NULL, headers JSONB NOT NULL DEFAULT '{}'::jsonb, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), available_at TIMESTAMPTZ NOT NULL DEFAULT now(), attempts INT NOT NULL DEFAULT 0, lease_id UUID, lease_until TIMESTAMPTZ, published_at TIMESTAMPTZ, last_error TEXT NOT NULL DEFAULT '');
CREATE TABLE sys_async_jobs(id UUID PRIMARY KEY, tenant_id BIGINT NOT NULL, kind TEXT NOT NULL, idem_key TEXT NOT NULL, status TEXT NOT NULL, payload JSONB NOT NULL DEFAULT '{}'::jsonb, attempts INT NOT NULL DEFAULT 0, stream_seq BIGINT NOT NULL DEFAULT 0, last_error TEXT NOT NULL DEFAULT '', replay_of UUID NULL, created_at TIMESTAMPTZ NOT NULL DEFAULT now(), updated_at TIMESTAMPTZ NOT NULL DEFAULT now(), UNIQUE(tenant_id, kind, idem_key));
CREATE TABLE sys_inbox_events(consumer TEXT NOT NULL, event_id UUID NOT NULL, tenant_id BIGINT NULL, processed_at TIMESTAMPTZ NOT NULL DEFAULT now(), PRIMARY KEY(consumer, event_id));
ALTER TABLE sys_async_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_async_jobs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_async_jobs
 USING (tenant_id = NULLIF(current_setting('app.tenant_id',true),'')::bigint);
CREATE ROLE queue_worker LOGIN PASSWORD 'worker';
GRANT SELECT, UPDATE ON sys_async_jobs TO queue_worker;
GRANT INSERT ON sys_outbox_events TO queue_worker;`

func TestIntegration(t *testing.T) {
	if os.Getenv("QUEUE_DOCKER_TEST") != "1" {
		t.Skip("QUEUE_DOCKER_TEST=1")
	}
	ctx := t.Context()
	_, pg := container(t, "5432", "-e", "POSTGRES_PASSWORD=test", "pgvector/pgvector:pg17")
	server, addr := container(t, "4222", "nats:2.14-alpine", "-js")
	sql, err := gorm.Open(postgres.Open("postgres://postgres:test@"+pg+"/postgres?sslmode=disable"), &gorm.Config{DisableAutomaticPing: true})
	must(t, err)
	pool, err := sql.DB()
	must(t, err)
	defer pool.Close()
	eventually(t, func() bool { return pool.Ping() == nil })
	must(t, sql.Exec(schema).Error)
	workerDB, err := gorm.Open(postgres.Open("postgres://queue_worker:worker@"+pg+"/postgres?sslmode=disable"), &gorm.Config{})
	must(t, err)
	workerPool, err := workerDB.DB()
	must(t, err)
	defer workerPool.Close()
	cfg := config.NATS{URL: "nats://" + addr, StreamReplicas: 1, StreamMaxAge: time.Hour, AckWait: 450 * time.Millisecond, MaxDeliver: 2, OutboxBatchSize: 8, OutboxLeaseTTL: time.Second, OutboxPollInterval: 100 * time.Millisecond}
	c, err := Connect(ctx, cfg, zap.NewExample())
	must(t, err)
	defer func() { must(t, c.Drain()) }()
	must(t, c.EnsureTopology(ctx))
	must(t, c.EnsureTopology(ctx))
	must(t, c.Ping(ctx))
	jobs, err := c.js.Stream(ctx, "JOBS")
	must(t, err)
	dlq, err := c.js.Stream(ctx, "DLQ")
	must(t, err)
	events, err := c.js.Stream(ctx, "EVENTS")
	must(t, err)
	advisories, err := c.js.Stream(ctx, "ADVISORIES")
	must(t, err)
	tenant := uint64(12)
	t.Run("TopologyAndSchedule", func(t *testing.T) {
		for _, s := range []jetstream.Stream{jobs, dlq, events, advisories} {
			info, err := s.Info(ctx)
			must(t, err)
			conf := info.Config
			if conf.Storage != jetstream.FileStorage || conf.Replicas != 1 {
				t.Fatal(conf)
			}
			if conf.Name == "ADVISORIES" && conf.MaxAge != 7*24*time.Hour {
				t.Fatal(conf)
			}
			if conf.Name == "JOBS" {
				if conf.Retention != jetstream.WorkQueuePolicy || !conf.AllowMsgSchedules || !conf.AllowMsgTTL || conf.Discard != jetstream.DiscardOld {
					t.Fatal(conf)
				}
			} else if conf.Retention != jetstream.LimitsPolicy {
				t.Fatal(conf)
			}
		}
		must(t, c.PublishScheduledJob(ctx, "once", "@at "+time.Now().Add(10*time.Minute).UTC().Format(time.RFC3339), "slow", 1, &tenant))
		msg, err := jobs.GetLastMsgForSubject(ctx, "jobs.schedule.once")
		must(t, err)
		if msg.Header.Get(HeaderScheduleTTL) != "never" {
			t.Fatal(msg.Header)
		}
	})
	relay := NewOutboxRelay(sql, c, cfg, c.log)
	t.Run("SkipLockedOutageAndInbox", func(t *testing.T) {
		trace := WithTraceID(logger.WithRequestID(logger.WithTenantID(ctx, tenant), "req"), "trace")
		var id uuid.UUID
		must(t, sql.Transaction(func(tx *gorm.DB) error {
			var err error
			id, err = WriteOutbox(trace, tx, Envelope{Subject: "events.test", Payload: []byte("42")})
			return err
		}))
		lock := sql.Begin()
		defer lock.Rollback()
		must(t, lock.Exec("SELECT id FROM sys_outbox_events FOR UPDATE").Error)
		short, cancel := context.WithTimeout(ctx, time.Second)
		defer cancel()
		must(t, relay.relay(short))
		must(t, lock.Rollback().Error)
		must(t, exec.Command("docker", "pause", server).Run())
		func() {
			defer func() { must(t, exec.Command("docker", "unpause", server).Run()) }()
			must(t, relay.relay(ctx))
			var failed bool
			must(t, sql.Raw("SELECT attempts=1 AND available_at>now() AND lease_id IS NULL AND last_error<>'' FROM sys_outbox_events WHERE id=?", id).Scan(&failed).Error)
			if !failed {
				t.Fatal("missing backoff")
			}
		}()
		eventually(t, func() bool {
			must(t, relay.relay(ctx))
			n, err := relay.PendingCount(ctx)
			must(t, err)
			return n == 0
		})
		var published bool
		must(t, sql.Raw("SELECT attempts=2 AND published_at IS NOT NULL AND last_error='' FROM sys_outbox_events WHERE id=?", id).Scan(&published).Error)
		if !published {
			t.Fatal("missing confirmation")
		}
		msg, err := events.GetLastMsgForSubject(ctx, "events.test")
		must(t, err)
		if msg.Header.Get(HeaderMsgID) != id.String() || msg.Header.Get(HeaderRequestID) != "req" || msg.Header.Get(HeaderTraceID) != "trace" || msg.Header.Get(HeaderTenantID) != "12" {
			t.Fatal(msg.Header)
		}
		info, err := events.Info(ctx)
		must(t, err)
		if info.State.Msgs != 1 {
			t.Fatal(info.State.Msgs)
		}
		rollback := errors.New("rollback")
		for i, want := range []bool{true, true, false} {
			err := sql.Transaction(func(tx *gorm.DB) error {
				ok, err := TryConsumeInbox(ctx, tx, "reader", id, &tenant)
				if ok != want {
					return fmt.Errorf("insert=%v", ok)
				}
				if i == 0 && err == nil {
					return rollback
				}
				return err
			})
			if i == 0 && err == rollback {
				continue
			}
			must(t, err)
		}
	})
	t.Run("OfflineCrashAdvisory", func(t *testing.T) {
		consumer, err := jobs.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: "crash", FilterSubject: "jobs.ready.crash", AckPolicy: jetstream.AckExplicitPolicy, AckWait: c.cfg.AckWait, MaxDeliver: 1})
		must(t, err)
		must(t, c.Publish(ctx, Envelope{Subject: "jobs.ready.crash", TenantID: &tenant, Payload: []byte("42")}))
		msg, err := consumer.Next(jetstream.FetchMaxWait(time.Second))
		must(t, err)
		md, err := msg.Metadata()
		must(t, err)
		// 模拟收到任务后进程崩溃，下一次拉取触发超限通知。
		_, _ = consumer.Next(jetstream.FetchMaxWait(time.Second))
		eventually(t, func() bool {
			_, err := advisories.GetLastMsgForSubject(ctx, "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.JOBS.crash")
			return err == nil
		})
		archiveSubject := fmt.Sprintf("dlq.advisory.crash.%d", md.Sequence.Stream)
		if _, err := dlq.GetLastMsgForSubject(ctx, archiveSubject); !errors.Is(err, jetstream.ErrMsgNotFound) {
			t.Fatal(err)
		}
		// 暂时拒收死信，确认归档失败后通知重投且原件仍在。
		info, err := dlq.Info(ctx)
		must(t, err)
		limited := info.Config
		limited.MaxMsgSize = 1
		_, err = c.js.UpdateStream(ctx, limited)
		must(t, err)
		runCtx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- NewWorker(c, workerDB).Run(runCtx) }()
		defer func() { stop(); must(t, <-done) }()
		eventually(t, func() bool {
			archive, err := advisories.Consumer(ctx, "jobs-archive")
			if err != nil {
				return false
			}
			state, err := archive.Info(ctx)
			return err == nil && state.Delivered.Consumer >= 2 && state.NumAckPending == 1
		})
		_, err = jobs.GetMsg(ctx, md.Sequence.Stream)
		must(t, err)
		_, err = c.js.UpdateStream(ctx, info.Config)
		must(t, err)
		archive, err := advisories.Consumer(ctx, "jobs-archive")
		must(t, err)
		eventually(t, func() bool {
			state, err := archive.Info(ctx)
			must(t, err)
			if state.NumAckPending != 0 || state.AckFloor.Stream == 0 {
				return false
			}
			_, err = dlq.GetLastMsgForSubject(ctx, archiveSubject)
			_, originalErr := jobs.GetMsg(ctx, md.Sequence.Stream)
			return err == nil && errors.Is(originalErr, jetstream.ErrMsgNotFound)
		})
		// 验证删除原件后若通知在 Ack 前崩溃重投，再次执行 archive 可按稳定归档主题幂等确认。
		advRaw, err := advisories.GetLastMsgForSubject(ctx, "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.JOBS.crash")
		must(t, err)
		redelivered := &stubAdvisoryMsg{subject: advRaw.Subject, data: advRaw.Data}
		if err := NewWorker(c, workerDB).archive(ctx, redelivered, jobs); err != nil {
			t.Fatalf("重投幂等归档失败: %v", err)
		}
	})
	t.Run("SuccessBeforeAck", func(t *testing.T) {
		id := uuid.New()
		must(t, sql.Exec("INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status,last_error) VALUES(?,?,'success','key','pending','旧错误')", id, tenant).Error)
		consumer, err := jobs.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: "success", FilterSubject: "jobs.ready.success", AckPolicy: jetstream.AckExplicitPolicy})
		must(t, err)
		must(t, c.Publish(ctx, Envelope{Subject: "jobs.ready.success", TenantID: &tenant, Headers: map[string]string{HeaderJobID: id.String()}, Payload: []byte("42")}))
		msg, err := consumer.Next(jetstream.FetchMaxWait(time.Second))
		must(t, err)
		// 第一次提交成功状态时模拟数据库拒写，必须延迟重投。
		must(t, sql.Exec("ALTER TABLE sys_async_jobs ADD CONSTRAINT reject_success CHECK (status <> 'succeeded')").Error)
		w := NewWorker(c, workerDB)
		must(t, w.process(ctx, msg, "success", func(context.Context, JobMeta, []byte) error { return nil }))
		must(t, sql.Exec("ALTER TABLE sys_async_jobs DROP CONSTRAINT reject_success").Error)
		msg, err = consumer.Next(jetstream.FetchMaxWait(5 * time.Second))
		must(t, err)
		md, err := msg.Metadata()
		must(t, err)
		if md.NumDelivered != 2 {
			t.Fatal(md.NumDelivered)
		}
		verify := func(status string) {
			t.Helper()
			var ok bool
			must(t, sql.Raw(`SELECT status=? AND attempts=? AND stream_seq=? AND (status!='succeeded' OR last_error='') FROM sys_async_jobs WHERE id=?`, status, md.NumDelivered, md.Sequence.Stream, id).Row().Scan(&ok))
			if !ok {
				t.Fatal(status)
			}
		}
		acked := false
		wrapped := checkedAck{Msg: msg, before: func() { verify("succeeded"); acked = true }}
		must(t, w.process(ctx, wrapped, "success", func(context.Context, JobMeta, []byte) error { verify("running"); return nil }))
		if !acked {
			t.Fatal("未确认成功任务")
		}
	})
	t.Run("Workers", func(t *testing.T) { testWorkers(t, c, sql, workerDB, jobs, dlq, relay) })
	t.Run("ShutdownWaitsForHandler", func(t *testing.T) {
		runCtx, stop := context.WithCancel(ctx)
		defer stop()
		w := NewWorker(c, workerDB)
		started := make(chan struct{})
		release := make(chan struct{})
		must(t, Register(w, "shutdown", func(_ context.Context, _ JobMeta, _ int) error {
			close(started)
			<-release
			return nil
		}))
		stopped := make(chan error, 1)
		go func() { stopped <- w.Run(runCtx) }()
		must(t, c.Publish(ctx, Envelope{Subject: "jobs.ready.shutdown", TenantID: &tenant, Payload: []byte("1")}))
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			close(release)
			t.Fatal("handler timeout")
		}
		stop()
		select {
		case err := <-stopped:
			close(release)
			t.Fatalf("early exit %v", err)
		case <-time.After(2 * cfg.AckWait):
		}
		close(release)
		must(t, <-stopped)
		eventually(t, func() bool {
			_, err := jobs.GetLastMsgForSubject(ctx, "jobs.ready.shutdown")
			return errors.Is(err, jetstream.ErrMsgNotFound)
		})
	})
}

func testWorkers(t *testing.T, c *Client, sql, workerDB *gorm.DB, jobs, dlq jetstream.Stream, relay *OutboxRelay) {
	ctx, cancel := context.WithCancel(t.Context())
	var slow, permanentCalls, retries atomic.Int32
	done := make(chan error, 2)
	for range 2 {
		w := NewWorker(c, workerDB)
		must(t, Register(w, "slow", func(_ context.Context, m JobMeta, p int) error {
			slow.Add(1)
			time.Sleep(3 * c.cfg.AckWait)
			return nil
		}))
		must(t, Register(w, "bad", func(_ context.Context, m JobMeta, p int) error {
			permanentCalls.Add(1)
			return PermanentError(errors.New("bad"))
		}))
		must(t, Register(w, "retry", func(_ context.Context, m JobMeta, p int) error {
			retries.Add(1)
			return errors.New("retry")
		}))
		go func() { done <- w.Run(ctx) }()
	}
	defer func() {
		cancel()
		for range 2 {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
	}()
	tenant := uint64(12)
	send := func(kind string, id uuid.UUID) {
		must(t, c.Publish(ctx, Envelope{Subject: "jobs.ready." + kind, TenantID: &tenant, Headers: map[string]string{HeaderJobID: id.String()}, Payload: []byte("42")}))
	}
	for _, kind := range []string{"slow", "bad", "retry", "mismatch"} {
		id := uuid.New()
		owner := tenant
		if kind == "mismatch" {
			owner++
			kind = "bad"
		}
		must(t, sql.Exec("INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status) VALUES(?,?,?,'key','queued')", id, owner, kind).Error)
		send(kind, id)
	}
	send("bad", uuid.New())
	t.Run("ForceRLSRejectsMissingAndCrossTenant", func(t *testing.T) {
		eventually(t, func() bool {
			n, err := relay.PendingCount(ctx)
			must(t, err)
			info, err := jobs.Info(ctx)
			must(t, err)
			return n == 4 && info.State.Msgs == 1
		})
		if slow.Load() != 1 || permanentCalls.Load() != 1 || retries.Load() != 2 {
			t.Fatal(slow.Load(), permanentCalls.Load(), retries.Load())
		}
		var count int
		must(t, sql.Raw("SELECT count(*) FROM sys_async_jobs WHERE status='dead_letter' AND tenant_id=12 AND stream_seq>0 AND last_error<>''").Scan(&count).Error)
		if count != 2 {
			t.Fatal(count)
		}
		must(t, sql.Raw("SELECT count(*) FROM sys_async_jobs WHERE tenant_id=13 AND status='queued' AND attempts=0").Scan(&count).Error)
		if count != 1 {
			t.Fatal(count)
		}
		must(t, sql.Raw("SELECT count(*) FROM sys_outbox_events WHERE payload->>'error'=? AND payload->'meta'->>'NumDelivered'='1'", errJobNotFound.Error()).Scan(&count).Error)
		if count != 2 {
			t.Fatal(count)
		}
		relayCtx, stop := context.WithCancel(ctx)
		stopped := make(chan error, 1)
		go func() { stopped <- relay.Run(relayCtx) }()
		defer func() { stop(); must(t, <-stopped) }()
		relay.Notify()
		eventually(t, func() bool {
			n, err := relay.PendingCount(ctx)
			must(t, err)
			return n == 0
		})
		for _, kind := range []string{"bad", "retry"} {
			_, err := dlq.GetLastMsgForSubject(ctx, "dlq.jobs."+kind)
			must(t, err)
		}
	})

	// 验证任务写入 succeeded 后若丢 Ack 重投，Worker 原子跳过终态任务且不重复执行处理器。
	t.Run("SkipsAlreadySucceededRedelivery", func(t *testing.T) {
		before := slow.Load()
		doneID := uuid.New()
		must(t, sql.Exec("INSERT INTO sys_async_jobs(id,tenant_id,kind,idem_key,status) VALUES(?,?,?,'done-key','succeeded')", doneID, tenant, "slow").Error)
		send("slow", doneID)
		eventually(t, func() bool {
			info, err := jobs.Info(ctx)
			must(t, err)
			return info.State.Msgs == 1
		})
		if slow.Load() != before {
			t.Fatalf("已成功终态任务重投后被重复执行: before=%d after=%d", before, slow.Load())
		}
		var status string
		must(t, sql.Raw("SELECT status FROM sys_async_jobs WHERE id=? AND tenant_id=?", doneID, tenant).Scan(&status).Error)
		if status != "succeeded" {
			t.Fatalf("预期终态保持 succeeded，实际 %q", status)
		}
	})
}

type stubAdvisoryMsg struct {
	jetstream.Msg
	subject string
	data    []byte
}

func (s *stubAdvisoryMsg) Subject() string { return s.subject }
func (s *stubAdvisoryMsg) Data() []byte    { return s.data }

type checkedAck struct {
	jetstream.Msg
	before func()
}

func (m checkedAck) Ack() error {
	m.before()
	return m.Msg.Ack()
}
