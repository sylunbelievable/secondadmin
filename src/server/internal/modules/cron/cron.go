// Package cron 提供平台与租户隔离的定时任务目录和调度器。
package cron

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"sync"
	"time"

	robcron "github.com/robfig/cron/v3"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/job"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
)

const (
	platform    = "platform"
	tenant      = "tenant"
	sweep       = "file.sweep_pending"
	defaultZone = "Asia/Shanghai"
	table       = "sys_cron_jobs"
)

// HandlerSpec 描述可由管理员配置的任务类型。
type HandlerSpec struct {
	Kind           string          `json:"kind"`
	Scope          string          `json:"scope"`
	Name           string          `json:"name"`
	Description    string          `json:"description"`
	DefaultCron    string          `json:"defaultCron"`
	DefaultPayload json.RawMessage `json:"defaultPayload"`
}

// PlatformHandler 在调度事务提交后执行平台维护。
type PlatformHandler func(context.Context, json.RawMessage) error

// Catalog 固定允许的任务类型，运行函数仅由服务端绑定。
type Catalog struct {
	specs   map[string]HandlerSpec
	mu      sync.RWMutex
	runners map[string]PlatformHandler
}

// DefaultCatalog 返回内置的上传清理和用户报表白名单。
func DefaultCatalog() *Catalog {
	return &Catalog{specs: map[string]HandlerSpec{
		sweep:                     {sweep, platform, "清理过期未完成上传文件", "回收过期的未完成上传及其配额", "*/5 * * * *", json.RawMessage("{}")},
		job.JobKindExportUsersCSV: {job.JobKindExportUsersCSV, tenant, "导出用户报表", "定时导出租户用户 CSV 报表", "0 2 * * *", json.RawMessage("{}")},
	}, runners: make(map[string]PlatformHandler)}
}

// RegisterPlatformHandler 只接受白名单内的平台函数，拒绝重复绑定。
func (c *Catalog) RegisterPlatformHandler(kind string, fn PlatformHandler) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.specs[kind].Scope != platform || fn == nil || c.runners[kind] != nil {
		return errors.New("平台处理器无效或已注册")
	}
	c.runners[kind] = fn
	return nil
}

func (c *Catalog) list(scope string) []HandlerSpec {
	var out []HandlerSpec
	for _, spec := range c.specs {
		if spec.Scope == scope {
			spec.DefaultPayload = bytes.Clone(spec.DefaultPayload)
			out = append(out, spec)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}

// CronJobItem 记录调度配置和最近一次调度的状态。
type CronJobItem struct {
	ID         uint64          `json:"id,string"`
	Scope      string          `json:"scope"`
	TenantID   *uint64         `json:"tenantId,string"`
	Code       string          `json:"code"`
	Name       string          `json:"name"`
	Kind       string          `json:"kind"`
	CronExpr   string          `json:"cronExpr"`
	Timezone   string          `json:"timezone"`
	Payload    json.RawMessage `json:"payload" gorm:"type:jsonb"`
	Enabled    bool            `json:"enabled"`
	TriggerNow bool            `json:"triggerNow"`
	LastRunAt  *time.Time      `json:"lastRunAt"`
	NextRunAt  time.Time       `json:"nextRunAt"`
	LastJobID  *string         `json:"lastJobId"`
	LastStatus string          `json:"lastStatus"`
	LastError  string          `json:"lastError"`
	CreatedAt  time.Time       `json:"createdAt"`
	UpdatedAt  time.Time       `json:"updatedAt"`
}

var parser = robcron.NewParser(robcron.Minute | robcron.Hour | robcron.Dom | robcron.Month | robcron.Dow | robcron.Descriptor)

func nextRun(expr, zone string, now time.Time) (time.Time, error) {
	if zone == "" {
		zone = defaultZone
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		return time.Time{}, system.Invalid("无效时区")
	}
	// 时区只能由独立字段指定，禁止表达式内覆盖。
	expr = strings.TrimSpace(expr)
	if strings.HasPrefix(expr, "TZ=") || strings.HasPrefix(expr, "CRON_TZ=") {
		return time.Time{}, system.Invalid("请单独指定时区")
	}
	schedule, err := parser.Parse(expr)
	if err != nil {
		return time.Time{}, system.Invalid("无效定时表达式")
	}
	next := schedule.Next(now.In(loc)).UTC()
	if !next.After(now) {
		return time.Time{}, system.Invalid("无法计算下次执行时间")
	}
	return next, nil
}

func validatePayload(kind string, raw json.RawMessage) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || !json.Valid(trimmed) || trimmed[0] != '{' {
		return nil, system.Invalid("任务参数必须是 JSON 对象")
	}
	if kind == job.JobKindExportUsersCSV {
		var in struct {
			Keyword string `json:"keyword"`
			Status  int    `json:"status"`
		}
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&in); err != nil || in.Status < 0 || in.Status > 2 {
			return nil, system.Invalid("导出任务参数仅允许 keyword 与有效 status(0..2)")
		}
		clean, err := json.Marshal(struct {
			Keyword string `json:"keyword,omitempty"`
			Status  int    `json:"status,omitempty"`
		}{Keyword: strings.TrimSpace(in.Keyword), Status: in.Status})
		if err != nil {
			return nil, err
		}
		return clean, nil
	}
	return trimmed, nil
}

// 清除继承的租户身份，平台旁路与数据库授权仅在本事务中同时生效。
func platformTx(ctx context.Context, d *db.DB, fn func(*gorm.DB) error) error {
	ctx = db.WithSystemBypass(db.WithTenant(ctx, 0), "平台定时任务")
	return d.WithTx(ctx, func(tx *gorm.DB) error {
		if err := db.SetTxPlatformScopeRLS(ctx, tx); err != nil {
			return err
		}
		return fn(tx)
	})
}

// EnsureDefaultPlatformCron 幂等初始化清理任务，保留管理员已有配置。
func EnsureDefaultPlatformCron(ctx context.Context, tx *gorm.DB, id uint64) error {
	if err := db.SetTxPlatformScopeRLS(ctx, tx); err != nil {
		return err
	}
	spec := DefaultCatalog().specs[sweep]
	next, err := nextRun(spec.DefaultCron, defaultZone, time.Now())
	if err != nil {
		return err
	}
	return tx.Exec(`INSERT INTO sys_cron_jobs(id,scope,code,name,kind,cron_expr,next_run_at,enabled)
 VALUES(?,'platform','file_sweep_pending',?,?,?,?,true) ON CONFLICT ((COALESCE(tenant_id,0)),code) DO NOTHING`, id, spec.Name, spec.Kind, spec.DefaultCron, next).Error
}

// EnsureDefaultPlatformCronDB 在独立平台事务中幂等初始化默认清理任务，供 Worker 启动升级自愈使用。
func EnsureDefaultPlatformCronDB(ctx context.Context, d *db.DB, id uint64) error {
	return platformTx(ctx, d, func(tx *gorm.DB) error {
		return EnsureDefaultPlatformCron(ctx, tx, id)
	})
}
