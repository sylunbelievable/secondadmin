package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

func isMsgNotFound(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, jetstream.ErrMsgNotFound) {
		return true
	}
	// nats.go DeleteMsg 使用 fmt.Errorf("%w: %s", ErrMsgDeleteUnsuccessful, resp.Error.Error())，
	// 不会以 %w 包装 APIError，因此需同时匹配 ErrMsgDeleteUnsuccessful + err_code=10043。
	if errors.Is(err, jetstream.ErrMsgDeleteUnsuccessful) && strings.Contains(err.Error(), "err_code=10043") {
		return true
	}
	var apiErr *jetstream.APIError
	return errors.As(err, &apiErr) && (apiErr.ErrorCode == 10043 || apiErr.ErrorCode == 10037)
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
	// 按 consumer + stream_seq 构造稳定归档主题，支持删除原件后崩溃重投时的幂等核验。
	archiveSubject := fmt.Sprintf("dlq.advisory.%s.%d", consumer, a.Seq)
	dlqStream, err := w.c.js.Stream(ctx, "DLQ")
	if err != nil {
		return err
	}
	if _, err := dlqStream.GetLastMsgForSubject(ctx, archiveSubject); err == nil {
		// 死信流已存在该序列归档记录，补删原件（忽略已删除）后直接返回成功以确认通知。
		if delErr := stream.DeleteMsg(ctx, a.Seq); delErr != nil && !isMsgNotFound(delErr) {
			return delErr
		}
		return nil
	} else if !isMsgNotFound(err) {
		return err
	}

	raw, err := stream.GetMsg(ctx, a.Seq)
	var body map[string]any
	if isMsgNotFound(err) {
		// 若原件已不在工作队列且死信无记录，仍将通知元数据归档到 DLQ 避免无限重投阻塞。
		body = map[string]any{"advisory": json.RawMessage(msg.Data()), "original_missing": true}
	} else if err != nil {
		return err
	} else {
		body = map[string]any{"advisory": json.RawMessage(msg.Data()), "subject": raw.Subject, "headers": raw.Header, "payload": original(raw.Data)}
	}
	payload, err := json.Marshal(body)
	if err != nil {
		return err
	}
	env := Envelope{Subject: archiveSubject, Payload: payload}
	if a.ID != "" {
		env.ID = uuid.NewSHA1(uuid.NameSpaceOID, []byte(a.ID))
	}
	// 收到死信流持久化确认后再删除工作队列原件，并忽略原件已删除错误。
	if err = w.c.Publish(ctx, env); err != nil {
		return err
	}
	if delErr := stream.DeleteMsg(ctx, a.Seq); delErr != nil && !isMsgNotFound(delErr) {
		return delErr
	}
	return nil
}
