package auth

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/validate"
)

// Avatar 保存头像配置，空对象表示恢复默认头像。
type Avatar struct {
	Type    string `json:"type,omitempty"`
	FileID  string `json:"fileId,omitempty"`
	Icon    string `json:"icon,omitempty"`
	Text    string `json:"text,omitempty"`
	Color   string `json:"color,omitempty"`
	BgColor string `json:"bgColor,omitempty"`
}

// AllowedAvatarIcons 返回独立的图标白名单，调用方修改不影响校验。
func AllowedAvatarIcons() []string {
	return []string{
		"UserOutlined", "SmileOutlined", "RocketOutlined", "CrownOutlined", "StarOutlined", "FireOutlined",
		"ThunderboltOutlined", "RobotOutlined", "CoffeeOutlined", "HeartOutlined", "SafetyOutlined", "TeamOutlined",
		"CustomerServiceOutlined", "PhoneOutlined", "BulbOutlined", "CompassOutlined", "ExperimentOutlined", "GiftOutlined",
		"GlobalOutlined", "HomeOutlined", "LaptopOutlined", "LikeOutlined", "TrophyOutlined", "SettingOutlined",
	}
}

var avatarColor = regexp.MustCompile("^#[0-9A-Fa-f]{6}$")

// ValidateAvatar 校验所选模式，清除无关字段并统一颜色格式。
func ValidateAvatar(a Avatar, allowImage bool) (Avatar, error) {
	v := validate.New()
	switch a.Type {
	case "":
		return Avatar{}, v.When(a != (Avatar{}), "avatar.type", "请选择头像类型").Err()
	case "image":
		id, err := strconv.ParseUint(a.FileID, 10, 64)
		v.When(!allowImage, "avatar.type", "平台管理员不能使用图片头像").When(err != nil || id == 0, "avatar.fileId", "文件编号无效")
		return Avatar{Type: a.Type, FileID: strconv.FormatUint(id, 10)}, v.Err()
	case "icon":
		validate.OneOf(v, "avatar.icon", a.Icon, AllowedAvatarIcons()...)
		a.Text = ""
	case "text":
		hasControl := strings.ContainsFunc(a.Text, unicode.IsControl)
		a.Text = strings.TrimSpace(a.Text)
		v.Required("avatar.text", a.Text).MaxRunes("avatar.text", a.Text, 2).When(hasControl || strings.ContainsFunc(a.Text, func(r rune) bool { return !unicode.IsPrint(r) }), "avatar.text", "请输入可见字符")
		a.Icon = ""
	default:
		return Avatar{}, v.Add("avatar.type", "不支持的头像类型").Err()
	}
	v.When(a.Color != "" && !avatarColor.MatchString(a.Color), "avatar.color", "颜色格式应为 #RRGGBB").
		When(a.BgColor != "" && !avatarColor.MatchString(a.BgColor), "avatar.bgColor", "背景色格式应为 #RRGGBB")
	a.FileID = ""
	a.Color = strings.ToUpper(a.Color)
	a.BgColor = strings.ToUpper(a.BgColor)
	return a, v.Err()
}

// 写入和签名共用文件范围，仅允许对象所有者绑定与签名，排除已删除、未完成和非白名单格式的对象。
func avatarFile(tx *gorm.DB, tid, ownerID uint64, raw string, lock bool) (storage.Ref, error) {
	id, err := strconv.ParseUint(raw, 10, 63)
	if err != nil || id == 0 || tid == 0 || ownerID == 0 {
		return storage.Ref{}, gorm.ErrRecordNotFound
	}
	q := tx.Table("sys_files").Select("bucket,object_key,version_id").Where(
		"tenant_id=? AND id=? AND owner_id=? AND status='ready' AND deleted_at IS NULL AND mime_type IN ('image/png','image/jpeg','image/webp')",
		tid, id, ownerID,
	)
	if lock {
		q = q.Clauses(clause.Locking{Strength: "SHARE"})
	}
	var row struct{ Bucket, ObjectKey, VersionID string }
	err = q.Take(&row).Error
	return storage.Ref{Bucket: row.Bucket, Key: row.ObjectKey, VersionID: row.VersionID}, err
}

// ResolveAvatarURL 在租户事务内校验文件归属并获取短期签名，存储不可用或非本人文件时退回默认头像。
func ResolveAvatarURL(ctx context.Context, tx *gorm.DB, provider storage.Provider, tid, ownerID uint64, a Avatar) string {
	if a.Type != "image" || provider == nil || a.FileID == "" || tid == 0 || ownerID == 0 {
		return ""
	}
	ref, err := avatarFile(tx, tid, ownerID, a.FileID, false)
	if err != nil {
		return ""
	}
	signed, err := provider.PresignGet(ctx, ref, storage.PresignOptions{Expires: 15 * time.Minute})
	if err != nil {
		return ""
	}
	return signed.URL
}

// SetStorage 在注册路由前注入头像签名服务。
func (s *Service) SetStorage(p storage.Provider) { s.provider = p }

type profileInput struct {
	DisplayName *string `json:"displayName,omitempty"`
	Avatar      *Avatar `json:"avatar,omitempty"`
}

func (s *Service) updateProfile(ctx context.Context, in profileInput) (identity, error) {
	p, ok := PrincipalFromContext(ctx)
	if !ok || p.IsImpersonation || p.IsPlatformAdmin != (p.TenantID == 0) {
		return identity{}, apperr.Forbidden("当前会话不能修改个人资料")
	}
	changes := map[string]any{"updated_at": gorm.Expr("now()")}
	if in.DisplayName != nil {
		changes["display_name"] = *in.DisplayName
	}
	var avatar Avatar
	if in.Avatar != nil {
		a, err := ValidateAvatar(*in.Avatar, !p.IsPlatformAdmin)
		if err != nil {
			return identity{}, err
		}
		avatar = a
		data, err := json.Marshal(a)
		if err != nil {
			return identity{}, err
		}
		changes["avatar"] = string(data)
	}
	// 复用认证时的租户快照，只回读这次更新的账户字段，避免反向锁定租户行。
	out, ok := ctx.Value(identityKey{}).(identity)
	if !ok {
		return identity{}, apperr.Unauthorized("")
	}
	err := s.transaction(ctx, p.TenantID, func(tx *gorm.DB) error {
		if avatar.Type == "image" {
			_, err := avatarFile(tx, p.TenantID, p.UserID, avatar.FileID, true)
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return validate.New().Add("avatar.fileId", "请选择本人已就绪的 PNG、JPEG 或 WebP 图片").Err()
			}
			if err != nil {
				return err
			}
		}
		q := tx.Table("sys_platform_admins")
		if !p.IsPlatformAdmin {
			q = tx.Table("sys_users").Where("tenant_id=?", p.TenantID)
		}
		var updated struct {
			DisplayName string
			Avatar      Avatar `gorm:"serializer:json"`
		}
		res := q.Model(&updated).Clauses(clause.Returning{Columns: []clause.Column{{Name: "display_name"}, {Name: "avatar"}}}).Where("id=? AND status=1", p.UserID).Updates(changes)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return apperr.Unauthorized("")
		}
		out.DisplayName, out.Avatar = updated.DisplayName, updated.Avatar
		out.AvatarURL = ResolveAvatarURL(ctx, tx, s.provider, p.TenantID, p.UserID, out.Avatar)
		return nil
	})
	return out, err
}
