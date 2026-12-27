package queue

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"go.uber.org/zap"
	"gorm.io/gorm"
)

const advisorySubject = "$JS.EVENT.ADVISORY.CONSUMER.MAX_DELIVERIES.JOBS.>"

func original(data []byte) any {
	if json.Valid(data) {
		return json.RawMessage(data)
	}
	// 无法解码的负载按字节归档，避免毒消息再次阻塞死信写入。
	return data
}

func (w *Worker) deadLetter(ctx context.Context, m JobMeta, msg jetstream.Msg, cause error) error {
	data, err := json.Marshal(map[string]any{"meta": m, "subject": msg.Subject(), "error": cause.Error(), "payload": original(msg.Data())})
	if err != nil {
		return err
	}
	env := Envelope{Subject: "dlq.jobs." + m.Kind, Payload: data, Headers: map[string]string{HeaderRequestID: m.RequestID, HeaderTraceID: m.TraceID}}
	if m.TenantID != 0 {
		env.TenantID = &m.TenantID
	}
	// 状态与死信同事务提交；伪造租户不能修改其他租户的任务。
	if m.JobID == uuid.Nil || errors.Is(cause, errJobNotFound) {
		// 无关联任务的拒绝记录仅写入发件箱。
		_, err := WriteOutbox(ctx, w.db, env)
		return err
	}
	return w.jobTx(ctx, m.TenantID, func(tx *gorm.DB) error {
		result := tx.Exec(`UPDATE sys_async_jobs SET status='dead_letter',attempts=?,stream_seq=?,last_error=?,updated_at=now()
 WHERE id=? AND tenant_id=?`, m.NumDelivered, m.StreamSeq, cause.Error(), m.JobID, m.TenantID)
		if result.Error != nil {
			return result.Error
		}
		if result.RowsAffected != 1 {
			return errJobNotFound
		}
		_, err := WriteOutbox(ctx, tx, env)
		return err
	})
}

func (w *Worker) advisories(ctx context.Context, sub jetstream.Consumer, stream jetstream.Stream) {
	for ctx.Err() == nil {
		msg, err := sub.Next(jetstream.FetchContext(ctx))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if !errors.Is(err, nats.ErrTimeout) {
				w.c.log.Error("超限通知拉取失败", zap.Error(err))
				select {
				case <-ctx.Done():
					return
				case <-time.After(time.Second):
				}
			}
			continue
		}
		archiveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		err = w.archive(archiveCtx, msg, stream)
		cancel()
		if err != nil {
			w.c.log.Error("超限任务归档失败", zap.Error(err))
			err = msg.NakWithDelay(time.Second)
		} else {
			err = msg.Ack()
		}
		if err != nil {
			w.c.log.Error("超限通知确认失败", zap.Error(err))
		}
	}
}

func (w *Worker) archive(ctx context.Context, msg jetstream.Msg, stream jetstream.Stream) error {
	var a struct {
		Seq uint64 `json:"stream_seq"`
		ID  string `json:"id"`
	}
	if err := json.Unmarshal(msg.Data(), &a); err != nil {
		return err
	}
	if a.Seq == 0 {
		return errors.New("missing stream sequence")
	}
	consumer := strings.TrimPrefix(msg.Subject(), strings.TrimSuffix(advisorySubject, ">"))
	raw, err := stream.GetMsg(ctx, a.Seq)
	if err != nil {
		return err
	}
	payload, err := json.Marshal(map[string]any{"advisory": json.RawMessage(msg.Data()), "subject": raw.Subject, "headers": raw.Header, "payload": original(raw.Data)})
	if err != nil {
		return err
	}
	env := Envelope{Subject: "dlq.advisory." + consumer, Payload: payload}
	if a.ID != "" {
		env.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(a.ID))
	}
	// 崩溃后没有原始确认句柄，收到死信流持久化确认才删除工作队列原件。
	if err = w.c.Publish(ctx, env); err != nil {
		return err
	}
	return stream.DeleteMsg(ctx, a.Seq)
}
