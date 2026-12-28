# SecondAdmin v2 工程规范与 AI 编码上下文

> 本文件是 SecondAdmin 仓库的强制工程约束，对应 SecondAdmin v3.1 架构蓝图（`refactor/v2` 干净重建）。
> 所有 AI 编程助手、开发者与自动化工具在新增、修改、重构代码前都必须完整阅读并遵守。
> 与本文件冲突的旧实现、旧依赖、旧配置一律视为技术债，必须按本规范修正，不得沿用。

核心原则：

```text
先读规范与现有实现，再动手
契约优先：OpenAPI 是接口真源，生成代码不手改
边界清晰：传输层、业务层、基础设施层严格分层
状态归位：URL / 服务端 / 客户端 / 表单各司其职
拒绝臆造：不假设依赖已安装，不手写重复类型，不引入第二套技术栈
```

---

## 1. 全局红线

1. **后端语言版本**：Go **1.27.5**。
2. **前端运行时与包管理**：仅使用 **Bun**，禁止混用 npm、pnpm、Yarn；仓库只保留 `bun.lock`，不得提交其他锁文件。
3. **版本固定**：`package.json` 中禁止出现 `"latest"`、`"*"` 等漂移版本，所有依赖必须严格锁定版本范围。
4. **生成代码不可手改**：OpenAPI 文档、Hey API 生成 SDK 等生成产物必须标记 `DO NOT EDIT`，只能通过调整源定义或生成配置更新。
5. **禁止无理由新增依赖**：新增任何依赖前必须确认现有能力无法实现、不与现有体系重叠、不引入第二套设计语言或 UI 体系。
6. **禁止删除未知用途代码**：修改前先读目标文件及关联实现，只做局部、可验证的变更。
7. **代码注释统一使用中文**：导出类型/函数、核心业务逻辑、并发与锁边界、安全校验、事务/Outbox/RLS 关键逻辑及 SQL 迁移脚本均须编写简洁清晰的中文注释，便于后续长期维护。

---

## 2. 后端规范（Go）

### 2.1 HTTP 引擎与传输层

- 默认 HTTP 引擎：**`gin`**；通过配置 `http.engine` 或环境变量 `HTTP_ENGINE` 在运行时切换为 **`iris14`**（仅允许 `gin`、`iris14`）。
- 传输层入口位于 `internal/transport/httpapi`，对外只暴露极薄的边界：

```go
type Build func([]Route) (http.Handler, error)
```

- `internal/modules/` 与 `internal/pkg/` **严禁**导入任何具体 HTTP 框架（`gin` 或 `iris`）；业务与基础设施代码只依赖标准库 `net/http` 及项目自定义的抽象。
- **所有中间件只写一份**，统一基于标准 `net/http` 实现，由传输层适配到 `gin` / `iris14`，禁止为两个引擎各写一套逻辑。
- **所有路由必须通过强类型 `Operation` 注册**，并且每个 `Operation` 必须显式声明 `Access` 权限级别（禁止省略、禁止默认放行）。
- 路由注册自动生成 **OpenAPI 3.1** 文档到 `src/server/docs/openapi.json`。
  - **禁止手工编辑** `src/server/docs/openapi.json`。
  - CI 必须校验 OpenAPI 输出确定性：`--export-openapi` 结果与仓库内 `docs/openapi.json` 一致。
  - 任何接口变更必须同步生成文档并提交。
- 两个引擎必须保持行为一致：测试必须验证 `HTTP_ENGINE=gin` 与 `HTTP_ENGINE=iris14` 的测试结果一致。

### 2.2 数据库：PostgreSQL 17 + pgvector

- **仅支持 PostgreSQL 17 + `pgvector`**。MySQL 已永久移除，禁止恢复、兼容或保留任何 MySQL 分支、配置与迁移。
- 数据库配置只使用以下两个 DSN 来源：
  - `database.writeDsn` / 环境变量 `DB_WRITE_DSN`：唯一写入连接。
  - `database.readDsns` / 环境变量 `DB_READ_DSNS_JSON`：JSON 字符串数组。
