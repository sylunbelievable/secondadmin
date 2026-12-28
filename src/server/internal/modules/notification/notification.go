// Package notification 管理租户收件箱、待办和事务通知事件。
package notification

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
)

// 通知类型、优先级、待办状态及租户事件主题。
const (
	CategorySystem        = "system"
	CategoryAlert         = "alert"
	CategoryTodo          = "todo"
	CategoryCountdownTodo = "countdown_todo"
	PriorityLow           = "low"
	PriorityNormal        = "normal"
	PriorityHigh          = "high"
	PriorityUrgent        = "urgent"
	TodoNone              = "none"
	TodoPending           = "pending"
	TodoDone              = "done"
	TodoDismissed         = "dismissed"
	EventSubjectPrefix    = "events.notify."
	maxRecipients         = 5000
	maxActionURLBytes     = 512
	maxMetaBytes          = 16 << 10 // 16 KiB 单条通知元数据上限
	maxBatchPayloadBytes  = 8 << 20  // 8 MiB 单次批量扇出聚合载荷上限
)

// SentRef 表示实际插入的通知主键与收件人，避免批量写入 RETURNING * 重复回传大载荷。
type SentRef struct {
	ID     uint64
	UserID uint64
}

// NotificationItem 表示个人收件箱的一条记录。
type NotificationItem struct {
	ID           uint64          `json:"id,string"`
	TenantID     uint64          `json:"tenantId,string"`
	UserID       uint64          `json:"userId,string"`
	SenderUserID *uint64         `json:"senderUserId,string"`
	Category     string          `json:"category"`
	Priority     string          `json:"priority"`
	Title        string          `json:"title"`
	Content      string          `json:"content"`
	BizType      string          `json:"bizType"`
	BizID        string          `json:"bizId"`
	ActionURL    string          `json:"actionUrl"`
	Meta         json.RawMessage `json:"meta" gorm:"type:jsonb"`
	IsRead       bool            `json:"isRead"`
	ReadAt       *time.Time      `json:"readAt"`
	TodoStatus   string          `json:"todoStatus"`
	DueAt        *time.Time      `json:"dueAt"`
	RemindAt     *time.Time      `json:"remindAt"`
	CompletedAt  *time.Time      `json:"completedAt"`
	ArchivedAt   *time.Time      `json:"archivedAt"`
	CreatedAt    time.Time       `json:"createdAt"`
	UpdatedAt    time.Time       `json:"updatedAt"`
}

// Summary 汇总当前可见且未归档的通知。
type Summary struct {
	UnreadCount      int64 `json:"unreadCount"`
	PendingTodoCount int64 `json:"pendingTodoCount"`
	UrgentCount      int64 `json:"urgentCount"`
	OverdueCount     int64 `json:"overdueCount"`
	DueSoonCount     int64 `json:"dueSoonCount"`
	BadgeCount       int64 `json:"badgeCount"`
}

// SendInput 由业务事务提供收件人和通知内容。
type SendInput struct {
	UserIDs                                                                 []uint64
	SenderUserID                                                            *uint64
	Category, Priority, Title, Content, BizType, BizID, ActionURL, DedupKey string
	Meta                                                                    any
	DueAt, RemindAt                                                         *time.Time
}

type event struct {
	Type            string     `json:"type"`
	TenantID        uint64     `json:"tenantId,string"`
	UserIDs         []uint64   `json:"userIds"`
	NotificationIDs []uint64   `json:"notificationIds"`
	Category        string     `json:"category"`
	Priority        string     `json:"priority"`
	Title           string     `json:"title"`
	DueAt           *time.Time `json:"dueAt"`
	RemindAt        *time.Time `json:"remindAt"`
}

func validCategory(c string) bool {
	return c == CategorySystem || c == CategoryAlert || c == CategoryTodo || c == CategoryCountdownTodo
}
func validPriority(p string) bool {
	return p == PriorityLow || p == PriorityNormal || p == PriorityHigh || p == PriorityUrgent
}

func (in *SendInput) normalize() (string, error) {
	in.Title = strings.TrimSpace(in.Title)
	in.BizType = strings.TrimSpace(in.BizType)
	in.BizID = strings.TrimSpace(in.BizID)
	in.DedupKey = strings.TrimSpace(in.DedupKey)
	if in.Priority == "" {
		in.Priority = PriorityNormal
	}
	if !validCategory(in.Category) || !validPriority(in.Priority) {
		return "", system.Invalid("通知类别或优先级无效")
	}
	if in.Category == CategoryCountdownTodo && in.DueAt == nil {
		return "", system.Invalid("倒计时待办必须提供截止时间")
	}
	if in.Title == "" || utf8.RuneCountInString(in.Title) > 200 || utf8.RuneCountInString(in.Content) > 4000 || utf8.RuneCountInString(in.BizType) > 64 || utf8.RuneCountInString(in.BizID) > 128 || utf8.RuneCountInString(in.DedupKey) > 128 {
		return "", system.Invalid("标题为空或通知字段超长")
	}
	if len(in.ActionURL) > maxActionURLBytes {
		return "", system.Invalid("跳转路径过长")
	}
	// 浏览器会将反斜杠视作路径分隔符，并可能忽略制表符。
	if u := in.ActionURL; u != "" && (!strings.HasPrefix(u, "/") || strings.HasPrefix(u, "//") || strings.ContainsAny(u, "\\\r\n\t")) {
		return "", system.Invalid("仅允许站内路径")
	}
	if in.Meta == nil {
		return "{}", nil
	}
	raw, err := json.Marshal(in.Meta)
	if err != nil || len(raw) == 0 || raw[0] != '{' {
		return "", system.Invalid("通知元数据必须是 JSON 对象")
	}
	if len(raw) > maxMetaBytes {
		return "", system.Invalid("通知元数据超过 16 KiB 上限")
	}
	return string(raw), nil
}

