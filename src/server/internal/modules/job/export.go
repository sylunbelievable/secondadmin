package job

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/notification"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
)

// JobKindExportUsersCSV 是用户报表的业务类型。
const JobKindExportUsersCSV = "export.users_csv"

// 队列只接受单段主题名。
const exportSubject = "export_users_csv"

// maxExportRows 限制单次 CSV 导出最大行数，超出时显式拒绝而非静默截断。
var maxExportRows = 50000

// ExportUsersPayload 包含筛选条件和经认证的发起人，定时任务可省略发起人。
type ExportUsersPayload struct {
	Keyword     string `json:"keyword"`
	Status      int    `json:"status"`
	RequestedBy uint64 `json:"requestedBy,string"`
}

// ExportUsersResult 供任务详情展示文件与导出规模。
type ExportUsersResult struct {
	FileID    uint64 `json:"fileId,string"`
	FileName  string `json:"fileName"`
	RowCount  int    `json:"rowCount"`
	SizeBytes int64  `json:"sizeBytes"`
}

type exportInput struct {
	Keyword string `json:"keyword,omitempty"`
	Status  int    `json:"status,omitempty"`
}

func (s service) exportUsers(ctx context.Context, in exportInput) (out JobItem, err error) {
	p, ok := auth.PrincipalFromContext(ctx)
	tid, _ := db.TenantFromContext(ctx)
	if !ok || p.IsPlatformAdmin || p.UserID == 0 || p.TenantID != tid {
		return out, apperr.Unauthorized("缺少有效用户")
	}
	if in.Status < 0 || in.Status > 2 {
		return out, system.Invalid("用户状态无效")
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		var e error
		out, e = EnqueueJob(tx.Statement.Context, tx, tid, JobKindExportUsersCSV, uuid.NewString(), ExportUsersPayload{Keyword: strings.TrimSpace(in.Keyword), Status: in.Status, RequestedBy: p.UserID})
		return e
	})
	return
}

// 防止表格软件把用户输入解释成公式。
func safeCell(v string) string {
	if v != "" && strings.ContainsRune("=+-@\t\r\n", rune(v[0])) {
		return "'" + v
	}
	return v
}

type exportUser struct {
	ID                                  uint64
	Username, DisplayName, Email, Phone string
	Status                              int
	CreatedAt                           time.Time
}

func usersCSV(users []exportUser) ([]byte, error) {
	var b bytes.Buffer
	b.WriteString("\xef\xbb\xbf")
	w := csv.NewWriter(&b)
	if err := w.Write([]string{"ID", "用户名", "显示名称", "邮箱", "电话", "状态", "创建时间"}); err != nil {
		return nil, err
	}
	for _, u := range users {
		if err := w.Write([]string{strconv.FormatUint(u.ID, 10), safeCell(u.Username), safeCell(u.DisplayName), safeCell(u.Email), safeCell(u.Phone), strconv.Itoa(u.Status), u.CreatedAt.UTC().Format(time.RFC3339)}); err != nil {
			return nil, err
		}
	}
	w.Flush()
	return b.Bytes(), w.Error()
}

