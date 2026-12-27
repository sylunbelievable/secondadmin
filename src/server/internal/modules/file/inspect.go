package file

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
)

const (
	docx = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
	xlsx = "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet"
)

// 缺省白名单排除可直接执行的网页、脚本和矢量图。
var defaults = []string{"image/png", "image/jpeg", "image/webp", "image/gif", "application/pdf", "text/plain", "text/csv", "application/json", "application/zip", xlsx, docx}

func (s service) allowed(t string) bool {
	if len(s.cfg.AllowedMIMEs) == 0 {
		return slices.Contains(defaults, t)
	}
	return slices.Contains(s.cfg.AllowedMIMEs, t)
}

// sniff 仅在真实容器或文本签名相符时参考扩展名，不以文件名覆盖网页等危险签名。
func sniff(b []byte, ext, declared string) string {
	detected, _, _ := strings.Cut(http.DetectContentType(b), ";")
	switch detected {
	case "text/plain":
		if declared == docx || declared == xlsx {
			return ""
		}
		prefix := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")))
		if strings.HasPrefix(prefix, "<svg") || strings.HasPrefix(prefix, "<html") || strings.HasPrefix(prefix, "<script") {
			return ""
		}
		if declared == "text/csv" && ext == ".csv" || declared == "application/json" && ext == ".json" {
			return declared
		}
	case "application/zip":
		if validOfficeArchive(b, ext, declared) {
			return declared
		}
	}
	return detected
}

const maxOfficeSize = 64 << 20

// 解析前先限制目录记录数，避免伪造条目计数导致大量分配。只读元数据，不解压正文。
func validOfficeArchive(data []byte, ext, declared string) bool {
	var required string
	switch {
	case ext == ".docx" && declared == docx:
		required = "word/document.xml"
	case ext == ".xlsx" && declared == xlsx:
		required = "xl/workbook.xml"
	default:
		return false
	}
	const maxEntries = 2048
	if len(data) > maxOfficeSize || bytes.Count(data, []byte("PK\x01\x02")) > maxEntries {
		return false
	}
	z, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil || len(z.File) > maxEntries {
		return false
	}
	var types, main bool
	for _, f := range z.File {
		if !f.Mode().IsRegular() {
			continue
		}
		switch f.Name {
		case "[Content_Types].xml":
			types = true
		case required:
			main = true
		}
	}
	return types && main
}

// 普通文件只嗅探开头，办公文档需读到末尾以校验目录。
func (s service) inspect(ctx context.Context, ref storage.Ref, f record) error {
	if s.provider == nil {
		return apperr.ServiceUnavailable("对象存储未配置", nil)
	}
	r, err := s.provider.Get(ctx, ref)
	if errors.Is(err, storage.ErrNotFound) {
		return system.Invalid("上传对象不存在")
	}
	if err != nil {
		return err
	}
	defer r.Close()
	office := f.MIMEType == docx || f.MIMEType == xlsx
	size := 512
	if office {
		if f.ExpectedSize <= 0 || f.ExpectedSize > maxOfficeSize {
			return system.Invalid("办公文档大小无效")
		}
		size = int(f.ExpectedSize) + 1
	}
	data := make([]byte, size)
	n, err := io.ReadFull(r, data)
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return err
	}
	if office && int64(n) != f.ExpectedSize {
		return system.Invalid("办公文档大小不匹配")
	}
	data = data[:n]
	t := sniff(data, safeExt(f.OriginalName), f.MIMEType)
	if n == 0 || t == "" || t != f.MIMEType || !s.allowed(t) {
		return system.Invalid("文件内容与允许的类型不符")
	}
	if f.ChecksumSHA256 != "" {
		h := sha256.New()
		h.Write(data)
		count, err := io.Copy(h, io.LimitReader(r, f.ExpectedSize-int64(n)+1))
		if err != nil {
			return err
		}
		if count+int64(n) != f.ExpectedSize || hex.EncodeToString(h.Sum(nil)) != f.ChecksumSHA256 {
			return system.Invalid("文件摘要不匹配")
		}
	}
	return nil
}
