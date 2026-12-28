# 新增业务模块开发指南（Phase 7）

> 面向使用 SecondAdmin v2 作为脚手架的业务开发者：按本文 6 步可端到端新增一个多租户业务模块。
> 本文以新增 **项目管理（`project` / `sys_projects`）** 为例，所有路径、命令与代码片段均与仓库当前实现一致。
> 动手前请先通读根目录 `AGENTS.md`；本文是落地示例，规范冲突时以 `AGENTS.md` 为准。

---

## 1. 总体开发流程速查

```text
① 迁移 + FORCE RLS ──▶ ② 后端模块 ──▶ ③ 服务入口 + 权限种子
      migrations/         internal/modules/     cmd/server/operations.go
      internal/pkg/db/    (纯 net/http 抽象)    cmd/cli/bootstrap.go
                                                     │
      ┌──────────────────────────────────────────────┘
      ▼
④ 导出 OpenAPI + 同步 SDK ──▶ ⑤ 前端路由与页面 ──▶ ⑥ 验收与 CI 门禁
   make openapi-gen            src/web/src/routes/    go vet / go test -race
   make api-sync               src/web/src/features/  make release-check
```

开发清单（按顺序勾选）：

1. 新增 `src/server/migrations/0000X_<name>.sql`，并在 `src/server/internal/pkg/db/rls.go` 的 `TenantTableNames()` 注册新表。
2. 新增 `src/server/internal/modules/<name>/<name>.go`，用 `httpapi.Operation` 显式声明 `Access`，在 `system.Store.Tenant` 事务内操作数据。
3. 在 `src/server/cmd/server/operations.go` 注册模块；在 `src/server/cmd/cli/bootstrap.go` 的 `baselineAPIs`、`baselineMenus` 补充权限与菜单种子。
4. 执行 `make openapi-gen` 与 `make api-sync`，生成 `src/server/docs/openapi.json` 与 `src/web/src/api/generated/`（禁止手改）。
5. 在 `src/web/src/routes/_app/...` 新增路由文件，在 `src/web/src/features/<name>/` 实现页面；URL / 服务端 / 表单 / UI 状态各归其位。
6. 运行双引擎 `-race` 测试、前端门禁与 `make release-check`，提交生成产物与 `src/web/src/routeTree.gen.ts`。

---

## 2. Step 1：数据库迁移与多租户 FORCE RLS

### 2.1 新增 goose 迁移

当前仓库最大编号为 `00007_settings.sql`，新模块从 `00008_project.sql` 开始。迁移文件位于 `src/server/migrations/`，由 `src/server/migrations/embed.go` 的 `//go:embed *.sql` 自动嵌入，无需改 Go 代码。迁移通过 `src/server/internal/pkg/db/migrate.go` 的无 hook writer 连接池执行，禁止依赖租户 scope 或业务 GORM 回调。

```sql
-- src/server/migrations/00008_project.sql
-- +goose Up

-- 租户项目表：所有业务表必须带 tenant_id，并使用复合外键关联租户内其他表。
CREATE TABLE sys_projects (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    owner_user_id BIGINT NULL,
    code TEXT NOT NULL CHECK (length(trim(code)) > 0),
    name TEXT NOT NULL CHECK (length(trim(name)) > 0),
    status SMALLINT NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, code),
    FOREIGN KEY (tenant_id, owner_user_id) REFERENCES sys_users(tenant_id, id) ON DELETE RESTRICT
);

-- 按租户过滤的列表查询索引。
CREATE INDEX idx_sys_projects_list ON sys_projects (tenant_id, status, id DESC);

-- 强制行级安全策略：未绑定 app.tenant_id 时拒绝任何读写。
ALTER TABLE sys_projects ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_projects FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_projects
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

-- +goose Down
DROP TABLE sys_projects;
```

要点：

- 必须同时声明 `UNIQUE (tenant_id, id)`，子表才能使用 `FOREIGN KEY (tenant_id, xxx_id) REFERENCES ... (tenant_id, id)` 复合外键。
- `FORCE ROW LEVEL SECURITY` 与 `tenant_isolation` 策略写法直接对齐 `00006_dept_notify_avatar.sql`、`00007_settings.sql`；表所有者也不能绕过策略。
- 双作用域表（平台/租户）可参考 `00007_settings.sql` 的 `scope_isolation` 策略；普通租户模块一律使用 `tenant_isolation`。

### 2.2 注册 GORM 租户表

