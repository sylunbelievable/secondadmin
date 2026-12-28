# SecondAdmin v2

SecondAdmin v2 是一个企业级、多租户管理后台脚手架（`refactor/v2` 干净重建版本）：后端使用 **Go 1.27.5** 单体多入口架构，前端使用 **React 19 + Vite 8 + Ant Design 6** 纯 SPA，默认以 **Gin** 提供 HTTP 服务并可在运行时无损切换为 **Iris v14**，以 **OpenAPI 3.1 + Hey API** 保持前后端契约零漂移。

---

## 1. 项目定位与核心特性

- **双 HTTP 引擎、极薄传输层**：默认 `gin`，可通过 `HTTP_ENGINE=iris14` 切换到 Iris v14。业务模块与基础设施只依赖标准库 `net/http`，中间件只写一份并由传输层适配；所有路由通过强类型 `Operation` 注册且必须显式声明 `Access` 权限级别，注册时自动生成 OpenAPI 3.1 文档。
- **契约零漂移**：`src/server/docs/openapi.json` 是接口唯一真源，前端 SDK 由 Hey API 自动生成到 `src/web/src/api/generated/`；生成物禁止手改，CI 校验 OpenAPI 输出确定性与 SDK 漂移。
- **PostgreSQL 17 + pgvector**：仅支持 PG17 + `pgvector`。数据库配置只使用 `DB_WRITE_DSN`（唯一写库）与 `DB_READ_DSNS_JSON`（只读副本 JSON 数组），读 DSN 为空或与写 DSN 相同时自动折叠为单连接池；支持副本探活、复制延迟阈值与故障自动回退主库。
- **多租户与失败即关闭隔离**：业务表统一包含 `tenant_id` 与复合外键；GORM `TenantScope` 与回调在缺少租户上下文时拒绝查询/写入；可选启用 PostgreSQL `FORCE RLS` 与事务级 `set_config` 形成双重保护。绝不信任外部 `X-Tenant-ID` 请求头，租户身份绑定已签名 JWT 与 Redis 会话。
- **认证与授权**：JWT + Redis 会话（访问/刷新令牌、多设备上限、租户绑定、平台代理登录）；授权采用 **Casbin v3 RBAC with Domains**，使用 `SyncedEnforcer`，支持带版本号的热重载与 NATS 策略同步，权限变更可审计。
- **对象存储直传与异步回收**：统一 `storage.Provider` 抽象（AWS SDK Go v2 S3 协议），兼容 MinIO / S3 / OSS / COS / R2。服务端签发临时 key 的预签名 PUT，客户端直传后调用 `complete-upload` 校验并复制到不可变的租户路径，临时对象由 Worker 异步 GC 清理。
- **异步任务与事件总线**：基于 **NATS Server 2.14+ / JetStream**，包含 `JOBS`（WorkQueue，开启消息调度）、`EVENTS`（Limits）、`DLQ`（Limits）与 `ADVISORIES` 流；可靠投递采用 **Transactional Outbox**（`sys_outbox_events`）与 Inbox 去重，失败任务进入 `DLQ` 并支持授权重放。
- **雪花主键**：`bwmarrin/snowflake`，支持静态节点 `ID_WORKER_ID` 或 Redis 租约动态抢占（`ID_USE_REDIS_LEASE=true`），多实例部署不冲突。
- **纯 SPA 前端**：Vite 8 + React 19，**Bun 1.5+** 唯一包管理器；**Ant Design 6** + `@ant-design/icons` + `dayjs` 为唯一 UI 体系，使用原生 CSS Variables（`--ant-*`）与 CSS Modules，内置亮/暗主题，不引入第二套 UI 体系、无头组件库或 SSR；路由/服务端状态/虚拟滚动使用 **TanStack Router / Query / Virtual**（devtools 仅 DEV 懒加载），客户端界面状态使用 **Zustand 5**，校验使用 **Zod 4**，代码检查与格式化统一 **Biome 2**，测试使用 Vitest + Testing Library。
- **生产单网关部署**：`deploy/compose.yaml` + `staging`/`prod` overlay，单一 `gateway`（非特权 Nginx）同源提供 SPA 静态资源并转发 `/api/` 与 `/healthz`（`/readyz`、`/metrics` 仅限容器内网访问，公网返回 404）；内置 `observability` profile 提供 Prometheus 抓取与告警规则（可对接外部 Grafana）。
- **持续集成**：GitHub Actions 在 Go 1.27.5 与 Bun 环境下执行 `go vet`、双引擎一致性测试、OpenAPI 确定性检查、PG17 + `pgvector` + NATS + S3 集成测试、SDK 漂移校验、Biome、TypeScript、Vitest、SPA 构建及零 devtools 产物校验。

