package tenant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/authz"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/logger"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

// EventTenantInitialized 通知消费者初始化新租户。
const EventTenantInitialized = "events.tenant.initialized"

// SessionRevoker 在停用提交后清除该租户所有会话。
type SessionRevoker interface {
	RevokeTenantSessions(context.Context, uint64) error
}

// Service 只提供平台租户目录操作。
type Service struct {
	db       *db.DB
	ids      *idgen.Generator
	sessions SessionRevoker
}

// NewService 注入主库、主键生成器和会话撤销服务。
func NewService(d *db.DB, ids *idgen.Generator, sessions SessionRevoker) *Service {
	return &Service{d, ids, sessions}
}

// Tenant 返回租户配置和当前策略版本。
type Tenant struct {
	ID            uint64         `json:"id,string"`
	Code          string         `json:"code"`
	Name          string         `json:"name"`
	Status        int            `json:"status"`
	Plan          string         `json:"plan"`
	Quota         map[string]any `json:"quota" gorm:"serializer:json;type:jsonb"`
	ExpiresAt     *time.Time     `json:"expiresAt"`
	PolicyVersion int64          `json:"policyVersion"`
	CreatedAt     time.Time      `json:"createdAt"`
	UpdatedAt     time.Time      `json:"updatedAt"`
}
type tenantListInput struct {
	Page     int    `query:"page"`
	PageSize int    `query:"pageSize"`
	Keyword  string `query:"keyword"`
	Status   *int   `query:"status"`
}
type tenantPage struct {
	Items    []Tenant `json:"items"`
	Total    int64    `json:"total"`
	Page     int      `json:"page"`
	PageSize int      `json:"pageSize"`
}
type tenantID struct {
	ID uint64 `path:"id" json:"id,string"`
}
type createTenantInput struct {
	AdminUsername    string         `json:"adminUsername,omitempty"`
	AdminPassword    string         `json:"adminPassword,omitempty"`
	AdminDisplayName string         `json:"adminDisplayName,omitempty"`
	Code             string         `json:"code" required:"true"`
	Name             string         `json:"name" required:"true"`
	Plan             string         `json:"plan"`
	Quota            map[string]any `json:"quota"`
	ExpiresAt        *time.Time     `json:"expiresAt"`
}
type patchTenantInput struct {
	ID        uint64         `path:"id" json:"id,string"`
	Name      *string        `json:"name"`
	Status    *int           `json:"status"`
	Plan      *string        `json:"plan"`
	Quota     map[string]any `json:"quota"`
	ExpiresAt expiry         `json:"expiresAt"`
}
type expiry string

// UnmarshalJSON 区分未传入到期时间和显式清空到期时间。
func (e *expiry) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		*e = "null"
		return nil
	}
	var t time.Time
	if err := json.Unmarshal(raw, &t); err != nil {
		return err
	}
	*e = expiry(t.Format(time.RFC3339Nano))
	return nil
}

func (s *Service) list(ctx context.Context, in tenantListInput) (tenantPage, error) {
	if in.Page == 0 {
		in.Page = 1
	}
	if in.PageSize == 0 {
		in.PageSize = 20
	}
	out := tenantPage{Page: in.Page, PageSize: in.PageSize, Items: []Tenant{}}
	if in.Page < 1 || in.Page > 1e9 || in.PageSize < 1 || in.PageSize > 100 {
		return out, apperr.BadRequest("", "invalid pagination")
	}
	q := s.db.WithPrimary(ctx).Table("sys_tenants")
	if kw := strings.TrimSpace(in.Keyword); kw != "" {
		q = q.Where("(name ILIKE ? OR code ILIKE ?)", "%"+kw+"%", "%"+kw+"%")
	}
	if in.Status != nil {
		q = q.Where("status=?", *in.Status)
	}
	if err := q.Count(&out.Total).Error; err != nil {
		return out, err
	}
	err := q.Order("id DESC").Offset((in.Page - 1) * in.PageSize).Limit(in.PageSize).Find(&out.Items).Error
	return out, err
}

func fetch(tx *gorm.DB, id uint64) (Tenant, error) {
	var t Tenant
	err := tx.Table("sys_tenants").Where("id=?", id).Take(&t).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		err = apperr.NotFound("")
	}
	return t, err
}

func (s *Service) detail(ctx context.Context, in tenantID) (Tenant, error) {
	return fetch(s.db.WithPrimary(ctx), in.ID)
}

