package notification

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

const basePath = "/api/v1/notifications"

// Register 注册个人收件箱及租户管理员发送操作。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{system.Store{DB: d, IDs: ids}}
	op := func(id, method, path string, access httpapi.AccessLevel) httpapi.Operation {
		return httpapi.Operation{ID: id, Method: method, Path: basePath + path, Access: access, Tags: []string{"notification"}}
	}
	all := op("notificationReadAll", "POST", "/read-all", httpapi.AccessAccount)
	all.Middleware = []httpapi.Middleware{optionalBody}
	return errors.Join(
		httpapi.HandleNoInput(r, op("notificationSummary", "GET", "/summary", httpapi.AccessAccount), s.summary),
		httpapi.Handle(r, op("notificationList", "GET", "", httpapi.AccessAccount), s.list),
		httpapi.Handle(r, op("notificationMarkRead", "POST", "/{id}/read", httpapi.AccessAccount), s.change("read")),
		httpapi.Handle(r, all, s.readAll),
		httpapi.Handle(r, op("notificationCompleteTodo", "POST", "/{id}/complete", httpapi.AccessAccount), s.change(TodoDone)),
		httpapi.Handle(r, op("notificationDismissTodo", "POST", "/{id}/dismiss", httpapi.AccessAccount), s.change(TodoDismissed)),
		httpapi.Handle(r, op("notificationArchive", "POST", "/{id}/archive", httpapi.AccessAccount), s.change("archive")),
		httpapi.Handle(r, op("notificationDispatch", "POST", "/dispatch", httpapi.AccessTenantAdmin), s.dispatch),
	)
}

// 仅全部已读允许省略请求体，保留统一解码器的未知字段校验。
func optionalBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength == 0 {
			r.Body = io.NopCloser(strings.NewReader("{}"))
		}
		next.ServeHTTP(w, r)
	})
}

func principal(ctx context.Context) (auth.Principal, error) {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || p.UserID == 0 {
		return p, apperr.Unauthorized("缺少有效用户")
	}
	if tid, ok := db.TenantFromContext(ctx); !ok || p.IsPlatformAdmin || tid != p.TenantID {
		return p, apperr.Forbidden("需要租户身份")
	}
	return p, nil
}

// 查询和变更共享收件人、提醒时间与归档边界，禁止按编号越权操作。
func (s service) inbox(ctx context.Context, archived bool, fn func(*gorm.DB) error) error {
	p, err := principal(ctx)
	if err != nil {
		return err
	}
	return s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		q := system.Table(tx, "sys_notifications").Where("user_id=? AND (remind_at IS NULL OR remind_at<=now())", p.UserID)
		if !archived {
			q = q.Where("archived_at IS NULL")
		}
		return fn(q)
	})
}

func (s service) summary(ctx context.Context) (out Summary, err error) {
	err = s.inbox(ctx, false, func(q *gorm.DB) error {
		return q.Where("(NOT is_read OR todo_status='pending')").Select(`
count(*) FILTER (WHERE NOT is_read) AS unread_count,
count(*) FILTER (WHERE todo_status='pending') AS pending_todo_count,
count(*) FILTER (WHERE priority='urgent') AS urgent_count,
count(*) FILTER (WHERE todo_status='pending' AND due_at<=now()) AS overdue_count,
count(*) FILTER (WHERE category='countdown_todo' AND todo_status='pending' AND due_at>now() AND due_at<=now()+interval '30 minutes') AS due_soon_count,
count(*) AS badge_count`).Scan(&out).Error
	})
	return
}

type filter struct {
	system.Pagination
	Category        string `query:"category"`
	Priority        string `query:"priority"`
	UnreadOnly      bool   `query:"unreadOnly"`
	TodoStatus      string `query:"todoStatus"`
	BizType         string `query:"bizType"`
	Keyword         string `query:"keyword"`
	IncludeArchived bool   `query:"includeArchived"`
}

func (s service) list(ctx context.Context, in filter) (out system.Page[NotificationItem], err error) {
	err = s.inbox(ctx, in.IncludeArchived, func(q *gorm.DB) error {
		if in.Category != "" && !validCategory(in.Category) || in.Priority != "" && !validPriority(in.Priority) {
			return system.Invalid("通知筛选条件无效")
		}
		switch in.TodoStatus {
		case "", TodoNone, TodoPending, TodoDone, TodoDismissed:
		default:
			return system.Invalid("待办状态无效")
		}
		if in.Category != "" {
			q = q.Where("category=?", in.Category)
		}
		if in.Priority != "" {
			q = q.Where("priority=?", in.Priority)
		}
		if in.UnreadOnly {
			q = q.Where("NOT is_read")
		}
		if in.TodoStatus != "" {
			q = q.Where("todo_status=?", in.TodoStatus)
		}
		if in.BizType != "" {
			q = q.Where("biz_type=?", in.BizType)
		}
		if in.Keyword != "" {
			like := "%" + in.Keyword + "%"
			q = q.Where("(title ILIKE ? OR content ILIKE ?)", like, like)
		}
		return system.List(q, in.Pagination, "created_at DESC,id DESC", &out)
	})
	return
}

type readFilter struct {
	Category string `json:"category,omitempty"`
}
type notificationChange struct {
	Affected int64 `json:"affected"`
}

func (s service) readAll(ctx context.Context, in readFilter) (out notificationChange, err error) {
	err = s.inbox(ctx, false, func(q *gorm.DB) error {
		if in.Category != "" {
			if !validCategory(in.Category) {
				return system.Invalid("通知类别无效")
			}
			q = q.Where("category=?", in.Category)
		}
		res := q.Where("NOT is_read").Updates(map[string]any{"is_read": true, "read_at": gorm.Expr("now()"), "updated_at": gorm.Expr("now()")})
		out.Affected = res.RowsAffected
		return res.Error
	})
	return
}

func (s service) change(action string) func(context.Context, system.Key) (notificationChange, error) {
	return func(ctx context.Context, in system.Key) (out notificationChange, err error) {
		err = s.inbox(ctx, false, func(q *gorm.DB) error {
			now := gorm.Expr("now()")
			changes := map[string]any{"updated_at": now}
			if action == "archive" {
				changes["archived_at"] = now
			} else {
				changes["is_read"] = true
				changes["read_at"] = gorm.Expr("coalesce(read_at,now())")
				if action == TodoDone || action == TodoDismissed {
					q = q.Where("todo_status='pending'")
					changes["todo_status"] = action
					if action == TodoDone {
						changes["completed_at"] = now
					}
				}
			}
			res := q.Where("id=?", in.ID).Updates(changes)
			out.Affected = res.RowsAffected
			return system.Changed(res)
		})
		return
	}
}
