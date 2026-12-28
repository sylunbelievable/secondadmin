package cron

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/job"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct {
	system.Store
	scope string
	cat   *Catalog
}

// Register 按工作区绑定独立的权限、路径和处理器目录。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator, cat *Catalog) error {
	if cat == nil {
		cat = DefaultCatalog()
	}
	store := system.Store{DB: d, IDs: ids}
	return errors.Join(
		(service{store, tenant, cat}).register(r, "cronTenant", "/api/v1/cron-jobs", "cron", httpapi.AccessTenantAdmin),
		(service{store, platform, cat}).register(r, "platformCron", "/api/v1/platform/cron-jobs", "platform-cron", httpapi.AccessPlatformAdmin))
}

func (s service) register(r *httpapi.Registry, prefix, path, tag string, access httpapi.AccessLevel) error {
	op := func(id, method, suffix string) httpapi.Operation {
		return httpapi.Operation{ID: prefix + id, Method: method, Path: path + suffix, Access: access, Tags: []string{tag}}
	}
	return errors.Join(
		httpapi.Handle(r, op("Handlers", "GET", "/handlers"), func(context.Context, struct{}) ([]HandlerSpec, error) { return s.cat.list(s.scope), nil }),
		httpapi.Handle(r, op("List", "GET", ""), s.list),
		httpapi.Handle(r, op("Create", "POST", ""), s.create),
		httpapi.Handle(r, op("Patch", "PATCH", "/{id}"), s.patch),
		httpapi.HandleNoOutput(r, op("Remove", "DELETE", "/{id}"), s.remove),
		httpapi.Handle(r, op("RunNow", "POST", "/{id}/run"), s.run))
}

func (s service) transaction(ctx context.Context, fn func(*gorm.DB, uint64) error) error {
	if s.scope == tenant {
		return s.Tenant(ctx, fn)
	}
	return system.MapError(platformTx(ctx, s.DB, func(tx *gorm.DB) error { return fn(tx, 0) }))
}

// 即使数据库角色能绕过行级安全，仍按工作区限制读写。
func scoped(tx *gorm.DB, tid uint64) *gorm.DB {
	if tid == 0 {
		return tx.Table(table).Where("scope='platform' AND tenant_id IS NULL")
	}
	return tx.Table(table).Where("scope='tenant' AND tenant_id=?", tid)
}

type filter struct {
	system.Pagination
	Kind    string `query:"kind"`
	Keyword string `query:"keyword"`
	Enabled *bool  `query:"enabled"`
}

func (s service) list(ctx context.Context, in filter) (out system.Page[CronJobItem], err error) {
	err = s.transaction(ctx, func(tx *gorm.DB, tid uint64) error {
		q := scoped(tx, tid)
		if in.Kind != "" {
			q = q.Where("kind=?", in.Kind)
		}
		if in.Enabled != nil {
			q = q.Where("enabled=?", *in.Enabled)
		}
		if in.Keyword != "" {
			like := "%" + in.Keyword + "%"
			q = q.Where("(name ILIKE ? OR code ILIKE ?)", like, like)
		}
		return system.List(q, in.Pagination, "id DESC", &out)
	})
	return
}