- **禁止按逗号拆分 DSN**，**禁止设置读写分离开关**。`DB_READ_DSNS_JSON` 必须是合法 JSON 数组（例如 `["postgres://..."]`）。
- 当读 DSN 为空、或读 DSN 与写 DSN 相同，必须**自动折叠为单连接池**。
- 仓储层默认使用 `WithPrimary(ctx)` 走主库；只有明确可容忍复制延迟的读操作才允许使用 `Read(ctx)`，并受 `maxReplicaLagBytes` 等配置约束。
- 迁移必须通过**无 hook 的 writer 连接池**执行，入口为：

```bash
cd src/server && go run ./cmd/cli migrate up|down|status
```

迁移必须在业务连接池启动之前完成；迁移代码不得依赖租户 scope 或业务 GORM 回调。

### 2.3 多租户与鉴权

- 共享表模型：所有业务表必须包含 `tenant_id BIGINT NOT NULL`，跨表关联使用**复合外键**（包含 `tenant_id`）。
- 数据隔离采用**失败即关闭（fail-closed）**的 GORM `TenantScope` 与回调机制：缺少租户上下文时必须拒绝查询/写入，不得退化为全表访问。
- 可选启用 PostgreSQL `FORCE RLS`，通过事务级 `set_config` 设置当前租户，与 GORM 层形成双重保护。
- **绝不信任外部 `X-Tenant-ID` 请求头**。租户身份必须绑定到已签名 JWT 与 Redis 会话。
- 授权采用 **Casbin v3 RBAC with Domains**，使用 `SyncedEnforcer` 并支持带版本号的热重载；权限变更必须可审计。

### 2.4 对象存储

- 统一抽象：`internal/pkg/storage.Provider`，基于 **AWS SDK Go v2 S3** 协议，兼容 MinIO / S3 / OSS / COS / R2。
- 上传流程：
  1. 服务端签发临时 key 的预签名 PUT；
  2. 客户端上传后调用 `complete-upload`，服务端校验对象并复制到**不可变的租户路径**；
  3. 临时对象由异步 GC 清理。
- 禁止业务模块直接拼接对象存储 SDK 调用，必须通过 `storage.Provider`。

### 2.5 异步任务与事件总线

- 消息基础设施：**NATS Server 2.14+ / JetStream**。
- Stream 约定：
  - `JOBS`：WorkQueue，必须启用 `AllowMsgSchedules: true`，并设置 `Nats-Schedule-TTL: never`；
  - `EVENTS`：Limits；
  - `DLQ`：Limits。
- 可靠事件投递采用 **Transactional Outbox**（`sys_outbox_events`）与 **Inbox 去重**，禁止在业务事务外直接发消息导致状态不一致。
- 任务与消费者必须幂等，失败消息进入 `DLQ` 并保留可观测信息。

---

## 3. 前端规范（React）

### 3.1 运行时与包管理

- 仅使用 **Bun**：

```bash
bun install
bun add <package>
bun add -d <package>
bun run dev
bun run build
bun run typecheck
bun run lint
bun run test
bunx <command>
```

- 禁止生成或提交 `package-lock.json`、`pnpm-lock.yaml`、`yarn.lock`。

### 3.2 应用形态：纯 SPA

- 技术栈：**Vite 8 + React 19**，纯前端 SPA。
- **不启用 SSR**，不引入 TanStack Start，不引入 SSR Query 适配包。
- 路由使用 `@tanstack/react-router`，禁止混用 React Router、Next.js Router，禁止绕过路由手动操作 `window.location.href` / `window.history.pushState`（外部链接、文件下载、跨域跳转除外）。

### 3.3 UI 与样式：Ant Design 6 唯一体系

- 唯一组件与样式体系：
  - **`antd@^6`**
  - **`@ant-design/icons@^6`**
  - **`dayjs`**
