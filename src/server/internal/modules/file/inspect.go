package file

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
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
		prefix := strings.ToLower(strings.TrimSpace(strings.TrimPrefix(string(b), "\ufeff")))
		if strings.HasPrefix(prefix, "<svg") || strings.HasPrefix(prefix, "<html") || strings.HasPrefix(prefix, "<script") {
			return ""
		}
		if declared == "text/csv" && ext == ".csv" || declared == "application/json" && ext == ".json" {
			return declared
		}
	case "application/zip":
		if declared == docx && ext == ".docx" || declared == xlsx && ext == ".xlsx" {
			return declared
		}
	}
	return detected
}

// inspect 嗅探前 512 字节并再次检查白名单；声明摘要时流式校验完整对象并限制读取上界。
func (s service) inspect(ctx context.Context, ref storage.Ref, f record) error {
	r, err := s.provider.Get(ctx, ref)
	if errors.Is(err, storage.ErrNotFound) {
		return system.Invalid("上传对象不存在")
	}
	if err != nil {
		return err
	}
	defer r.Close()
	var buf [512]byte
	n, err := io.ReadFull(r, buf[:])
	if err != nil && err != io.ErrUnexpectedEOF && err != io.EOF {
		return err
	}
	t := sniff(buf[:n], safeExt(f.OriginalName), f.MIMEType)
	if n == 0 || t == "" || t != f.MIMEType || !s.allowed(t) {
		return system.Invalid("文件内容与允许的类型不符")
	}
	if f.ChecksumSHA256 != "" {
		h := sha256.New()
		h.Write(buf[:n])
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