---

## 2. 整体架构与目录结构

### 2.1 架构示意

```text
本地开发：
  Vite 8 SPA (:5173) ── /api 代理 ──▶ API (:8080, gin | iris14)
                                        │
                                        ├──▶ PostgreSQL 17 + pgvector (5432)
                                        ├──▶ Redis 7 (6379，会话/缓存/雪花租约)
                                        ├──▶ NATS 2.14+ JetStream (4222)
                                        └──▶ 本地 S3 (9000)
  Worker ── JetStream 消费 / Outbox 中继 / 文件 GC

生产部署（单网关）：
  客户端 ── HTTP/HTTPS ──▶ gateway (非特权 nginx, 单一入口 HTTP_PORT)
                             ├── /                  ──▶ SPA 静态资源
                             ├── /api/              ──▶ api (:8080)
                             ├── /healthz           ──▶ 网关探活（200）
                             └── /readyz /metrics   ──▶ 对外返回 404（仅内网访问）
  api    ──▶ PostgreSQL 17 + pgvector / Redis 7 / NATS 2.14+ / S3 兼容对象存储
  worker ──▶ JetStream 消费 / Outbox 中继 / 文件 GC（同样在内网暴露 /metrics 与 /readyz）
  observability profile ──▶ Prometheus 抓取 api/worker /metrics 并加载告警规则（可对接外部 Grafana）
```

### 2.2 目录结构

```text
.
├── Makefile                           # 开发、契约、测试与部署命令
├── .env.example                       # 本地开发环境变量模板
├── AGENTS.md                          # 工程规范与 AI 编码上下文
├── src/
│   ├── server/                        # Go 1.27.5 单 module 后端
│   │   ├── cmd/
│   │   │   ├── server/                # HTTP API 入口（支持 --export-openapi）
│   │   │   ├── worker/                # JetStream 消费、Outbox 中继、文件 GC
│   │   │   ├── cli/                   # migrate up|down|status 与 bootstrap
│   │   │   └── healthcheck/           # 容器健康检查
│   │   ├── configs/                   # config.{dev,staging,prod}.yaml、casbin-model.conf
│   │   ├── docs/openapi.json          # OpenAPI 3.1 生成产物（禁止手改）
│   │   ├── internal/
│   │   │   ├── transport/httpapi/     # 双引擎极薄传输层、Operation 注册、OpenAPI 导出
│   │   │   ├── pkg/                   # db/authz/storage/queue/idgen/vector/metrics/logger/apperr
│   │   │   └── modules/               # auth/tenant/user/role/menu/api/dictionary/file/job/audit
│   │   ├── migrations/                # Goose SQL 迁移（PG17 + pgvector + FORCE RLS）
│   │   └── Dockerfile                 # 构建 server/worker/cli/healthcheck
│   └── web/                           # Vite 8 + React 19 + Ant Design 6 纯 SPA
│       ├── src/
│       │   ├── routes/                # TanStack Router 文件路由
│       │   ├── features/              # auth/dashboard/users/roles/menus/apis/dictionaries/files/jobs/logs/tenants/profile
│       │   ├── components/            # AdminLayout、DataTableCard、FormModal/FormDrawer、Permission、VirtualList、状态视图
│       │   ├── api/generated/         # Hey API 生成 SDK（禁止手改）
│       │   ├── api/client.ts          # 请求、鉴权与会话处理
│       │   ├── store/                 # Zustand 界面与主题状态
│       │   └── lib/                   # QueryClient、Zod 表单规则
│       ├── scripts/check-openapi.mjs  # 生成 SDK 只读与 operationId 校验
│       ├── openapi-ts.config.ts
│       └── Dockerfile
├── deploy/
│   ├── docker-compose.yml             # 本地依赖：PG17(pgvector)、Redis 7、NATS 2.14+、本地 S3
│   ├── compose.yaml                   # 生产单网关编排（含 migrate、bootstrap、observability profiles）
│   ├── compose.staging.yaml           # staging overlay
│   ├── compose.prod.yaml              # prod overlay
│   ├── nginx.conf                     # 单网关同源转发
│   └── .env.{staging,prod}.example    # 部署环境变量模板
└── .github/workflows/ci.yml           # CI 质量门禁
```