在 `src/server/internal/pkg/db/rls.go` 的 `TenantTableNames()` 中加入新表名。该集合供 `RegisterTenantCallbacks` 挂载 fail-closed 的 `TenantScope` 与写入校验，同时用于 `cmd/server/main.go` 启动时的 `db.WithTenantTables(...)`：

```go
// src/server/internal/pkg/db/rls.go
func TenantTableNames() map[string]struct{} {
	return map[string]struct{}{
		"sys_users": {}, "sys_roles": {}, "sys_user_roles": {},
		"sys_role_menus": {}, "sys_role_apis": {},
		"sys_dictionaries": {}, "sys_dictionary_items": {},
		"sys_login_logs": {}, "sys_operation_logs": {},
		"sys_files": {}, "sys_async_jobs": {}, "sys_cron_jobs": {},
		"sys_departments": {}, "sys_notifications": {}, "sys_settings": {},
		"sys_projects": {},
	}
}
```

### 2.3 执行迁移

```bash
cd src/server && go run ./cmd/cli migrate up
# 或仓库根目录：
make migrate-up
make migrate-status
```

回滚单步用 `go run ./cmd/cli migrate down` / `make migrate-down`。迁移必须在业务连接池启动前完成，且迁移代码不得依赖租户上下文。

---

## 3. Step 2：后端业务模块实现

### 3.1 目录与依赖红线

新增 `src/server/internal/modules/project/project.go`（包名 `project`）。

- `internal/modules/` 与 `internal/pkg/` **严禁导入 `gin` 或 `iris`**，只依赖标准库 `net/http` 与项目内部抽象。
- 传输层统一使用 `internal/transport/httpapi` 的 `httpapi.Operation` / `httpapi.Handle` / `httpapi.HandleNoInput` / `httpapi.HandleNoOutput`。
- 每个 `Operation` 必须显式声明 `Access`：`AccessPublic`、`AccessAccount`、`AccessTenantAdmin`、`AccessPlatformAdmin`，禁止省略。
- 业务模块通常复用 `src/server/internal/modules/role/system` 的 `system.Store`、`system.Table`、`system.Page`、`system.List`、`system.Changed`、`system.Assign` 等薄工具。

### 3.2 模块骨架（可直接对照 `department.go`）

```go
// Package project 管理租户项目。
package project

import (
	"context"
	"errors"
	"time"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/validate"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

type service struct{ system.Store }

// Register 注册租户管理端的项目操作。
func Register(r *httpapi.Registry, d *db.DB, ids *idgen.Generator) error {
	s := service{system.Store{DB: d, IDs: ids}}
	op := func(id, method, suffix string) httpapi.Operation {
		return httpapi.Operation{
			ID: id, Method: method, Path: "/api/v1/projects" + suffix,
			Access: httpapi.AccessTenantAdmin, Tags: []string{"project"},
		}
	}
	return errors.Join(
		httpapi.Handle(r, op("projectList", "GET", ""), s.list),
		httpapi.Handle(r, op("projectCreate", "POST", ""), s.create),
		httpapi.Handle(r, op("projectPatch", "PATCH", "/{id}"), s.patch),
		httpapi.HandleNoOutput(r, op("projectRemove", "DELETE", "/{id}"), s.remove),
	)
}

type record struct {
	ID        uint64    `json:"id,string"`
	Code      string    `json:"code"`
	Name      string    `json:"name"`
	Status    int       `json:"status"`
	CreatedAt time.Time `json:"createdAt"`
}

type filter struct {
	system.Pagination
	Keyword string `query:"keyword"`
	Status  int    `query:"status"`
}

type changes struct {
	// 指针字段省略时保留原值。
	Code   *string `json:"code,omitempty"`
	Name   *string `json:"name,omitempty"`
	Status *int    `json:"status,omitempty"`
}

type patch struct {
	system.Key
	changes
}

func projects(tx *gorm.DB) *gorm.DB { return system.Table(tx, "sys_projects") }

func (s service) list(ctx context.Context, in filter) (out system.Page[record], err error) {
	if err = validate.New().RangeInt("status", int64(in.Status), 0, 2).Err(); err != nil {
		return
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		q := projects(tx)
		if in.Status != 0 {
			q = q.Where("status=?", in.Status)
		}
		if in.Keyword != "" {
			q = q.Where("name ILIKE ?", "%"+in.Keyword+"%")
		}
		return system.List(q, in.Pagination, "id DESC", &out)
	})
	return
}

func (s service) create(ctx context.Context, in changes) (out record, err error) {
	var r record
	system.Assign(&r.Code, in.Code)
	system.Assign(&r.Name, in.Name)
	system.Assign(&r.Status, in.Status)
	if r.Status == 0 {
		r.Status = 1
	}
	v := validate.New().Code("code", r.Code).Required("name", r.Name).
		RangeInt("status", int64(r.Status), 1, 2)
	if v.HasErrors() {
		return out, v.Err()
	}
	err = s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error {
		r.ID = s.IDs.Next()
		row := map[string]any{
			"id": r.ID, "tenant_id": tid, "code": r.Code, "name": r.Name, "status": r.Status,
		}
		if err := projects(tx).Create(row).Error; err != nil {
			return err
		}
		return projects(tx).Take(&out, "id=?", r.ID).Error
	})
	return
}

func (s service) patch(ctx context.Context, in patch) (out record, err error) {
	err = s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		var r record
		if err := projects(tx).Take(&r, "id=?", in.ID).Error; err != nil {
			return err
		}
		system.Assign(&r.Code, in.Code)
		system.Assign(&r.Name, in.Name)
		system.Assign(&r.Status, in.Status)
		v := validate.New().Code("code", r.Code).Required("name", r.Name).
			RangeInt("status", int64(r.Status), 1, 2)
		if v.HasErrors() {
			return v.Err()
		}
		row := map[string]any{
			"code": r.Code, "name": r.Name, "status": r.Status, "updated_at": gorm.Expr("now()"),
		}
		if err := system.Changed(projects(tx).Where("id=?", in.ID).Updates(row)); err != nil {
			return err
		}
		return projects(tx).Take(&out, "id=?", in.ID).Error
	})
	return
}

func (s service) remove(ctx context.Context, k system.Key) error {
	return s.Tenant(ctx, func(tx *gorm.DB, _ uint64) error {
		return system.Changed(projects(tx).Where("id=?", k.ID).Delete(nil))
	})
}
```

