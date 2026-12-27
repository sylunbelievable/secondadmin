package file

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
)

const (
	// JobKindFileGC 标识文件回收消费者。
	JobKindFileGC = "file_gc"
	// SubjectFileGC 是文件回收发件箱主题。
	SubjectFileGC = "jobs.ready.file_gc"
)

type gcPayload struct {
	FileID    uint64 `json:"fileId,string"`
	TenantID  uint64 `json:"tenantId,string"`
	Bucket    string `json:"bucket"`
	ObjectKey string `json:"objectKey"`
	TempKey   string `json:"tempKey"`
	VersionID string `json:"versionId"`
}

func enqueueGC(tx *gorm.DB, f record, final bool) error {
	job := gcPayload{FileID: f.ID, TenantID: f.TenantID, Bucket: f.Bucket, TempKey: f.TempKey}
	if final {
		job.ObjectKey, job.VersionID = f.ObjectKey, f.VersionID
	}
	payload, err := json.Marshal(job)
	if err != nil {
		return err
	}
	env := queue.Envelope{TenantID: &f.TenantID, Subject: SubjectFileGC, Payload: payload}
	if _, err = queue.WriteOutbox(tx.Statement.Context, tx, env); err != nil {
		return err
	}
	// 旧签名在到期前可能重新上传，过期后追加一次仅针对临时键的回收。
	if f.Status == "pending" && f.ExpiresAt != nil && f.ExpiresAt.After(time.Now()) {
		id, err := queue.WriteOutbox(tx.Statement.Context, tx, env)
		if err != nil {
			return err
		}
		return tx.Exec("UPDATE sys_outbox_events SET available_at=? WHERE id=?", *f.ExpiresAt, id).Error
	}
	return nil
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.tenant(ctx, func(tx *gorm.DB, p auth.Principal) error {
		var f record
		if err := files(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", k.ID).Take(&f).Error; err != nil {
			return err
		}
		release := int64(0)
		switch f.Status {
		case "pending":
			release = f.ExpectedSize
		case "ready":
			release = f.ActualSize
		}
		if err := adjustQuota(tx, p.TenantID, -release); err != nil {
			return err
		}
		if err := system.Changed(tx.Exec("UPDATE sys_files SET status='deleted',deleted_at=now(),updated_at=now() WHERE tenant_id=? AND id=? AND deleted_at IS NULL", p.TenantID, k.ID)); err != nil {
			return err
		}
		return enqueueGC(tx, f, f.Status == "ready")
	})
}

// RegisterGCHandler 注册幂等回收处理器，删除前从主库核对归属及文件状态。
func RegisterGCHandler(w *queue.Worker, provider storage.Provider, d *db.DB) error {
	return queue.Register(w, JobKindFileGC, gcHandler(provider, d))
}

func gcHandler(provider storage.Provider, d *db.DB) queue.JobHandler[gcPayload] {
	return func(ctx context.Context, m queue.JobMeta, j gcPayload) error {
		if provider == nil {
			return apperr.ServiceUnavailable("对象存储未配置", nil)
		}
		invalid := queue.PermanentError(errors.New("回收任务与文件不匹配"))
		if j.TenantID == 0 || m.TenantID != j.TenantID || j.Bucket != provider.Bucket() {
			return invalid
		}
		ctx = db.WithTenant(ctx, m.TenantID)
		err := d.WithTx(ctx, func(tx *gorm.DB) error {
			var f record
			if err := system.Table(tx, "sys_files").Where("id=?", j.FileID).Take(&f).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return invalid
				}
				return err
			}
			if f.Status == "pending" || f.TempKey != j.TempKey || f.Bucket != j.Bucket {
				return invalid
			}
			if j.ObjectKey != "" && (f.Status != "deleted" || f.ObjectKey != j.ObjectKey || f.VersionID != j.VersionID) {
				return invalid
			}
			return nil
		})
		if err != nil {
			return err
		}
		// 对象不存在即已达成目标，部分成功后的重投不会再次扣减配额。
		if j.ObjectKey != "" {
			err = provider.Delete(ctx, storage.Ref{Bucket: j.Bucket, Key: j.ObjectKey, VersionID: j.VersionID})
			if err != nil && !errors.Is(err, storage.ErrNotFound) {
				return err
			}
		}
		if j.TempKey != "" {
			if err = provider.DeleteAllVersions(ctx, j.Bucket, j.TempKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
				return err
			}
		}
		return nil
	}
}

// SweepExpiredPending 逐租户绑定行级安全上下文，跳过其他工作进程已锁定的上传。
// 失败标记、释放预占和回收事件原子提交；存储异常由发件箱重试。
func SweepExpiredPending(ctx context.Context, d *db.DB, provider storage.Provider, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	if provider == nil {
		return 0, apperr.ServiceUnavailable("对象存储未配置", nil)
	}
	var tenants []uint64
	if tid, ok := db.TenantFromContext(ctx); ok {
		tenants = []uint64{tid}
	} else if err := d.WithPrimary(ctx).Table("sys_tenants").Order("id").Pluck("id", &tenants).Error; err != nil {
		return 0, err
	}
	count := 0
	for _, tid := range tenants {
		var expired []record
		err := d.WithTx(db.WithTenant(ctx, tid), func(tx *gorm.DB) error {
			if err := files(tx).Where("status='pending' AND expires_at < now() AND bucket=?", provider.Bucket()).Order("expires_at,id").Clauses(clause.Locking{Strength: "UPDATE", Options: "SKIP LOCKED"}).Limit(limit - count).Find(&expired).Error; err != nil {
				return err
			}
			var release int64
			for _, f := range expired {
				if err := system.Changed(tx.Exec("UPDATE sys_files SET status='failed',updated_at=now() WHERE tenant_id=? AND id=? AND status='pending'", tid, f.ID)); err != nil {
					return err
				}
				if err := enqueueGC(tx, f, false); err != nil {
					return err
				}
				release += f.ExpectedSize
			}
			if release == 0 {
				return nil
			}
			return adjustQuota(tx, tid, -release)
		})
		if err != nil {
			return count, err
		}
		for _, f := range expired {
			_ = provider.DeleteAllVersions(ctx, f.Bucket, f.TempKey)
		}
		count += len(expired)
		if count == limit {
			break
		}
	}
	return count, nil
}