// RegisterExportUsersHandler 注册租户用户导出任务，上传期间不持有数据库行锁。
func RegisterExportUsersHandler(w *queue.Worker, d *db.DB, ids *idgen.Generator, provider storage.Provider, cfg config.Storage) error {
	return queue.Register(w, exportSubject, func(ctx context.Context, m queue.JobMeta, p ExportUsersPayload) error {
		tid, ok := db.TenantFromContext(ctx)
		if !ok || tid != m.TenantID || m.JobID == uuid.Nil || p.Status < 0 || p.Status > 2 {
			return queue.PermanentError(system.Invalid("导出任务参数无效"))
		}
		ctx = db.WithSystemBypass(ctx, "")
		var users []exportUser
		var alreadyProcessed bool
		owner := p.RequestedBy
		// 仅在明确不可重试时通知失败，避免临时故障触发误报。失败事务已回滚，另起租户事务写入通知。
		fail := func(cause error) error {
			err := d.WithTx(ctx, func(tx *gorm.DB) error {
				_, e := notification.Send(ctx, tx, ids, notification.SendInput{
					UserIDs: []uint64{owner}, Category: notification.CategoryAlert,
					Title: "用户 CSV 导出失败", Content: "请前往任务中心查看失败原因",
					BizType: JobKindExportUsersCSV, BizID: m.JobID.String(),
					ActionURL: "/system/jobs?keyword=" + m.JobID.String(), DedupKey: "export-failed:" + m.JobID.String(),
				})
				return e
			})
			return queue.PermanentError(errors.Join(cause, err))
		}
		err := d.WithReadTx(ctx, func(tx *gorm.DB) error {
			// 先查收件箱去重标记，重复投递时直接跳过 CSV 生成与对象存储上传。
			if err := tx.Raw(`SELECT EXISTS(SELECT 1 FROM sys_inbox_events WHERE consumer=? AND event_id=?)`, JobKindExportUsersCSV, m.JobID).Row().Scan(&alreadyProcessed); err != nil {
				return err
			}
			if alreadyProcessed {
				return nil
			}
			if owner != 0 {
				var valid bool
				if err := system.Table(tx, "sys_users").Select("count(*) > 0").Where("id=?", owner).Row().Scan(&valid); err != nil {
					return err
				}
				if !valid {
					owner = 0
				}
			}
			if owner == 0 {
				if err := system.Table(tx, "sys_users").Select("id").Where("status=1").Order("id").Take(&owner).Error; err != nil {
					return err
				}
			}
			q := system.Table(tx, "sys_users").Select("id,username,display_name,email,phone,status,created_at")
			if p.Status != 0 {
				q = q.Where("status=?", p.Status)
			}
			if p.Keyword != "" {
				like := "%" + p.Keyword + "%"
				q = q.Where("(username ILIKE ? OR display_name ILIKE ? OR email ILIKE ? OR phone ILIKE ?)", like, like, like, like)
			}
			return q.Order("id ASC").Limit(maxExportRows + 1).Find(&users).Error
		})
		if err != nil {
			return err
		}
		if alreadyProcessed {
			return nil
		}
		if provider == nil {
			return fail(apperr.ServiceUnavailable("对象存储未配置", nil))
		}
		if len(users) > maxExportRows {
			return fail(fmt.Errorf("导出行数超过上限 %d，请缩小筛选条件后重试", maxExportRows))
		}
		data, err := usersCSV(users)
		if err != nil {
			return err
		}
		size := int64(len(data))
		if cfg.MaxFileSizeBytes > 0 && size > cfg.MaxFileSizeBytes {
			return fail(system.Invalid("报表超过文件大小限制"))
		}
		id, err := ids.NextID()
		if err != nil {
			return err
		}
		now := time.Now().UTC()
		result := ExportUsersResult{FileID: id, FileName: "users-" + now.Format("20060102-150405") + ".csv", RowCount: len(users), SizeBytes: size}
		key := fmt.Sprintf("tenants/%d/exports/%s/%s.csv", tid, now.Format("2006/01"), uuid.NewString())
		sum := fmt.Sprintf("%x", sha256.Sum256(data))
		meta, err := provider.Put(ctx, key, bytes.NewReader(data), storage.Meta{Size: size, ContentType: "text/csv", ChecksumSHA256: sum})
		if err != nil {
			return err
		}
		// 在同一租户事务内原子写入收件箱去重、扣减配额、文件记录、任务结果与终态 succeeded。
		var consumed bool
		err = d.WithTx(ctx, func(tx *gorm.DB) error {
			fresh, e := queue.TryConsumeInbox(ctx, tx, JobKindExportUsersCSV, m.JobID, &tid)
			if e != nil || !fresh {
				return e
			}
			consumed = true
			if e = reserveQuota(tx, tid, size); e != nil {
				return e
			}
			if e = tx.Exec(`INSERT INTO sys_files(id,tenant_id,owner_id,status,mime_type,provider,bucket,object_key,original_name,expected_size,actual_size,checksum_sha256,etag,version_id)
 VALUES(?,?,?,'ready','text/csv',?,?,?,?,?,?,?,?,?)`, id, tid, owner, provider.Name(), provider.Bucket(), key, result.FileName, size, size, sum, meta.ETag, meta.VersionID).Error; e != nil {
				return e
			}
			if e = setResult(tx, tid, m.JobID, result); e != nil {
				return e
			}
			if e = system.Changed(tx.Exec(`UPDATE sys_async_jobs SET status='succeeded',last_error='',updated_at=now() WHERE tenant_id=? AND id=?`, tid, m.JobID)); e != nil {
				return e
			}
			// 文件、成功状态、通知及其发件箱必须同时提交。
			_, e = notification.Send(ctx, tx, ids, notification.SendInput{
				UserIDs: []uint64{owner}, Category: notification.CategorySystem,
				Title: "用户 CSV 导出已完成", Content: fmt.Sprintf("已导出 %d 条用户记录（%s），请前往任务中心下载", result.RowCount, result.FileName),
				BizType: JobKindExportUsersCSV, BizID: m.JobID.String(), Meta: result,
				ActionURL: "/system/jobs?keyword=" + m.JobID.String(), DedupKey: "export-done:" + m.JobID.String(),
			})
			return e
		})
		if err != nil || !consumed {
			// 提交返回歧义错误时必须在主库锁定任务行等待原事务落定，再核对 sys_files 是否已提交；不确定则不盲目删对象。
			reconcileCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
			defer cancel()
			committed, checkErr := reconcileExportCommit(reconcileCtx, d, tid, m.JobID, key)
			if checkErr == nil && committed {
				return nil
			}
			if checkErr != nil {
				return errors.Join(err, checkErr)
			}
			err = errors.Join(err, provider.Delete(reconcileCtx, storage.Ref{Bucket: provider.Bucket(), Key: key, VersionID: meta.VersionID}))
			if errors.Is(err, errQuotaExceeded) {
				return fail(err)
			}
			return err
		}
		return nil
	})
}