### 3.3 关键约定

- **输入绑定标签**（见 `internal/transport/httpapi/codec.go`）：
  - 路径参数：`path:"id"`（路径模板用 `{id}`，如 `PATCH /api/v1/projects/{id}`）；
  - 查询参数：`query:"keyword"`，可选参数缺失时跳过；
  - 请求体字段：`json:"name"`，必填加 `required:"true"`；未知字段会被统一解码器拒绝。
  - `uint64` 编号在 JSON 中一律输出为字符串（`json:"id,string"`），避免雪花 ID 在前端精度丢失。
- **参数校验**：使用 `internal/pkg/validate` 的 `validate.New()`，失败时 `v.Err()` 返回 `VALIDATION_ERROR`，`details.fields` 为字段到错误消息数组的映射；前端 `applyServerFieldErrors` 会把它回填到 AntD 表单。`validate` 支持 `Required`、`MinRunes`、`MaxRunes`、`RangeInt`、`Code`、`Email`、`Phone`、`Path`、`URL`、`HTTPSURL`、`Password`、`OneOf`、`When` 等。
- **租户事务**：`s.Tenant(ctx, func(tx *gorm.DB, tid uint64) error { ... })` 只信任认证上下文中的租户，拒绝缺失租户并关闭系统旁路；内部 `s.DB.WithTx` 会执行 `SetTxTenantRLS`，把 `app.tenant_id` 绑定到当前事务（提交/回滚自动失效），与数据库 `FORCE RLS` 双重保护。
- **显式租户条件**：查询统一走 `system.Table(tx, "sys_projects")`（内部 `db.TenantScope`），写入显式带 `tenant_id`；不要信任外部 `X-Tenant-ID` 请求头。
- **主键与时间**：主键用 `s.IDs.Next()`（雪花生成器），时间列用数据库 `now()`；`system.Changed` 将 0 行受影响转换为 `gorm.ErrRecordNotFound`（由 `s.Tenant` 统一映射为 404）。
- **错误与状态码**：业务冲突用 `apperr.Conflict("CONFLICT", "...")`；参数错误用 `system.Invalid(...)` 或 `validate`；`s.Tenant` 内的 `MapError` 已统一映射唯一约束（409）、外键冲突（409）、不存在（404）。无响应体接口用 `httpapi.HandleNoOutput` 自动返回 `204`。

### 3.4 限流与幂等挂载位置

限流与幂等**不在业务模块内写中间件**，统一在 `src/server/cmd/server/operations.go` 按 `Operation.ID` 挂载到 `reg.OperationMiddleware`：

