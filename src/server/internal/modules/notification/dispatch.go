package notification

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
)

// DispatchInput 描述管理员选择的接收范围及通知内容。
type DispatchInput struct {
	TargetType      string          `json:"targetType" required:"true"`
	UserIDs         []string        `json:"userIds,omitempty"`
	RoleIDs         []string        `json:"roleIds,omitempty"`
	DeptIDs         []string        `json:"deptIds,omitempty"`
	IncludeSubDepts *bool           `json:"includeSubDepts,omitempty"`
	Category        string          `json:"category" required:"true"`
	Priority        string          `json:"priority,omitempty"`
	Title           string          `json:"title" required:"true"`
	Content         string          `json:"content,omitempty"`
	BizType         string          `json:"bizType,omitempty"`
	BizID           string          `json:"bizId,omitempty"`
	ActionURL       string          `json:"actionUrl,omitempty"`
	Meta            json.RawMessage `json:"meta,omitempty"`
	DueAt           *time.Time      `json:"dueAt,omitempty"`
	RemindAt        *time.Time      `json:"remindAt,omitempty"`
	DedupKey        string          `json:"dedupKey,omitempty"`
}

// DispatchResult 分别返回实际新增数量与去重前的有效收件人数。
type DispatchResult struct {
	SentCount      int `json:"sentCount"`
	RecipientCount int `json:"recipientCount"`
}

func recipients(tx *gorm.DB, in DispatchInput) ([]uint64, error) {
	q := system.Table(tx, "sys_users").Where("status=1")
	switch in.TargetType {
	case "users":
		return system.IDs(in.UserIDs)
	case "roles":
		roles, err := system.IDs(in.RoleIDs)
		if err != nil {
			return nil, err
		}
		active := system.Table(tx, "sys_roles").Select("id").Where("status=1 AND id IN ?", roles)
		members := system.Table(tx, "sys_user_roles").Select("user_id").Where("role_id IN (?)", active)
		q = q.Where("id IN (?)", members)
	case "departments":
		depts, err := system.IDs(in.DeptIDs)
		if err != nil {
			return nil, err
		}
		if in.IncludeSubDepts != nil && !*in.IncludeSubDepts {
			q = q.Where("dept_id IN ?", depts)
		} else {
			// 按完整 '/' 路径段匹配物化路径 ancestors，避免部门 10 误选部门 110。
			parts := make([]string, len(depts))
			for i, id := range depts {
				parts[i] = strconv.FormatUint(id, 10)
			}
			sub := system.Table(tx, "sys_departments").Select("id").Where("(id IN ? OR string_to_array(ancestors, '/') && string_to_array(?, '/'))", depts, strings.Join(parts, "/"))
			q = q.Where("dept_id IN (?)", sub)
		}
	case "all_tenant":
	default:
		return nil, system.Invalid("发送范围无效")
	}
	var users []uint64
	err := q.Order("id").Limit(maxRecipients+1).Pluck("id", &users).Error
	return users, err
}

func (s service) dispatch(ctx context.Context, in DispatchInput) (out DispatchResult, err error) {
	p, err := principal(ctx)
	if err != nil {
		return out, err
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		users, e := recipients(tx, in)
		if e != nil {
			return e
		}
		var meta any
		if in.Meta != nil {
			meta = in.Meta
		}
		items, e := Send(tx.Statement.Context, tx, s.IDs, SendInput{
			UserIDs: users, SenderUserID: &p.UserID, Category: in.Category, Priority: in.Priority,
			Title: in.Title, Content: in.Content, BizType: in.BizType, BizID: in.BizID,
			ActionURL: in.ActionURL, Meta: meta, DueAt: in.DueAt, RemindAt: in.RemindAt, DedupKey: in.DedupKey,
		})
		out = DispatchResult{SentCount: len(items), RecipientCount: len(users)}
		return e
	})
	return
}