type createInput struct {
	Code     string          `json:"code" required:"true"`
	Name     string          `json:"name" required:"true"`
	Kind     string          `json:"kind" required:"true"`
	CronExpr string          `json:"cronExpr" required:"true"`
	Timezone string          `json:"timezone,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Enabled  *bool           `json:"enabled,omitempty"`
}

func (s service) create(ctx context.Context, in createInput) (out CronJobItem, err error) {
	spec := s.cat.specs[in.Kind]
	in.Code = strings.TrimSpace(in.Code)
	in.Name = strings.TrimSpace(in.Name)
	if spec.Scope != s.scope || in.Code == "" || in.Name == "" {
		return out, system.Invalid("任务类型、编码或名称无效")
	}
	if in.Timezone == "" {
		in.Timezone = defaultZone
	}
	if in.Payload == nil {
		in.Payload = spec.DefaultPayload
	}
	in.Payload, err = validatePayload(in.Kind, in.Payload)
	if err != nil {
		return out, err
	}
	next, err := nextRun(in.CronExpr, in.Timezone, time.Now())
	if err != nil {
		return out, err
	}
	err = s.transaction(ctx, func(tx *gorm.DB, tid uint64) error {
		id, e := s.IDs.NextID()
		if e != nil {
			return e
		}
		return tx.Raw(`INSERT INTO sys_cron_jobs(id,scope,tenant_id,code,name,kind,cron_expr,timezone,payload,enabled,next_run_at)
 VALUES(?,?,NULLIF(?::bigint,0),?,?,?,?,?,?::jsonb,?,?) RETURNING *`, id, s.scope, tid, in.Code, in.Name, in.Kind, in.CronExpr, in.Timezone, string(in.Payload), in.Enabled == nil || *in.Enabled, next).Scan(&out).Error
	})
	return
}

type patchInput struct {
	system.Key
	Name     *string         `json:"name,omitempty"`
	CronExpr *string         `json:"cronExpr,omitempty"`
	Timezone *string         `json:"timezone,omitempty"`
	Payload  json.RawMessage `json:"payload,omitempty"`
	Enabled  *bool           `json:"enabled,omitempty"`
}

// 锁定旧记录后合并变更，避免并发调度覆盖手动更新。
func (s service) change(ctx context.Context, id uint64, fn func(*gorm.DB, uint64, CronJobItem, map[string]any) error) (out CronJobItem, err error) {
	err = s.transaction(ctx, func(tx *gorm.DB, tid uint64) error {
		var row CronJobItem
		if e := scoped(tx, tid).Clauses(clause.Locking{Strength: "UPDATE"}).Where("id=?", id).Take(&row).Error; e != nil {
			return e
		}
		updates := map[string]any{"updated_at": gorm.Expr("now()")}
		if e := fn(tx, tid, row, updates); e != nil {
			return e
		}
		if e := system.Changed(scoped(tx, tid).Where("id=?", id).Updates(updates)); e != nil {
			return e
		}
		return scoped(tx, tid).Where("id=?", id).Take(&out).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patchInput) (CronJobItem, error) {
	return s.change(ctx, in.ID, func(_ *gorm.DB, _ uint64, row CronJobItem, u map[string]any) error {
		if in.Name != nil {
			name := strings.TrimSpace(*in.Name)
			if name == "" {
				return system.Invalid("任务名称不能为空")
			}
			u["name"] = name
		}
		if in.Payload != nil {
			clean, err := validatePayload(row.Kind, in.Payload)
			if err != nil {
				return err
			}
			u["payload"] = gorm.Expr("?::jsonb", string(clean))
		}
		expr, zone, enabled := row.CronExpr, row.Timezone, row.Enabled
		system.Assign(&expr, in.CronExpr)
		system.Assign(&zone, in.Timezone)
		system.Assign(&enabled, in.Enabled)
		if zone == "" {
			zone = defaultZone
		}
		if expr != row.CronExpr || zone != row.Timezone || enabled != row.Enabled {
			next, err := nextRun(expr, zone, time.Now())
			if err != nil {
				return err
			}
			u["cron_expr"], u["timezone"], u["enabled"], u["next_run_at"] = expr, zone, enabled, next
		}
		return nil
	})
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.transaction(ctx, func(tx *gorm.DB, tid uint64) error {
		return system.Changed(scoped(tx, tid).Where("id=?", k.ID).Delete(&CronJobItem{}))
	})
}

func (s service) run(ctx context.Context, k system.Key) (CronJobItem, error) {
	return s.change(ctx, k.ID, func(tx *gorm.DB, tid uint64, row CronJobItem, u map[string]any) error {
		if s.cat.specs[row.Kind].Scope != s.scope {
			return system.Invalid("任务类型无效")
		}
		if s.scope == platform {
			// 平台任务仍在执行时拒绝重叠触发，避免正在运行的收尾逻辑清零新触发标记。
			if row.LastStatus == "running" {
				return apperr.Conflict("CONFLICT", "平台定时任务正在执行中，请等待本次完成后再触发")
			}
			u["trigger_now"] = true
			return nil
		}
		var actor uint64
		if p, ok := auth.PrincipalFromContext(ctx); ok && !p.IsPlatformAdmin && p.TenantID == tid {
			actor = p.UserID
		}
		key := fmt.Sprintf("cron:%d:manual:%s", row.ID, uuid.NewString()[:8])
		return enqueue(tx, tid, actor, row, key, u)
	})
}

// 租户任务、发件箱及调度记录共用同一个事务；导出类任务由服务端派生发起人，绝不透传调用方伪造字段。
func enqueue(tx *gorm.DB, tid, actor uint64, row CronJobItem, key string, u map[string]any) error {
	var payload any = row.Payload
	if row.Kind == job.JobKindExportUsersCSV {
		clean, err := validatePayload(row.Kind, row.Payload)
		if err != nil {
			return err
		}
		var f struct {
			Keyword string `json:"keyword"`
			Status  int    `json:"status"`
		}
		if err := json.Unmarshal(clean, &f); err != nil {
			return system.Invalid("导出任务参数无效")
		}
		payload = job.ExportUsersPayload{Keyword: f.Keyword, Status: f.Status, RequestedBy: actor}
	}
	item, err := job.EnqueueJob(tx.Statement.Context, tx, tid, row.Kind, key, payload)
	if err != nil {
		return err
	}
	u["last_run_at"], u["last_job_id"], u["last_status"], u["last_error"] = gorm.Expr("now()"), item.ID, "enqueued", ""
	return nil
}
