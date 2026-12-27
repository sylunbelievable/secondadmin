package file

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
)

type initInput struct {
	OriginalName   string `json:"originalName" required:"true"`
	ExpectedSize   int64  `json:"expectedSize" required:"true"`
	MIMEType       string `json:"mimeType" required:"true"`
	ChecksumSHA256 string `json:"checksumSha256,omitempty"`
	BizCode        string `json:"bizCode,omitempty"`
}

type initResult struct {
	FileID    uint64            `json:"fileId,string"`
	Upload    storage.SignedURL `json:"upload"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

var validExt = regexp.MustCompile(`^\.[a-z0-9]{1,10}$`)
var validSum = regexp.MustCompile(`^[a-f0-9]{64}$`)

func safeExt(name string) string {
	ext := strings.ToLower(path.Ext(name))
	if validExt.MatchString(ext) {
		return ext
	}
	return ""
}

func (s service) initUpload(ctx context.Context, in initInput) (out initResult, err error) {
	if s.provider == nil {
		return out, apperr.ServiceUnavailable("对象存储未配置", nil)
	}
	in.OriginalName = strings.TrimSpace(in.OriginalName)
	in.ChecksumSHA256 = strings.ToLower(in.ChecksumSHA256)
	in.MIMEType = strings.ToLower(strings.TrimSpace(in.MIMEType))
	in.BizCode = strings.TrimSpace(in.BizCode)
	if in.OriginalName == "" || in.OriginalName == "." || in.OriginalName == ".." ||
		len(in.OriginalName) > 255 || strings.ContainsAny(in.OriginalName, `/\`) || strings.IndexFunc(in.OriginalName, unicode.IsControl) >= 0 {
		return out, system.Invalid("文件名无效")
	}
	if in.ExpectedSize <= 0 || in.ExpectedSize > s.cfg.MaxFileSizeBytes ||
		!s.allowed(in.MIMEType) || in.ChecksumSHA256 != "" && !validSum.MatchString(in.ChecksumSHA256) {
		return out, system.Invalid("文件大小、类型或摘要无效")
	}
	err = s.tenant(ctx, func(tx *gorm.DB, p auth.Principal) error {
		id, e := s.IDs.NextID()
		if e != nil {
			return e
		}
		if e = adjustQuota(tx, p.TenantID, in.ExpectedSize); e != nil {
			return e
		}
		// 只授权随机临时键；数据库占位符从不用于对象写入。
		token := uuid.NewString()
		temp := fmt.Sprintf("tmp/%d/%s", p.TenantID, token)
		out.FileID = id
		out.ExpiresAt = time.Now().UTC().Add(s.cfg.PendingTTL)
		if e = tx.Exec(`INSERT INTO sys_files(id,tenant_id,owner_id,biz_code,provider,bucket,object_key,temp_key,original_name,expected_size,mime_type,checksum_sha256,status,expires_at)
VALUES(?,?,?,NULLIF(?,''),?,?,?,?,?,?,?,?,'pending',?)`, id, p.TenantID, p.UserID, in.BizCode, s.provider.Name(), s.provider.Bucket(), "pending/"+token, temp, in.OriginalName, in.ExpectedSize, in.MIMEType, in.ChecksumSHA256, out.ExpiresAt).Error; e != nil {
			return e
		}
		out.Upload, e = s.provider.PresignPut(ctx, temp, storage.PresignOptions{Expires: min(s.cfg.PresignPutTTL, s.cfg.PendingTTL), ContentType: in.MIMEType, ContentLength: in.ExpectedSize, ChecksumSHA256: in.ChecksumSHA256})
		return e
	})
	return
}

func (s service) complete(ctx context.Context, k system.Key) (out FileItem, err error) {
	if s.provider == nil {
		return out, apperr.ServiceUnavailable("对象存储未配置", nil)
	}
	var temp storage.Ref
	err = s.tenant(ctx, func(tx *gorm.DB, p auth.Principal) error {
		var f record
		if e := files(tx).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", k.ID).Take(&f).Error; e != nil {
			return e
		}
		if f.OwnerID != p.UserID {
			return apperr.Forbidden("只能完成自己的上传")
		}
		if f.Bucket != s.provider.Bucket() {
			return apperr.Conflict("BUCKET_CHANGED", "上传存储桶已变更")
		}
		if f.Status != "pending" || f.ExpiresAt == nil || !time.Now().Before(*f.ExpiresAt) {
			return apperr.Conflict("UPLOAD_INACTIVE", "上传已结束或过期")
		}
		temp = storage.Ref{Bucket: f.Bucket, Key: f.TempKey}
		head, e := s.provider.Head(ctx, temp)
		if errors.Is(e, storage.ErrNotFound) {
			return system.Invalid("尚未上传文件")
		}
		if e != nil {
			return e
		}
		if head.Size <= 0 || head.Size != f.ExpectedSize || head.Size > s.cfg.MaxFileSizeBytes {
			return system.Invalid("文件大小不匹配")
		}
		temp.VersionID = head.VersionID
		if e = s.inspect(ctx, temp, f); e != nil {
			return e
		}
		// 每次复制生成全新私有键，旧签名即使重放也只能覆盖临时对象。
		key := fmt.Sprintf("tenants/%d/%s/%s%s", p.TenantID, time.Now().UTC().Format("2006/01"), uuid.NewString(), safeExt(f.OriginalName))
		copied, e := s.provider.Copy(ctx, temp, key, f.MIMEType)
		if e != nil {
			return e
		}
		final := storage.Ref{Bucket: s.provider.Bucket(), Key: key, VersionID: copied.VersionID}
		saved := false
		defer func() {
			// 只补偿明确失败的事务体，避免提交结果未知时误删已生效对象。
			if !saved {
				cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = s.provider.Delete(cleanup, final)
			}
		}()
		m, e := s.provider.Head(ctx, final)
		if e != nil {
			return e
		}
		if m.Size != head.Size {
			return system.Invalid("复制后文件大小不匹配")
		}
		// 无固定版本时临时对象可能在读取和复制之间变化，必须复验最终内容。
		if temp.VersionID == "" || temp.VersionID == "null" {
			if e = s.inspect(ctx, final, f); e != nil {
				return e
			}
		}
		if e = adjustQuota(tx, p.TenantID, m.Size-f.ExpectedSize); e != nil {
			return e
		}
		res := tx.Raw(`UPDATE sys_files SET object_key=?,actual_size=?,mime_type=?,etag=?,version_id=?,status='ready',updated_at=now()
WHERE id=? AND tenant_id=? AND owner_id=? AND status='pending' AND expires_at>clock_timestamp() RETURNING *`, key, m.Size, f.MIMEType, m.ETag, m.VersionID, k.ID, p.TenantID, p.UserID).Scan(&out)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return apperr.Conflict("UPLOAD_INACTIVE", "上传已结束或过期")
		}
		if e = enqueueGC(tx, f, false); e != nil {
			return e
		}
		saved = true
		return nil
	})
	if err == nil {
		cleanup, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		_ = s.provider.DeleteAllVersions(cleanup, temp.Bucket, temp.Key)
	}
	return
}