// reconcileExportCommit 在主库租户事务内锁定任务行以等待原提交事务结束，再查询对象是否已登记，彻底避免读副本延迟误删正式文件。
func reconcileExportCommit(ctx context.Context, d *db.DB, tid uint64, jobID uuid.UUID, objectKey string) (bool, error) {
	var committed bool
	txCtx := db.WithTenant(db.WithSystemBypass(ctx, ""), tid)
	err := d.WithTx(txCtx, func(tx *gorm.DB) error {
		var status string
		if e := system.Table(tx, table).Select("status").Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", jobID).Row().Scan(&status); e != nil {
			return e
		}
		return system.Table(tx, "sys_files").Select("count(*) > 0").Where("object_key=?", objectKey).Row().Scan(&committed)
	})
	return committed, err
}

var errQuotaExceeded = system.Invalid("租户存储配额不足")

// 与普通文件上传共用租户行锁，串行检查并增加存储用量。
func reserveQuota(tx *gorm.DB, tid uint64, size int64) error {
	var used, limit int64
	if err := tx.Raw(`SELECT GREATEST(0,(quota->>'usedStorageBytes')::bigint),COALESCE((quota->>'maxStorageBytes')::bigint,0)
 FROM sys_tenants WHERE id=? FOR UPDATE`, tid).Row().Scan(&used, &limit); err != nil {
		return err
	}
	if limit > 0 && size > limit-used {
		return queue.PermanentError(errQuotaExceeded)
	}
	return system.Changed(tx.Exec(`UPDATE sys_tenants SET quota=jsonb_set(quota,'{usedStorageBytes}',to_jsonb(?::bigint+?::bigint)),updated_at=now() WHERE id=?`, used, size, tid))
}
