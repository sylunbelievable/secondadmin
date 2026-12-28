# SecondAdmin v2 常用开发、契约、测试与部署命令

.PHONY: dev dev-iris dev-worker dev-deps dev-deps-down \
	migrate-up migrate-down migrate-status bootstrap \
	openapi-gen openapi-check api-sync \
	test-server test-server-integration web-dev web-lint web-test web-build test release-check \
	deploy-config deploy-deps deploy-migrate deploy-bootstrap deploy-up deploy-down deploy-logs deploy-backup

# 部署环境（staging | prod）与对应环境变量文件
DEPLOY_ENV ?= staging
ENV_FILE ?= deploy/.env.$(DEPLOY_ENV)
# 本地开发环境变量文件（缺失时回退到 .env.example）
DEV_ENV_FILE ?= .env
# Go 构建缓存目录，避免写入仓库外路径
GO_CACHE ?= $(CURDIR)/.cache/go-build
# 加载本地环境变量：优先 .env，否则使用 .env.example
DEV_ENV = set -a; if [ -f $(DEV_ENV_FILE) ]; then . $(DEV_ENV_FILE); else . .env.example; fi; set +a;
# 生产编排：按 DEPLOY_ENV 隔离 Compose 项目名，防止与本地 dev 或不同环境共用数据卷
# （如从旧版无 -p 的 deploy_* 卷升级，请先 pg_dump 备份再迁移到 secondadmin-<env>_postgres_data）
COMPOSE = docker compose -p secondadmin-$(DEPLOY_ENV) --env-file $(ENV_FILE) -f deploy/compose.yaml -f deploy/compose.$(DEPLOY_ENV).yaml
DEV_COMPOSE = docker compose -p secondadmin-dev -f deploy/docker-compose.yml

# ---------- 本地开发 ----------

# 启动本地 API（默认 Gin 引擎）
dev:
	$(DEV_ENV) cd src/server && APP_ENV=dev HTTP_ENGINE=gin GOCACHE=$(GO_CACHE) go run ./cmd/server

# 启动本地 API（Iris v14 引擎）
dev-iris:
	$(DEV_ENV) cd src/server && APP_ENV=dev HTTP_ENGINE=iris14 GOCACHE=$(GO_CACHE) go run ./cmd/server

# 启动本地异步工作进程（JetStream 消费、Outbox 中继、文件 GC）
dev-worker:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/worker

# 启动本地依赖：PG17(pgvector)、Redis 7、NATS 2.14+、本地 S3（隔离项目名 secondadmin-dev，读取 .env 端口覆盖并等待健康）
dev-deps:
	$(DEV_ENV) $(DEV_COMPOSE) up -d --wait

# 停止并移除本地依赖
dev-deps-down:
	$(DEV_ENV) $(DEV_COMPOSE) down

# 启动前端 Vite 开发服务器（http://localhost:5173）
web-dev:
	cd src/web && bun run dev

# ---------- 数据库迁移与初始化 ----------

# 执行全部向上迁移
migrate-up:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate up

# 回滚一步迁移
migrate-down:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate down

# 查看迁移状态
migrate-status:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate status

# 幂等初始化平台超管、默认租户、管理员角色与菜单/API 目录
bootstrap:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli bootstrap

# ---------- 接口契约 ----------

# 从后端路由导出 OpenAPI 3.1 文档
openapi-gen:
	cd src/server && GOCACHE=$(GO_CACHE) go run ./cmd/server --export-openapi docs/openapi.json

# 校验仓库内 OpenAPI 文档与代码导出结果一致
openapi-check:
	@tmp=$$(mktemp); trap 'rm -f "$$tmp"' EXIT; \
	cd src/server && GOCACHE=$(GO_CACHE) go run ./cmd/server --export-openapi "$$tmp"; \
	diff -u docs/openapi.json "$$tmp"

# 导出 OpenAPI 并同步生成前端 Hey API SDK
api-sync: openapi-gen
	cd src/web && bun run api:sync

# ---------- 测试与质量 ----------

# 后端单元测试（含竞态检测）
test-server:
	cd src/server && GOCACHE=$(GO_CACHE) go test -race ./...

# 后端集成测试（需设置 TEST_PG_ADMIN_DSN）
test-server-integration:
	@if [ -z "$$TEST_PG_ADMIN_DSN" ]; then \
		echo "TEST_PG_ADMIN_DSN is not set; skipping DB + vector integration tests"; \
		exit 0; \
	fi; \
	cd src/server && TEST_PG_ADMIN_DSN="$$TEST_PG_ADMIN_DSN" GOCACHE=$(GO_CACHE) go test -race -v ./internal/pkg/db/... ./internal/pkg/vector/...

# 前端 Biome 检查
web-lint:
	cd src/web && bun run lint

# 前端 Vitest 单元测试
web-test:
	cd src/web && bun run test

# 前端完整构建门禁：契约校验 + lint + 类型检查 + 测试 + 构建
web-build:
	cd src/web && bun run api:check && bun run lint && bun run typecheck && bun run test && bun run build

# 完整测试门禁：后端测试 + OpenAPI 一致性 + 前端构建
test: test-server openapi-check web-build

# 发布前检查：完整测试 + 校验 dev/staging/prod 三套 Compose 配置
release-check: test
	docker compose -f deploy/docker-compose.yml config --quiet
	docker compose --env-file deploy/.env.staging.example -f deploy/compose.yaml -f deploy/compose.staging.yaml config --quiet
	docker compose --env-file deploy/.env.prod.example -f deploy/compose.yaml -f deploy/compose.prod.yaml config --quiet

# ---------- 生产部署 ----------

# 校验当前部署环境的 Compose 配置
deploy-config:
	$(COMPOSE) config --quiet

# 仅启动有状态依赖：PostgreSQL、Redis、NATS
deploy-deps: deploy-config
	$(COMPOSE) up -d postgres redis nats

# 通过一次性 migrate 服务执行数据库迁移
deploy-migrate:
	$(COMPOSE) run --rm migrate

# 通过 bootstrap profile 初始化平台超管、默认租户与基础权限数据
deploy-bootstrap:
	$(COMPOSE) --profile bootstrap run --rm bootstrap

# 构建并启动完整生产栈（单网关入口）
deploy-up: deploy-config
	$(COMPOSE) up -d --build

# 停止并移除生产栈
deploy-down:
	$(COMPOSE) down

# 跟踪核心服务日志
deploy-logs:
	$(COMPOSE) logs -f api worker gateway

# 导出 PostgreSQL 逻辑备份到 backups/
deploy-backup:
	mkdir -p backups
	$(COMPOSE) exec -T postgres pg_dump -U secondadmin -d secondadmin -Fc > backups/secondadmin-$$(date +%Y%m%d-%H%M%S).dump