// 业务行、事件和平台审计共享同一事务，任何一项失败均回滚。
func (s *Service) record(ctx context.Context, tx *gorm.DB, t Tenant, action, subject string) error {
	p, ok := auth.PrincipalFromContext(ctx)
	if !ok || !p.IsPlatformAdmin || p.IsImpersonation {
		return apperr.Forbidden("")
	}
	if subject != "" {
		var event any = struct {
			TenantID uint64 `json:"tenantId,string"`
			Code     string `json:"code"`
		}{t.ID, t.Code}
		if subject == authz.EventAuthzChanged {
			event = authz.AuthzChangedEvent{TenantID: t.ID, PolicyVersion: t.PolicyVersion, Reason: "tenant_status"}
		}
		payload, err := json.Marshal(event)
		if err != nil {
			return err
		}
		if _, err = queue.WriteOutbox(ctx, tx, queue.Envelope{TenantID: &t.ID, Subject: subject, Payload: payload}); err != nil {
			return err
		}
	}
	detail, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO sys_platform_audit_logs(id,actor_id,action,target_tenant_id,request_id,client_ip,detail)
VALUES(?,?,?,?,?,?,?::jsonb)`, s.ids.Next(), p.UserID, action, t.ID, logger.RequestIDFromContext(ctx), middleware.ClientIPFromContext(ctx), string(detail)).Error
}

func (s *Service) create(ctx context.Context, in createTenantInput) (Tenant, error) {
	t := Tenant{ID: s.ids.Next(), Code: strings.ToLower(strings.TrimSpace(in.Code)), Name: strings.TrimSpace(in.Name), Plan: strings.TrimSpace(in.Plan), Quota: in.Quota, ExpiresAt: in.ExpiresAt, Status: 1, PolicyVersion: 1}
	if t.Name == "" || t.Code == "" {
		return Tenant{}, apperr.BadRequest("", "invalid tenant")
	}
	if t.Plan == "" {
		t.Plan = "standard"
	}
	if t.Quota == nil {
		t.Quota = map[string]any{}
	}
	hash, err := in.adminHash()
	if err != nil {
		return Tenant{}, err
	}
	err = s.db.WithTx(db.WithSystemBypass(ctx, "tenant_create"), func(tx *gorm.DB) error {
		if err := tx.Table("sys_tenants").Create(&t).Error; err != nil {
			if errors.Is(err, gorm.ErrDuplicatedKey) {
				return apperr.Conflict("", "tenant already exists")
			}
			return err
		}
		roleID, err := EnsureDefaultTenantRole(ctx, tx, s.ids, t.ID)
		if err != nil {
			return err
		}
		if hash != nil {
			uid := s.ids.Next()
			if err := tx.Exec("INSERT INTO sys_users(id,tenant_id,username,display_name,password_hash,status) VALUES(?,?,?,?,?,1)", uid, t.ID, in.AdminUsername, in.AdminDisplayName, string(hash)).Error; err != nil {
				return err
			}
			if err := tx.Exec("INSERT INTO sys_user_roles(tenant_id,user_id,role_id) VALUES(?,?,?)", t.ID, uid, roleID).Error; err != nil {
				return err
			}
		}
		// 审计仅序列化租户资料，不包含管理员凭证。
		return s.record(ctx, tx, t, "tenant.create", EventTenantInitialized)
	})
	return t, err
}

func (s *Service) patch(ctx context.Context, in patchTenantInput) (Tenant, error) {
	var t Tenant
	err := s.db.WithTx(db.WithSystemBypass(ctx, "tenant_update"), func(tx *gorm.DB) error {
		// 锁定原版本，确保并发修改仅对实际状态切换递增版本。
		var err error
		t, err = fetch(tx.Clauses(clause.Locking{Strength: "UPDATE"}), in.ID)
		if err != nil {
			return err
		}
		if in.Name != nil {
			t.Name = strings.TrimSpace(*in.Name)
		}
		if in.Plan != nil {
			t.Plan = strings.TrimSpace(*in.Plan)
		}
		// 仅合并上限，数据库直接保留已用量，避免大整数经浮点数转换丢失精度。
		if in.Quota != nil {
			limits := make(map[string]any)
			for k, v := range in.Quota {
				if strings.HasPrefix(k, "max") && len(k) > 3 && k[3] >= 'A' && k[3] <= 'Z' {
					limits[k] = v
				}
			}
			raw, err := json.Marshal(limits)
			if err != nil {
				return err
			}
			if err = tx.Table("sys_tenants").Where("id=?", t.ID).UpdateColumn("quota", gorm.Expr("quota || ?::jsonb", string(raw))).Error; err != nil {
				return err
			}
			if t.Quota == nil {
				t.Quota = map[string]any{}
			}
			for k, v := range limits {
				t.Quota[k] = v
			}
		}
		if in.ExpiresAt == "null" {
			t.ExpiresAt = nil
		} else if in.ExpiresAt != "" {
			v, err := time.Parse(time.RFC3339Nano, string(in.ExpiresAt))
			if err != nil {
				return apperr.BadRequest("", "invalid expiry")
			}
			t.ExpiresAt = &v
		}
		subject := ""
		if in.Status != nil && *in.Status != t.Status {
			t.Status = *in.Status
			t.PolicyVersion++
			subject = authz.EventAuthzChanged
		}
		if t.Name == "" || t.Plan == "" || t.Status != 1 && t.Status != 2 {
			return apperr.BadRequest("", "invalid tenant")
		}
		if err := tx.Table("sys_tenants").Where("id=?", t.ID).Select("Name", "Status", "Plan", "ExpiresAt", "PolicyVersion", "UpdatedAt").Updates(&t).Error; err != nil {
			return err
		}
		if subject != "" && t.Status != 1 {
			if err := tx.Table("sys_tenants").Where("id=?", t.ID).UpdateColumn("session_version", gorm.Expr("session_version + 1")).Error; err != nil {
				return err
			}
		}
		return s.record(ctx, tx, t, "tenant.update", subject)
	})
	// 提交后再清理 Redis，允许对已停用的租户重试清理。
	if err == nil && t.Status == 2 {
		err = s.sessions.RevokeTenantSessions(ctx, t.ID)
	}
	return t, err
}

// RegisterRoutes 将租户目录全部限制在平台权限域。
func (s *Service) RegisterRoutes(r *httpapi.Registry) error {
	op := func(id, method, suffix string) httpapi.Operation {
		return httpapi.Operation{ID: id, Method: method, Path: "/api/v1/platform/tenants" + suffix, Access: httpapi.AccessPlatformAdmin, Tags: []string{"tenant"}}
	}
	return errors.Join(
		httpapi.Handle(r, op("listTenantUsers", "GET", "/{id}/users"), s.listTenantUsers),
		httpapi.Handle(r, op("listTenants", "GET", ""), s.list),
		httpapi.Handle(r, op("createTenant", "POST", ""), s.create),
		httpapi.Handle(r, op("getTenant", "GET", "/{id}"), s.detail),
		httpapi.Handle(r, op("updateTenant", "PATCH", "/{id}"), s.patch),
	)
}