---

## 3. 本地快速启动（5 分钟跑通）

### 3.1 环境要求

| 工具 | 版本/说明 |
| --- | --- |
| Go | 1.27.5 |
| Bun | 1.5+（前端唯一包管理器，仓库只保留 `bun.lock`） |
| Docker | 含 Docker Compose v2 |
| Make | 可选，仓库根目录执行 |

### 3.2 准备环境变量

```bash
cp .env.example .env
```

`.env.example` 已给出本地开发默认值：`APP_ENV=dev`、`HTTP_ENGINE=gin`、`HTTP_ADDR=:8080`、`DB_WRITE_DSN`、`DB_READ_DSNS_JSON=[]`、Redis、NATS、本地 S3（MinIO）、`JWT_SECRET`、`ID_WORKER_ID` 等。按需修改即可，生产环境必须替换所有默认密钥与密码。

### 3.3 启动本地依赖

```bash
make dev-deps
```

会启动：

- PostgreSQL 17 + `pgvector`：`127.0.0.1:5432`（库/用户/密码均为 `secondadmin`）
- Redis 7：`127.0.0.1:6379`
- NATS Server 2.14+（开启 JetStream）：`127.0.0.1:4222`
- 本地 S3（MinIO，兼容协议）：`http://127.0.0.1:9000`，默认 bucket `secondadmin`

停止并清理：`make dev-deps-down`。

### 3.4 迁移与初始化

```bash
make migrate-up
make bootstrap
```

- `migrate-up` 通过 `cmd/cli migrate up` 在无 GORM hook 的 writer 连接池上执行 Goose 迁移；可用 `make migrate-status` 查看状态、`make migrate-down` 回滚一步。
- `bootstrap` 幂等创建平台超级管理员、默认租户、`tenant_admin` 角色、默认菜单树与 API 权限目录。`dev` 环境默认账号：
  - 平台超级管理员：`platform_admin` / `Platform@123456`
  - 默认租户管理员：`admin` / `Admin@123456`

  可通过 `BOOTSTRAP_PLATFORM_USER`、`BOOTSTRAP_PLATFORM_PASSWORD`、`BOOTSTRAP_TENANT_CODE`、`BOOTSTRAP_ADMIN_USER`、`BOOTSTRAP_ADMIN_PASSWORD` 覆盖；非 `dev` 环境必须显式提供不少于 12 位的强密码。

### 3.5 启动三个进程

首次运行前端前先安装依赖：

```bash
cd src/web && bun install && cd ../..
```

分别打开三个终端：

```bash
# 终端 1：后端 API（默认 Gin，:8080）
make dev
# 或切换 Iris v14
make dev-iris

# 终端 2：异步工作进程（JetStream 消费、Outbox 中继、文件 GC）
make dev-worker

# 终端 3：前端 Vite 开发服务器（http://localhost:5173，/api 代理到 127.0.0.1:8080）
make web-dev
```

打开 <http://localhost:5173> 使用上述账号登录。可访问 `http://127.0.0.1:8080/healthz`、`/readyz`、`/metrics` 检查 API 状态与指标。

---

## 4. 核心工程机制速查

### 4.1 双引擎切换与回滚

- 引擎配置项：`http.engine` / 环境变量 `HTTP_ENGINE`，仅允许 `gin`（默认）与 `iris14`。
- 本地：`make dev` 使用 `gin`，`make dev-iris` 使用 `iris14`。
- 生产：在部署环境变量中设置 `HTTP_ENGINE=iris14` 后 `make deploy-up` 重启 `api`；如需回滚，改回 `HTTP_ENGINE=gin` 再次 `make deploy-up` 即可。
- 两个引擎共享同一套 `Operation` 路由定义、标准库 `net/http` 中间件与业务逻辑，`go test -race ./...` 在两种引擎下均通过，保证切换前后行为一致。
- `internal/modules/` 与 `internal/pkg/` 禁止导入任何具体 HTTP 框架。

### 4.2 自动折叠读写分离

- 配置来源仅两个：
  - `DB_WRITE_DSN`（或 `database.writeDsn`）：唯一写库连接。
  - `DB_READ_DSNS_JSON`（或 `database.readDsns`）：JSON 字符串数组，例如 `["postgres://user:pass@replica:5432/secondadmin?sslmode=disable"]`。
