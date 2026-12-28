package validate

import (
	"fmt"
	"net"
	"net/mail"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

// Validator 按字段路径收集错误，零值可直接使用。
type Validator struct{ fields map[string][]string }

// New 创建参数校验器。
func New() *Validator { return &Validator{} }

// Add 追加字段错误，保留同一字段的消息顺序。
func (v *Validator) Add(field, msg string) *Validator {
	if v.fields == nil {
		v.fields = make(map[string][]string)
	}
	v.fields[field] = append(v.fields[field], msg)
	return v
}

// When 条件成立时追加错误，可传入自定义提示。
func (v *Validator) When(cond bool, field, msg string, custom ...string) *Validator {
	if !cond {
		return v
	}
	if len(custom) > 0 && custom[0] != "" {
		msg = custom[0]
	}
	return v.Add(field, msg)
}

// Required 拒绝空白值。
func (v *Validator) Required(f, s string, m ...string) *Validator {
	return v.When(strings.TrimSpace(s) == "", f, "不能为空", m...)
}

// MinRunes 按字符数检查最短长度。
func (v *Validator) MinRunes(f, s string, n int, m ...string) *Validator {
	return v.When(utf8.RuneCountInString(s) < n, f, fmt.Sprintf("至少需要 %d 个字符", n), m...)
}

// MaxRunes 按字符数检查最长长度。
func (v *Validator) MaxRunes(f, s string, n int, m ...string) *Validator {
	return v.When(utf8.RuneCountInString(s) > n, f, fmt.Sprintf("最多允许 %d 个字符", n), m...)
}

// RangeInt 检查整数是否落在闭区间。
func (v *Validator) RangeInt(f string, x, min, max int64, m ...string) *Validator {
	return v.When(x < min || x > max, f, fmt.Sprintf("必须在 %d 到 %d 之间", min, max), m...)
}

var (
	label = regexp.MustCompile("(?i)^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$")
	phone = regexp.MustCompile("^[+]?[0-9]+(-[0-9]+)*$")
	code  = regexp.MustCompile("^[a-z0-9][a-z0-9_.:-]{0,63}$")
)

func validDomain(s string) bool {
	if len(s) > 253 {
		return false
	}
	for part := range strings.SplitSeq(s, ".") {
		if !label.MatchString(part) {
			return false
		}
	}
	return true
}

// Email 允许留空，仅接受带完整域名的纯邮箱地址。
func (v *Validator) Email(f, s string, m ...string) *Validator {
	if s == "" {
		return v
	}
	a, err := mail.ParseAddress(s)
	domain := s[strings.LastIndexByte(s, '@')+1:]
	return v.When(err != nil || a.Name != "" || a.Address != s || !strings.Contains(domain, ".") || !validDomain(domain), f, "邮箱格式不正确", m...)
}

// Phone 允许留空，支持国际区号与分段号码。
func (v *Validator) Phone(f, s string, m ...string) *Validator {
	digits := strings.NewReplacer("-", "", "+", "").Replace(s)
	return v.When(s != "" && (len(s) > 20 || len(digits) < 7 || !phone.MatchString(s)), f, "电话号码格式不正确", m...)
}

// Code 检查小写标识符。
func (v *Validator) Code(f, s string, m ...string) *Validator {
	return v.When(!code.MatchString(s), f, "编码格式不正确", m...)
}

// Path 检查不含查询串、片段和空白的路径。
func (v *Validator) Path(f, s string, m ...string) *Validator {
	return v.When(!strings.HasPrefix(s, "/") || strings.ContainsAny(s, "?#") || strings.ContainsFunc(s, unicode.IsSpace), f, "路径格式不正确", m...)
}

func validURL(s string, secure bool) bool {
	u, err := url.Parse(s)
	return err == nil && (u.Scheme == "https" || (!secure && u.Scheme == "http")) && !strings.ContainsFunc(s, unicode.IsSpace) && (net.ParseIP(u.Hostname()) != nil || validDomain(u.Hostname()))
}

// HTTPSURL 仅接受 HTTPS 地址。
func (v *Validator) HTTPSURL(f, s string, m ...string) *Validator {
	return v.When(!validURL(s, true), f, "请输入有效的 HTTPS 地址", m...)
}

// URL 接受 HTTP 或 HTTPS 地址。
func (v *Validator) URL(f, s string, m ...string) *Validator {
	return v.When(!validURL(s, false), f, "网址格式不正确", m...)
}

// OneOf 检查枚举值是否在允许范围内。
func OneOf[T comparable](v *Validator, f string, x T, allowed ...T) *Validator {
	return v.When(!slices.Contains(allowed, x), f, "不支持该选项")
}

// Password 按字节检查密码，避免超出 bcrypt 的输入上限。
func (v *Validator) Password(f, s string, m ...string) *Validator {
	return v.When(len(s) < 12 || len(s) > 72 || !utf8.ValidString(s), f, "密码必须为有效的 UTF-8 且长度为 12 到 72 字节", m...)
}

// HasErrors 判断是否存在字段错误。
func (v *Validator) HasErrors() bool { return len(v.fields) > 0 }

// Err 返回独立快照，防止后续校验污染已返回的错误。
func (v *Validator) Err() error {
	if !v.HasErrors() {
		return nil
	}
	fields := make(map[string][]string, len(v.fields))
	for k, msgs := range v.fields {
		fields[k] = slices.Clone(msgs)
	}
	return apperr.BadRequest("VALIDATION_ERROR", "请求参数校验失败", map[string]any{"fields": fields})
}