```go
// 节选自 src/server/cmd/server/operations.go
if deps.Redis != nil {
	rl := func(scope string, limit int, window time.Duration) httpapi.Middleware {
		return middleware.RateLimit(middleware.RateLimitConfig{
			Client:  deps.Redis,
			Limit:   limit,
			Window:  window,
			KeyFunc: middleware.KeyByScope(scope, middleware.KeyByIP),
			Logger:  deps.Logger,
		})
	}
	// 例：给项目创建挂 30 次/分钟限流
	reg.OperationMiddleware["projectCreate"] = []httpapi.Middleware{rl("project_create", 30, time.Minute)}

	idem := middleware.Idempotency(middleware.IdempotencyConfig{
		Client:  deps.Redis,
		TTL:     24 * time.Hour,
		LockTTL: lockTTL,
		Logger:  deps.Logger,
	})
	// 非幂等写操作把 Operation.ID 加入该列表；请求带 Idempotency-Key 时生效（格式 ^[A-Za-z0-9._:-]{8,128}$）
	for _, opID := range []string{
		"jobExportUsers", "jobReplay", "cronTenantCreate", "cronTenantRunNow",
		"platformCronCreate", "platformCronRunNow", "userCreate", "roleCreate",
		"createTenant", "deptCreate", "notificationDispatch",
		"projectCreate", // 新增模块按需加入
	} {
		reg.OperationMiddleware[opID] = append(reg.OperationMiddleware[opID], idem)
	}
}
```

> 说明：`Idempotency` 默认 `RequireKey: false`，未携带 `Idempotency-Key` 时直接放行；携带时按「租户 + 用户 + 方法 + 路径 + 幂等键」缓存响应。

---

## 4. Step 3：接入服务入口与权限种子

### 4.1 注册路由到服务入口

在 `src/server/cmd/server/operations.go` 导入模块并调用 `Register`（与 `department`、`notification` 等模块并列）：

```go
import "github.com/sylunbelievable/secondadmin/server/internal/modules/project"

// 租户 RBAC 与系统业务模块路由
if err := department.Register(reg, deps.DB, deps.IDs); err != nil {
	return nil, err
}
if err := project.Register(reg, deps.DB, deps.IDs); err != nil {
	return nil, err
}
```

- `AccessTenantAdmin` 会挂载 `tenantAuth + operationLogMiddleware + auth.CasbinMiddleware`，因此**新 API 必须进入 Casbin 权限目录**，否则已登录租户用户会收到 403。
- `AccessAccount` 只挂载租户认证与操作审计，不经过 Casbin（个人收件箱类接口可参考 `internal/modules/notification/routes.go`）。
- `AccessPlatformAdmin` 使用平台管理员认证，平台控制面接口才使用。

### 4.2 种子 API 与菜单权限

编辑 `src/server/cmd/cli/bootstrap.go`：

1. **`baselineAPIs`**：为每个 `AccessTenantAdmin` 接口登记 Casbin 权限码。注意路径使用 Casbin `keyMatch2` 的 `:id` 格式，而不是路由模板的 `{id}`：

```go
var baselineAPIs = []seedAPI{
	// ... 既有条目
	{"projects.list", "project", "GET", "/api/v1/projects", "查询项目列表"},
	{"projects.create", "project", "POST", "/api/v1/projects", "创建项目"},
	{"projects.update", "project", "PATCH", "/api/v1/projects/:id", "更新项目"},
	{"projects.delete", "project", "DELETE", "/api/v1/projects/:id", "删除项目"},
}
```

2. **`baselineMenus`**：登记目录、菜单与按钮权限码。菜单类型与 `src/web/src/features/menus/MenusPage.tsx` 一致：`1 = 目录`、`2 = 菜单`、`3 = 按钮`；`AdminLayout` 会把菜单节点的 `code` 与 `permission` 一并收集进 `PermissionContext`，供前端 `<Permission code="...">` 使用：

```go
var baselineMenus = []seedMenu{
	// ... 既有条目（system 目录、system.users 等）
	{Code: "system.projects", ParentCode: "system", Name: "项目管理", Path: "/system/projects", Component: "projects/index", Icon: "ProjectOutlined", Permission: "projects:read", Type: 2, Sort: 18},
	{Code: "system.projects.create", ParentCode: "system.projects", Name: "新建项目", Permission: "projects:create", Type: 3, Sort: 1},
	{Code: "system.projects.update", ParentCode: "system.projects", Name: "编辑项目", Permission: "projects:update", Type: 3, Sort: 2},
	{Code: "system.projects.delete", ParentCode: "system.projects", Name: "删除项目", Permission: "projects:delete", Type: 3, Sort: 3},
}
```