- **没有独立读写分离开关**，也禁止按逗号拆分 DSN：读 DSN 为空、与写 DSN 相同或无法解析时，自动折叠为单连接池。
- 仓储层默认通过 `WithPrimary(ctx)` 走主库；只有明确容忍复制延迟的读操作才走 `Read(ctx)`，并受 `DB_MAX_REPLICA_LAG_BYTES` 阈值约束。
- 后台按 `DB_PROBE_INTERVAL` 探测副本健康与复制延迟；副本异常或延迟超阈值时自动摘除并回退主库，恢复后自动重新纳入。可通过 `DB_ENABLE_RLS=true` 启用 `FORCE RLS` 双重隔离。
- 迁移始终走 writer 连接池：`make migrate-up` / `make migrate-down` / `make migrate-status`。

### 4.3 契约同步流程（OpenAPI 3.1 + Hey API）

```bash
# 1. 修改后端 Operation（internal/modules/... 与 cmd/server/operations.go）
# 2. 重新导出 OpenAPI 3.1 文档并同步前端 SDK
make api-sync

# 等价于：
#   make openapi-gen
#   cd src/web && bun run api:sync

# 3. 校验仓库内 OpenAPI 与代码导出一致（CI 同款）
make openapi-check
```

- `make openapi-gen`：`go run ./cmd/server --export-openapi docs/openapi.json`。
- `cd src/web && bun run api:sync`：执行 `api:generate`（Hey API 读取 `../server/docs/openapi.json` 重新生成 `src/web/src/api/generated/`）与 `api:check`（校验 `operationId` 唯一、路径合法、生成目录文件均带生成头）。
- `src/server/docs/openapi.json` 与 `src/web/src/api/generated/` 均为生成产物，禁止手工修改；接口变更后必须重新生成并提交。
- `make test` 已包含 `openapi-check`，`make web-build` 已包含 `bun run api:check`。

### 4.4 生产单网关 Compose 部署

部署文件：`deploy/compose.yaml` + `deploy/compose.staging.yaml` / `deploy/compose.prod.yaml` overlay，环境变量文件为 `deploy/.env.staging` / `deploy/.env.prod`（从对应 `.example` 复制，替换强随机密码与 `JWT_SECRET`）。默认 `DEPLOY_ENV=staging`，可传 `DEPLOY_ENV=prod` 切换。

拓扑：仅 **单一 `gateway`（非特权 Nginx）** 对外暴露 `HTTP_PORT`（默认 `8080`），同源托管前端 SPA 静态资源并转发 `/api/` 到内部 `api`（`/readyz` 与 `/metrics` 对外返回 404，仅限容器内网直接访问）；内部包含 `api`、`worker`、`postgres`（PG17 + `pgvector`）、`redis`、`nats`；`local-s3` profile 可按需启动内置 Silo 对象存储，`migrate` 为一次性迁移服务，`bootstrap` 位于 `bootstrap` profile，`observability` profile 提供 Prometheus 抓取与告警规则（可对接外部 Grafana 展示）。

常用命令：

```bash
make deploy-config      # 校验当前 DEPLOY_ENV 的 Compose 配置（按 -p secondadmin-$(DEPLOY_ENV) 隔离数据卷）
make deploy-deps        # 仅启动 postgres、redis、nats
make deploy-migrate     # 通过 migrate 服务执行数据库迁移
make deploy-bootstrap   # 通过 bootstrap profile 初始化平台超管、默认租户与基础数据
make deploy-up          # 构建并启动完整生产栈
make deploy-logs        # 跟踪 api、worker、gateway 日志
make deploy-down        # 停止并移除
make deploy-backup      # pg_dump 备份到 backups/
```

可观测性：`observability` profile 中的 Prometheus 抓取内部 `api:8080/metrics` 与 `worker:8081/metrics` 并加载 `deploy/alerts.yml`（可接入外部 Grafana），覆盖 HTTP 请求量与延迟（`secondadmin_http_requests_total`、`secondadmin_http_request_duration_seconds`）、副本健康/延迟/回退（`secondadmin_db_replica_*`）、连接池（`secondadmin_db_pool_*`）、Outbox 积压（`secondadmin_queue_outbox_pending_events`，API 与 Worker 独立采样）与 Worker 存活告警（`SecondAdminWorkerDown`）。

常用故障演练与排查：