- **Tailwind CSS 已彻底移除**。禁止引入 `tailwindcss`、无头组件库（如 Radix）、`lucide-react`、`@ant-design/pro-components`、`@ant-design/v5-patch-for-react-19`，以及任何第二套完整 UI 组件库（Ant Design 之外）。
- 主题与样式：
  - 使用 Ant Design 6 原生纯 CSS Variables（`--ant-*`）；
  - 入口引入 `antd/dist/reset.css`；
  - 布局优先使用 AntD 布局原语：`Flex`、`Space`、`Row/Col`、`Layout`、`Splitter`、`Card`；
  - 业务自定义样式使用 Vite 原生 **CSS Modules（`*.module.css`）**，并消费 `--ant-*` 变量；
  - **禁止硬编码十六进制颜色**（会破坏暗色模式），必须使用 AntD token / `--ant-*` 变量。
- 图标只使用 `@ant-design/icons`，禁止混用其他线性图标库或手写常见 SVG 图标。

### 3.4 TanStack 生态取舍（强制执行）

**采用：**

| 包 | 用途 |
| --- | --- |
| `@tanstack/react-router` | 路由与 URL 状态 |
| `@tanstack/router-plugin` | 路由生成与 `autoCodeSplitting` |
| `@tanstack/react-query` | 服务端状态 |
| `@tanstack/react-virtual` | 大列表、权限列表、日志流等虚拟滚动 |
| `@tanstack/react-router-devtools` | 路由调试（仅 DEV） |
| `@tanstack/react-query-devtools` | 查询调试（仅 DEV） |

**不采用：**

- TanStack Start（与纯 SPA 定位冲突）；
- `@tanstack/react-table`（与 Ant Design 6 `Table` 能力重叠）；
- `@tanstack/react-form` 作为默认表单方案（默认使用 Ant Design 6 `Form` + `zodRule`；仅极端复杂动态表单可例外引入）；
- `@tanstack/react-store`（仍为 v0.x，客户端 UI 状态使用 Zustand v5）；
- `@tanstack/react-pacer`、`@tanstack/db`、统一 `@tanstack/react-devtools` 外壳（仍处于 v0.x alpha/beta）。

Devtools 约束：

- 仅允许在 `import.meta.env.DEV` 下通过动态 `import()` 懒加载；
- 生产构建必须零 devtools 产物。

### 3.5 四个薄业务原语与状态边界

前端只沉淀以下四个薄业务原语，其余页面必须组合这些原语与 Ant Design 6 组件：

1. `AdminLayout`：后台整体布局与导航；
2. `DataTableCard`：列表页统一容器（查询区、表格、分页、加载/错误/空状态）；
3. `FormModal / FormDrawer`：创建、编辑、详情等表单弹层（**强制选型规范**：≤ 5 个普通字段的轻短表单使用居中弹窗 `FormModal`；≥ 6 个字段，或包含多行文本/JSON 编辑器、多分组分区、动态条件字段、高度可能超过视口 70% 的中长表单一律使用右侧边抽屉 `FormDrawer`，默认宽度 `520px`，避免弹窗过高或双滚动条）；
4. `Permission`（配合 `VirtualList`）：按钮/菜单权限控制与大数据量列表。

四类状态必须严格归位，不得互相替代：

| 状态类型 | 归属 |
| --- | --- |
| URL 状态（分页、筛选、搜索、排序、当前 Tab、可分享视图） | `@tanstack/react-router` Search Params（Zod 校验） |
| 服务端状态（列表、详情、字典、权限数据等） | `@tanstack/react-query` |
| 客户端 UI 状态（侧栏、主题、编辑器工作区等） | Zustand v5（最小选择器） |
| 表单状态 | Ant Design 6 `Form` + Zod（`zodRule`） |

禁止把服务端列表复制进 Zustand；禁止用 `useEffect` 手写普通页面请求；禁止在 URL 可表达的状态上另建本地状态源。

### 3.6 API 契约与代码质量