要点：

- `sys_menus` 与 `sys_apis` 是全局目录（按 `code` 唯一，`ON CONFLICT (code) DO NOTHING`）；`sys_role_menus` / `sys_role_apis` 是租户绑定。
- `bootstrap` 幂等执行，会把 `baselineAPIs` / `baselineMenus` 绑定到默认租户的 `tenant_admin` 角色，并递增 `policy_version` 触发授权快照刷新。已存在的其他租户需要由管理员在「角色权限」页面授予新菜单/API，或通过角色授权接口分配。
- 执行初始化：

```bash
cd src/server && go run ./cmd/cli bootstrap
# 或
make bootstrap
```

- 前端导航由 `AdminLayout` 根据 `/api/v1/menus/tree` 返回的 `menuTree` 构建，菜单项 `path` 直接作为路由跳转键（如 `/system/projects`），必须与 Step 5 的路由路径一致；`Component` 字段仅作目录元数据保留，SPA 实际路由由文件路由决定。

---

## 5. Step 4：导出 OpenAPI 与同步前端 SDK

```bash
# 1) 从后端路由导出 OpenAPI 3.1 文档到 src/server/docs/openapi.json
make openapi-gen
# 等价于：cd src/server && go run ./cmd/server --export-openapi docs/openapi.json

# 2) 重新生成前端 Hey API SDK 并校验
make api-sync
# 等价于：make openapi-gen && cd src/web && bun run api:sync
# 其中 api:sync = bun run api:generate (openapi-ts) + bun run api:check
```

要点：

- `src/server/docs/openapi.json` 与 `src/web/src/api/generated/`（`sdk.gen.ts`、`types.gen.ts`、`index.ts`、`client.gen.ts` 等）均为生成产物，文件头带 `// DO NOT EDIT`，**严禁手改**；契约变更流程只能是「改后端 Operation → 重新导出 → 重新生成 → 修复 TS 编译错误」。
- 生成的前端函数名来自 `Operation.ID`（如 `projectCreate`、`projectList`、`projectPatch`、`projectRemove`），类型来自输入/输出结构体与 `Tags`；`Operation.ID` 全局唯一（`api:check` 与 `httpapi.Registry` 都会校验重复）。
- `make openapi-check` 验证仓库内文档与代码导出结果一致；CI 还会执行 `bun run api:generate && git diff --exit-code src/api/generated` 防止生成目录漂移。
- 如新增的 `Access` 级别或类型导致 OpenAPI 变化，需一并提交 `src/server/docs/openapi.json` 与 `src/web/src/api/generated/`。

---

## 6. Step 5：前端页面与状态归位

### 6.1 新增文件路由

在 `src/web/src/routes/_app/system/projects.tsx` 新增路由文件：

```tsx
import { createFileRoute } from "@tanstack/react-router";
import { requireWorkspace } from "@/features/auth/workspace";
import { listSearch } from "@/features/dashboard/catalog";
import { ProjectsPage } from "@/features/projects/ProjectsPage";

/** 租户项目管理路由。 */
export const Route = createFileRoute("/_app/system/projects")({
  beforeLoad: requireWorkspace("tenant"),
  validateSearch: listSearch,
  component: ProjectsPage,
});
```

- 路由文件放在 `src/web/src/routes/_app/` 下，`_app` 布局会先加载身份与 `AdminLayout`；`beforeLoad: requireWorkspace("tenant")` 防止跨工作区直接访问。
- `src/web/src/routeTree.gen.ts` 由 `@tanstack/router-plugin`（`vite.config.ts` 已配置 `autoCodeSplitting: true`）在 `bun run dev` / `bun run build` 时自动生成，**不要手改**，生成后随代码一起提交。
- 需要额外 URL 筛选参数时用 Zod 扩展，例如：

```tsx
validateSearch: listSearch.extend({
	status: z.union([z.literal(1), z.literal(2)]).optional().catch(undefined),
	// 如需服务端排序，可声明 sort / order 并在列表中传给 API
	sort: z.string().optional().catch(undefined),
	order: z.enum(["ascend", "descend"]).optional().catch(undefined),
}),
```

### 6.2 页面实现与四个薄业务原语