```bash
# 探针检查：公网网关仅暴露 /healthz；/readyz 与 /metrics 对外隐藏，需在内网/容器内检查
curl -fsS http://127.0.0.1:${HTTP_PORT:-8080}/healthz
docker compose -p secondadmin-staging --env-file deploy/.env.staging -f deploy/compose.yaml exec -T api /app/healthcheck
docker compose -p secondadmin-staging --env-file deploy/.env.staging -f deploy/compose.yaml exec -T worker /app/healthcheck

# 引擎热切与回滚：通过环境变量切换 HTTP_ENGINE=iris14|gin 并重建 api 容器
HTTP_ENGINE=iris14 DEPLOY_ENV=staging make deploy-up
HTTP_ENGINE=gin DEPLOY_ENV=staging make deploy-up

# 只读副本故障演练：停止/延迟副本后观察
# secondadmin_db_replica_healthy 归零、secondadmin_db_replica_fallback_total 增长，读请求自动回退主库

# 队列与 Outbox 演练：停止 nats 后验证 api /app/healthcheck 保持健康且业务写入落入 sys_outbox_events，
# 此时 API 侧 secondadmin_queue_outbox_pending_events 指标上升；恢复 nats 后 Worker 自动排空补发，
# 失败/死信任务可在后台“异步任务”页执行授权重放（POST /api/v1/jobs/:id/replay）

# 迁移与备份
make migrate-status
make deploy-backup
```

### 4.5 单租户退化模式（无多租户需求的项目）

当某个新项目仅服务单一组织（无需多租户 SaaS）时，**无需删改任何数据库表结构、外键或 RLS 策略**，只需在 `.env` 或部署环境变量中启用单租户退化模式：

```env
TENANCY_MODE=single
AUTH_SINGLE_TENANT_CODE=default
```

启用后的行为变化：

- **后端登录**：`POST /api/v1/auth/login` 自动绑定到 `AUTH_SINGLE_TENANT_CODE` 指定的唯一租户（默认 `default`，即 `make bootstrap` 初始化的租户），禁止传其他租户编码登录；`GET /api/v1/system/ping` 返回 `tenancyMode: "single"`。
- **前端体验**：登录页自动隐藏「租户编码」输入框与「平台控制面登录」Tab，变为标准「用户名 + 密码」登录页；顶部面包屑显示「管理后台」而非「租户空间」；工作台与个人中心自动隐藏租户名、租户编码与套餐信息。
- **底层运维入口保留**：如需维护菜单目录、接口目录或全局平台定时任务，运维/开发人员仍可直接访问隐藏地址 `/login?mode=platform` 登录平台控制面。
- **平滑演进**：未来业务如升级为多租户 SaaS，只需将 `TENANCY_MODE` 切回 `multi` 即可立即启用完整多租户隔离，无需迁移表结构。

---

## 5. 质量校验与常用 Makefile 目标

| 目标 | 说明 |
| --- | --- |
| `make dev` / `make dev-iris` | 启动本地 API（Gin / Iris v14） |
| `make dev-worker` | 启动本地异步工作进程 |
| `make dev-deps` / `make dev-deps-down` | 启动 / 停止本地依赖（PG17、Redis、NATS、S3） |
| `make web-dev` | 启动 Vite 开发服务器 |
| `make migrate-up` / `migrate-down` / `migrate-status` | Goose 迁移操作 |
| `make bootstrap` | 幂等初始化基础数据 |
| `make openapi-gen` | 导出 OpenAPI 3.1 文档 |
| `make openapi-check` | 校验 OpenAPI 文档与代码一致 |
| `make api-sync` | 导出 OpenAPI 并同步生成前端 SDK |
| `make test-server` | 后端 `go test -race ./...` |
| `make test-server-integration` | 后端 DB/vector 集成测试（需 `TEST_PG_ADMIN_DSN`） |
| `make web-lint` / `web-test` / `web-build` | 前端 Biome / Vitest / 完整构建门禁 |
| `make test` | `test-server` + `openapi-check` + `web-build` |
| `make release-check` | `test` + 校验 dev/staging/prod 三套 Compose 配置 |
| `make deploy-*` | 生产配置校验、依赖、迁移、初始化、部署、日志、备份 |

提交前建议至少执行：

```bash
make test
make release-check
```

更多工程约束（代码注释、分层边界、前端状态归属、可访问性等）见 [AGENTS.md](./AGENTS.md)。

---

## 6. 开源协议

本项目基于 [Apache License 2.0](./LICENSE) 开源，版权归属说明见 [NOTICE](./NOTICE)。