- 后端 `src/server/docs/openapi.json` 是接口唯一真源。
- 前端 SDK 由 **Hey API** 根据该 OpenAPI 文件生成；**禁止手写重复的请求/响应类型、路径常量与 fetch 封装**。
- 生成目录不得手工修改；契约变更流程为：更新后端 OpenAPI → 重新生成 SDK → 修复 TypeScript 编译暴露的不兼容变更。
- 代码检查与格式化统一使用 **Biome**（`bun run lint` / `bun run format`）。
- 每个异步页面必须完整处理 **loading / error / empty / success / refetching** 状态，禁止只实现成功态。
- 可访问性：表单必须有关联 Label 与错误提示；图标按钮必须有可访问名称；弹窗必须有标题；不得仅用颜色表达状态；动效需尊重 `prefers-reduced-motion`。

---

## 4. 仓库结构与配置约定

```text
src/
├── server/
│   ├── cmd/
│   │   ├── server/        # HTTP 服务入口（支持 --export-openapi）
│   │   ├── cli/           # migrate 等运维命令
│   │   └── healthcheck/   # 容器健康检查
│   ├── configs/           # config.{dev,staging,prod}.yaml
│   ├── docs/              # openapi.json（生成产物，禁止手改）
│   ├── internal/
│   │   ├── transport/httpapi/
│   │   ├── modules/
│   │   └── pkg/
│   └── migrations/
└── web/                   # Vite 8 + React 19 + Ant Design 6 纯 SPA
```

- 配置加载遵循 `src/server/internal/config/config.go` 的字段定义；环境变量覆盖关系以该文件为准。
- 数据库配置只写 `database.writeDsn` 与 `database.readDsns`；环境变量只使用 `DB_WRITE_DSN` 与 `DB_READ_DSNS_JSON`。
- 本地默认环境变量模板见 `.env.example`；任何新增配置项必须同步更新配置结构体、示例文件与三套环境 YAML。

---

## 5. 交付前强制自检

### 后端

- [ ] 新代码未在 `internal/modules/`、`internal/pkg/` 中导入 `gin` 或 `iris`。
- [ ] 新路由通过 `Operation` 注册并显式声明 `Access`。
- [ ] `docs/openapi.json` 由工具生成且与代码一致，未手工修改。
- [ ] 数据库代码只使用 PostgreSQL 17 + pgvector，未出现 MySQL 分支。
- [ ] 多租户查询带 `tenant_id` 约束，未信任外部 `X-Tenant-ID`。
- [ ] 迁移可通过 `cmd/cli migrate up` 在无 hook writer 池上执行。
- [ ] `go vet ./...` 与 `go test -race ./...` 通过；`HTTP_ENGINE=gin` 与 `HTTP_ENGINE=iris14` 均通过。

### 前端

- [ ] 仅使用 Bun，无多余锁文件。
- [ ] 未引入 SSR、Tailwind CSS、无头组件库、其他图标库或第二套 UI 体系。
- [ ] 组件来自 Ant Design 6；样式使用 `--ant-*` 变量与 CSS Modules，无硬编码十六进制颜色。
- [ ] 仅使用 TanStack 白名单包；devtools 仅在 DEV 懒加载。
- [ ] 服务端状态使用 TanStack Query；URL 状态进入 Search Params；表单使用 AntD Form + Zod。
- [ ] API 类型来自 Hey API 生成，无手写重复类型。
- [ ] 依赖版本严格固定，无 `"latest"`。
- [ ] `bun run typecheck`（以及 Phase 3 启用后的 `bun run lint`、`bun run test`、`bun run build`）通过。

### 通用

- [ ] 未修改生成目录与禁止修改的文件。
- [ ] 未进行无关重构，未擅自升级依赖或替换技术栈。
- [ ] 文档、配置、CI 与代码保持一致。

---

## 6. 常用验证命令

```bash
# 后端
cd src/server && go vet ./...
cd src/server && go test -race ./...
cd src/server && go run ./cmd/server --export-openapi docs/openapi.json

# 前端
cd src/web && bun install
cd src/web && bun run typecheck

# 仓库根目录
make openapi-check
make test-server
```

> **始终记住：先查现有实现与契约，再写代码；生成物不手改；技术栈不混用；状态不越界。**