在 `src/web/src/features/projects/ProjectsPage.tsx` 实现页面，组合 AntD 6 与四个薄原语：

- `DataTableCard`（`src/web/src/components/pro/DataTableCard.tsx`）：列表统一容器，内置查询工具栏插槽、分页/排序受控、加载/错误/空状态与刷新指示；
- `FormModal` / `FormDrawer`（`src/web/src/components/pro/FormModal.tsx`、`FormDrawer.tsx`）：表单弹层，重新打开时按 `initialValues`/`recordKey` 重置；
- `Permission`（`src/web/src/components/pro/Permission.tsx`）：按 `PermissionContext` 中的权限码控制按钮/入口展示（仅展示控制，最终授权由服务端执行）；
- `VirtualList`（`src/web/src/components/pro/VirtualList.tsx`）：大列表虚拟滚动（角色权限分配、审计日志等场景，见 `src/web/src/features/roles/AssignmentDrawer.tsx`、`src/web/src/features/logs/TenantAuditPage.tsx`）。

```tsx
import { useMutation, useQuery, useQueryClient } from "@tanstack/react-query";
import { getRouteApi } from "@tanstack/react-router";
import { App, Button, Form, Input, Space } from "antd";
import { useState } from "react";
import {
	type ProjectCreateData,
	type ProjectRecord,
	projectCreate,
	projectList,
	projectPatch,
	projectRemove,
} from "@/api/generated";
// 表单弹层选型规范（见 AGENTS.md §3.5）：
// - ≤ 5 个普通字段的短表单使用 FormModal；
// - ≥ 6 个字段，或含多行文本/JSON/分组的中长表单一律使用右侧边抽屉 FormDrawer（默认宽度 520px）。
import { DataTableCard } from "@/components/pro/DataTableCard";
import { FormModal } from "@/components/pro/FormModal";
import { Permission } from "@/components/pro/Permission";
import {
	Filters,
	recordPath,
	requiredText,
	StatusField,
	statusColumn,
} from "@/features/dashboard/catalog";
import { applyServerFieldErrors } from "@/lib/zodRule";

const route = getRouteApi("/_app/system/projects");
type Body = ProjectCreateData["body"];

function Editor({
	draft,
	close,
	refresh,
}: {
	draft: Partial<ProjectRecord>;
	close: () => void;
	refresh: () => void;
}) {
	const [form] = Form.useForm<Body>();
	const { message } = App.useApp();
	const save = useMutation({
		mutationFn: async (values: Body) =>
			draft.id
				? projectPatch({
						path: recordPath(draft.id),
						body: values,
						throwOnError: true,
					})
				: projectCreate({ body: values, throwOnError: true }),
		onSuccess: () => {
			close();
			refresh();
		},
		onError: (e) => {
			if (!applyServerFieldErrors(form, e)) message.error(e.message);
		},
	});
	return (
		<FormModal<Body>
			form={form}
			open
			title={draft.id ? "编辑项目" : "新建项目"}
			initialValues={draft}
			onCancel={close}
			onFinish={save.mutate}
			confirmLoading={save.isPending}
		>
			<Form.Item label="编码" name="code" rules={[requiredText]}>
				<Input />
			</Form.Item>
			<Form.Item label="名称" name="name" rules={[requiredText]}>
				<Input />
			</Form.Item>
			<StatusField />
		</FormModal>
	);
}

/** 租户项目管理。 */
export function ProjectsPage() {
	const search = route.useSearch();
	const navigate = route.useNavigate();
	const qc = useQueryClient();
	const { message } = App.useApp();
	const change = (next: Partial<typeof search>) =>
		void navigate({ search: { ...search, ...next } });
	const [draft, setDraft] = useState<Partial<ProjectRecord>>();
	const list = useQuery({
		queryKey: ["projects", search],
		queryFn: async ({ signal }) =>
			(await projectList({ query: search, signal, throwOnError: true })).data.data,
	});
	function refresh() {
		message.success("操作成功");
		void qc.invalidateQueries({ queryKey: ["projects"] });
	}
	const remove = useMutation({
		mutationFn: (id: string) =>
			projectRemove({ path: recordPath(id), throwOnError: true }),
		onSuccess: refresh,
		onError: (e) => void message.error(e.message),
	});
	return (
		<>
			<DataTableCard<ProjectRecord>
				title="项目管理"
				rowKey="id"
				toolbar={
					<Filters
						search={search}
						change={change}
						create={() => setDraft({ status: 1 })}
					/>
				}
				search={search}
				onSearchChange={change}
				total={list.data?.total ?? 0}
				dataSource={list.data?.items}
				loading={list.isPending}
				isRefetching={list.isRefetching}
				error={list.error}
				onRetry={() => void list.refetch()}
				columns={[
					{ title: "编码", dataIndex: "code" },
					{ title: "名称", dataIndex: "name" },
					statusColumn,
					{
						title: "操作",
						render: (_, row) => (
							<Space>
								<Permission code="projects:update">
									<Button onClick={() => setDraft(row)}>编辑</Button>
								</Permission>
								<Permission code="projects:delete">
									<Button danger onClick={() => remove.mutate(row.id)}>
										删除
									</Button>
								</Permission>
							</Space>
						),
					},
				]}
			/>
			{draft && (
				<Editor
					draft={draft}
					close={() => setDraft(undefined)}
					refresh={refresh}
				/>
			)}
		</>
	);
}
```