// Send 在调用方租户事务中写入通知和单条发件箱事件，失败时调用方必须回滚。
func Send(ctx context.Context, tx *gorm.DB, ids *idgen.Generator, in SendInput) ([]SentRef, error) {
	tid, ok := db.TenantFromContext(ctx)
	if !ok {
		return nil, db.ErrTenantRequired
	}
	if bound, _ := db.TenantFromContext(tx.Statement.Context); bound != tid {
		return nil, db.ErrTenantMismatch
	}
	if _, ok := tx.Statement.ConnPool.(gorm.TxCommitter); !ok {
		return nil, system.Invalid("发送通知需要租户事务")
	}
	meta, err := in.normalize()
	if err != nil {
		return nil, err
	}
	users := slices.Clone(in.UserIDs)
	slices.Sort(users)
	users = slices.Compact(users)
	if len(users) == 0 || len(users) > maxRecipients || users[0] == 0 || users[len(users)-1] > math.MaxInt64 {
		return nil, system.Invalid("收件人无效或超过上限")
	}
	// 限制单次批量扇出的总字节规模，避免高扇出叠加长正文/元数据放大数据库和进程内存。
	perRowBytes := len(in.Title) + len(in.Content) + len(in.BizType) + len(in.BizID) + len(in.ActionURL) + len(meta)
	if int64(len(users))*int64(perRowBytes) > maxBatchPayloadBytes {
		return nil, system.Invalid("批量通知总载荷超过上限，请缩小受众范围或精简内容")
	}
	if err = system.Verify(system.Table(tx, "sys_users").Where("tenant_id=? AND status=1", tid), users); err != nil {
		return nil, err
	}
	status := TodoNone
	if in.Category == CategoryTodo || in.Category == CategoryCountdownTodo {
		status = TodoPending
	}
	// 仅批量传递编号，避免重复绑定正文或超出数据库参数数量限制。
	type pair struct {
		ID     uint64 `json:"id"`
		UserID uint64 `json:"user_id"`
	}
	pairs := make([]pair, len(users))
	for i, uid := range users {
		id, e := ids.NextID()
		if e != nil {
			return nil, e
		}
		pairs[i] = pair{id, uid}
	}
	batch, err := json.Marshal(pairs)
	if err != nil {
		return nil, err
	}
	var items []SentRef
	err = tx.Raw(`INSERT INTO sys_notifications(id,tenant_id,user_id,sender_user_id,category,priority,title,content,biz_type,biz_id,action_url,meta,dedup_key,todo_status,due_at,remind_at)
SELECT id,?,user_id,?,?,?,?,?,?,?,?,?::jsonb,NULLIF(?,''),?,?,?
FROM jsonb_to_recordset(?::jsonb) AS recipients(id bigint,user_id bigint)
ON CONFLICT (tenant_id,user_id,dedup_key) WHERE dedup_key IS NOT NULL DO NOTHING RETURNING id, user_id`, tid, in.SenderUserID, in.Category, in.Priority, in.Title, in.Content, in.BizType, in.BizID, in.ActionURL, meta, in.DedupKey, status, in.DueAt, in.RemindAt, string(batch)).Scan(&items).Error
	if err != nil || len(items) == 0 {
		return items, err
	}
	// 只通知实际插入的用户，按相同下标关联用户与通知编号。
	ev := event{Type: "notification.created", TenantID: tid, Category: in.Category, Priority: in.Priority, Title: in.Title, DueAt: in.DueAt, RemindAt: in.RemindAt}
	for _, item := range items {
		ev.UserIDs = append(ev.UserIDs, item.UserID)
		ev.NotificationIDs = append(ev.NotificationIDs, item.ID)
	}
	payload, err := json.Marshal(ev)
	if err != nil {
		return nil, err
	}
	eid, err := queue.WriteOutbox(ctx, tx, queue.Envelope{TenantID: &tid, Subject: fmt.Sprintf("%s%d", EventSubjectPrefix, tid), Payload: payload})
	if err == nil && in.RemindAt != nil && in.RemindAt.After(time.Now()) {
		err = system.Changed(tx.Exec("UPDATE sys_outbox_events SET available_at=? WHERE tenant_id=? AND id=?", in.RemindAt, tid, eid))
	}
	return items, err
}
