// Package file 管理租户私有文件的预签名上传、下载和回收。
package file

import (
	"context"
	"errors"
	"math"
	"mime"
	"time"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct {
	system.Store
	provider storage.Provider
	cfg      config.Storage
}

// Register 注册文件管理接口，统一要求租户管理员权限。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator, provider storage.Provider, cfg config.Storage) error {
	s := service{system.Store{DB: d, IDs: ids}, provider, cfg}
	op := func(id, method, suffix string) httpapi.Operation {
		return httpapi.Operation{ID: id, Method: method, Path: "/api/v1/files" + suffix, Access: httpapi.AccessTenantAdmin, Tags: []string{"file"}}
	}
	return errors.Join(
		httpapi.Handle(r, op("fileInitUpload", "POST", "/init-upload"), s.initUpload),
		httpapi.Handle(r, op("fileCompleteUpload", "POST", "/{id}/complete-upload"), s.complete),
		httpapi.Handle(r, op("fileList", "GET", ""), s.list),
		httpapi.Handle(r, op("fileDownloadURL", "GET", "/{id}/download-url"), s.download),
		httpapi.HandleNoOutput(r, op("fileRemove", "DELETE", "/{id}"), s.remove),
	)
}

// FileItem 仅返回业务字段，不暴露存储路径。
type FileItem struct {
	ID             uint64    `json:"id,string"`
	TenantID       uint64    `json:"tenantId,string"`
	OwnerID        uint64    `json:"ownerId,string"`
	OriginalName   string    `json:"originalName"`
	BizCode        string    `json:"bizCode,omitempty"`
	ExpectedSize   int64     `json:"expectedSize"`
	ActualSize     int64     `json:"actualSize"`
	MIMEType       string    `json:"mimeType" gorm:"column:mime_type"`
	ChecksumSHA256 string    `json:"checksumSha256,omitempty" gorm:"column:checksum_sha256"`
	Status         string    `json:"status"`
	CreatedAt      time.Time `json:"createdAt"`
	UpdatedAt      time.Time `json:"updatedAt"`
}

type record struct {
	FileItem
	Bucket, ObjectKey, TempKey, VersionID string
	ExpiresAt                             *time.Time
}

type filter struct {
	system.Pagination
	Status  string `query:"status"`
	BizCode string `query:"bizCode"`
	Keyword string `query:"keyword"`
}

func (s service) tenant(ctx context.Context, fn func(*gorm.DB, auth.Principal) error) error {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || p.IsPlatformAdmin || p.UserID == 0 || p.UserID > math.MaxInt64 {
		return apperr.Unauthorized("无有效租户用户")
	}
	return s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		if tid != p.TenantID {
			return apperr.Forbidden("租户身份不匹配")
		}
		return fn(tx, p)
	})
}

func files(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_files").Where("deleted_at IS NULL") }

func (s service) list(ctx context.Context, in filter) (out system.Page[FileItem], err error) {
	err = s.tenant(ctx, func(tx *gorm.DB, p auth.Principal) error {
		q := files(tx)
		if in.Status != "" {
			q = q.Where("status=?", in.Status)
		}
		if in.BizCode != "" {
			q = q.Where("biz_code=?", in.BizCode)
		}
		if in.Keyword != "" {
			q = q.Where("strpos(lower(original_name),lower(?))>0", in.Keyword)
		}
		return system.List(q, in.Pagination, "created_at DESC,id DESC", &out)
	})
	return
}

func (s service) download(ctx context.Context, k system.Key) (out storage.SignedURL, err error) {
	if s.provider == nil {
		return out, apperr.ServiceUnavailable("对象存储未配置", nil)
	}
	err = s.tenant(ctx, func(tx *gorm.DB, p auth.Principal) error {
		var f record
		if err := files(tx).Where("id=? AND status='ready'", k.ID).Take(&f).Error; err != nil {
			return err
		}
		disposition := mime.FormatMediaType("attachment", map[string]string{"filename": f.OriginalName})
		var e error
		out, e = s.provider.PresignGet(ctx, storage.Ref{Bucket: f.Bucket, Key: f.ObjectKey, VersionID: f.VersionID}, storage.PresignOptions{Expires: s.cfg.PresignGetTTL, ContentDisposition: disposition})
		return e
	})
	return
}

// adjustQuota 锁定租户行串行预占、差额结算与释放，和文件状态变更共同提交或回滚。
func adjustQuota(tx *gorm.DB, tid uint64, delta int64) error {
	var used, limit int64
	if err := tx.Raw(`SELECT GREATEST(0,(quota->>'usedStorageBytes')::bigint),
COALESCE((quota->>'maxStorageBytes')::bigint,0)
FROM sys_tenants WHERE id=? FOR UPDATE`, tid).Row().Scan(&used, &limit); err != nil {
		return err
	}
	if delta > 0 && (delta > math.MaxInt64-used || limit > 0 && delta > limit-used) {
		return apperr.Conflict("QUOTA_EXCEEDED", "租户存储配额不足")
	}
	return system.Changed(tx.Exec(`UPDATE sys_tenants SET quota=jsonb_set(quota,'{usedStorageBytes}',to_jsonb(GREATEST(0,?::bigint))),updated_at=now() WHERE id=?`, used+delta, tid))
}