### 6.3 状态归位与质量要求

| 状态类型 | 归属 | 本项目做法 |
| --- | --- | --- |
| URL 状态（分页、筛选、搜索、排序、当前 Tab） | `@tanstack/react-router` Search Params（Zod 校验） | `validateSearch: listSearch`（`src/web/src/features/dashboard/catalog.tsx`），页面用 `route.useSearch()` / `route.useNavigate()` 读写 |
| 服务端状态（列表、详情、字典等） | `@tanstack/react-query` | `useQuery({ queryKey: ["projects", search], queryFn })`；写操作 `useMutation` / `useSave` 成功后 `invalidateQueries` |
| 客户端 UI 状态（侧栏、主题、标签页等） | Zustand v5（最小选择器） | 业务页面不要复制服务端列表进 store；布局状态由 `src/web/src/store/appStore.ts` 管理 |
| 表单状态 | Ant Design 6 `Form` + Zod | `FormModal` + `Form.Item rules={[zodRule(...)]}`；常用 `requiredText`、`StatusField`、`applyServerFieldErrors` |

其他前端红线：

- **UI 仅用 Ant Design 6 + `@ant-design/icons` + `dayjs`**；布局优先 `Flex`、`Space`、`Row/Col`、`Layout`、`Splitter`、`Card`。禁止 Tailwind、Radix、`lucide-react`、`@ant-design/pro-components`、第二套组件库。
- **样式**：业务自定义样式写 CSS Modules（`*.module.css`），只消费 `--ant-*` CSS 变量（如 `var(--ant-color-border-secondary)`、`var(--ant-border-radius)`），**禁止硬编码十六进制颜色**；CI 会用正则扫描 `src`（生成目录除外）。
- **图标**：只用 `@ant-design/icons`；图标按钮提供 `aria-label`，表单 `Form.Item` 必须有 `label`，弹窗必须有 `title`。
- **状态完整性**：列表页必须同时处理 loading（`list.isPending`）、refreshing（`isRefetching`）、error（`StatusView kind="server-error"` + 重试）、empty（`DataTableCard` 内置 `StatusView kind="empty"`）与 success；详情/下拉数据同样处理 `error` / `isPending`。
- **编号**：生成类型中 `uint64` 为 `string`；拼路径统一用 `recordPath(id)`（`catalog.tsx`），禁止 `Number(id)` 或字符串模板拼接。
- **API 调用**：只使用 `@/api/generated` 生成的函数与类型，禁止手写请求封装或重复类型；需要全局 SDK 配置时改 `src/web/src/api/client.ts`，不要改生成目录。
- **`Permission` 权限码**：来自 `baselineMenus` 的 `Permission` 字段（如 `projects:read`、`projects:create`），由 `AdminLayout` 从菜单树收集；若 `Filters` 内置的「新建」按钮也需要按权限隐藏，可用 `Input.Search` + `Select` + `<Permission code="projects:create"><Button .../></Permission>` 自行组合工具栏。

---

## 7. Step 6：验收命令清单

### 7.1 后端

```bash
cd src/server

# 静态检查与竞态单测
go vet ./...
go test -race ./...

# 双引擎行为一致性（CI 分别执行）
HTTP_ENGINE=gin go test -race ./...
HTTP_ENGINE=iris14 go test -race ./...

# 迁移与种子（本地依赖需先 make dev-deps）
cd ../.. && make migrate-up && make bootstrap
```

说明：

- `make test-server` 等价于 `cd src/server && go test -race ./...`（默认引擎）；CI 的 `server-unit` 任务会依次执行 `go vet`、`go test -race`、四个二进制（`cmd/server`、`cmd/worker`、`cmd/cli`、`cmd/healthcheck`）构建、`HTTP_ENGINE=gin|iris14` 双引擎测试与 OpenAPI 确定性校验。
- 若新增 `integration_test.go`（参考 `src/server/internal/modules/department/integration_test.go`、`notification/integration_test.go`，使用独立测试库与 `NOBYPASSRLS` 角色验证租户隔离），需要在 `.github/workflows/ci.yml` 的 `server-integration` 任务中配置对应 `*_TEST_DSN` 环境变量并把模块包加入 `go test -race -v ...` 列表。本地可用 `make test-server-integration`（仅覆盖 `internal/pkg/db`、`internal/pkg/vector`，需要 `TEST_PG_ADMIN_DSN`）。
- 迁移 SQL 必须能通过 `go run ./cmd/cli migrate up` 在无 hook writer 池上执行；新增表必须已注册到 `TenantTableNames()` 且带 `FORCE RLS`。

### 7.2 契约与前端

```bash
cd src/web

bun run api:check      # OpenAPI operationId 唯一性与生成头校验
bun run lint           # Biome
bun run typecheck      # tsc --noEmit
bun run test           # Vitest
bun run build          # Vite 生产构建
```

或在仓库根目录执行完整门禁：

```bash
make openapi-check     # 仓库内 openapi.json 与代码导出一致
make test              # test-server + openapi-check + web-build
make release-check     # test + dev/staging/prod 三套 Compose 配置校验
```

`make web-build` 会依次执行 `bun run api:check && bun run lint && bun run typecheck && bun run test && bun run build`。

### 7.3 CI 门禁说明（`.github/workflows/ci.yml`）

提交前请确认以下 CI 任务可通过：

- **server-unit**：`go vet ./...`、`go test -race ./...`、四二进制构建、`HTTP_ENGINE=gin|iris14` 双引擎一致性、`--export-openapi` 结果与 `src/server/docs/openapi.json` diff 为空。
- **server-integration**：PostgreSQL 17 + pgvector、Redis 7、NATS JetStream、S3 集成测试（含 `department`、`notification`、`role/system`、`cmd/cli` 等包）。
- **web-check**：`bun install --frozen-lockfile`、`bun run api:generate` 后生成目录零漂移、`api:check`、Biome、类型检查、Vitest、生产构建且 `dist/` 零 devtools 残留；依赖与架构守卫（禁止 `"latest"`/`"*"`、禁止 Tailwind/Radix/lucide/第二套 UI 与非白名单 TanStack 包、仅允许 `bun.lock`、禁止业务源码硬编码十六进制颜色）。
- **deploy-check**：三套 Compose 配置、Nginx 配置、Prometheus 配置与 API/Gateway 镜像构建校验。

---

## 附：一页速查表

| 环节 | 文件 / 命令 |
| --- | --- |
| 迁移 SQL | `src/server/migrations/0000X_<name>.sql`（goose `-- +goose Up/Down`，含 `tenant_id`、复合外键、`FORCE RLS`） |
| 租户表注册 | `src/server/internal/pkg/db/rls.go` → `TenantTableNames()` |
| 执行迁移 | `make migrate-up` / `cd src/server && go run ./cmd/cli migrate up` |
| 后端模块 | `src/server/internal/modules/<name>/<name>.go`（`httpapi.Operation` + `Access` + `system.Store` + `validate`） |
| 路由入口 | `src/server/cmd/server/operations.go` |
| 权限/菜单种子 | `src/server/cmd/cli/bootstrap.go` → `baselineAPIs`、`baselineMenus` |
| 种子执行 | `make bootstrap` / `cd src/server && go run ./cmd/cli bootstrap` |
| 导出契约 | `make openapi-gen` → `src/server/docs/openapi.json`（禁止手改） |
| 同步 SDK | `make api-sync` → `src/web/src/api/generated/`（禁止手改） |
| 前端路由 | `src/web/src/routes/_app/.../<name>.tsx`（`routeTree.gen.ts` 自动生成） |
| 前端页面 | `src/web/src/features/<name>/<Name>Page.tsx`（`DataTableCard`、`FormModal`、`Permission`、`VirtualList`） |
| 后端验收 | `go vet ./...`、`go test -race ./...`、`HTTP_ENGINE=gin|iris14 go test -race ./...` |
| 全量验收 | `make openapi-check`、`make test`、`make release-check` |
