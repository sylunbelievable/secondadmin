.PHONY: dev dev-iris dev-worker dev-deps migrate-up migrate-down migrate-status bootstrap openapi-gen openapi-check test-server test-server-integration web-dev web-build test release-check deploy-config deploy-deps deploy-migrate deploy-up deploy-down deploy-logs deploy-backup

DEPLOY_ENV ?= staging
ENV_FILE ?= deploy/.env.$(DEPLOY_ENV)
DEV_ENV_FILE ?= .env
GO_CACHE ?= $(CURDIR)/.cache/go-build
HTTP_ENGINE ?= gin
DEV_ENV = set -a; if [ -f $(DEV_ENV_FILE) ]; then . $(DEV_ENV_FILE); else . .env.example; fi; set +a;
COMPOSE = docker compose --env-file $(ENV_FILE) -f deploy/compose.yaml -f deploy/compose.$(DEPLOY_ENV).yaml

dev:
	$(DEV_ENV) cd src/server && APP_ENV=dev HTTP_ENGINE=$${HTTP_ENGINE:-$(HTTP_ENGINE)} GOCACHE=$(GO_CACHE) go run ./cmd/server

dev-iris:
	$(DEV_ENV) cd src/server && APP_ENV=dev HTTP_ENGINE=iris14 GOCACHE=$(GO_CACHE) go run ./cmd/server

dev-worker:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/worker

dev-deps:
	docker compose -f deploy/docker-compose.yml up -d postgres redis

migrate-up:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate up

migrate-down:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate down

migrate-status:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate status

bootstrap:
	$(DEV_ENV) cd src/server && APP_ENV=dev GOCACHE=$(GO_CACHE) go run ./cmd/cli bootstrap

openapi-gen:
	cd src/server && GOCACHE=$(GO_CACHE) go run ./cmd/server --export-openapi docs/openapi.json

openapi-check:
	@tmp=$$(mktemp); trap 'rm -f "$$tmp"' EXIT; \
	cd src/server && GOCACHE=$(GO_CACHE) go run ./cmd/server --export-openapi "$$tmp"; \
	diff -u docs/openapi.json "$$tmp"

test-server:
	cd src/server && GOCACHE=$(GO_CACHE) go test -race ./...

test-server-integration:
	@if [ -z "$$TEST_PG_ADMIN_DSN" ]; then \
		echo "TEST_PG_ADMIN_DSN is not set; skipping DB + vector integration tests"; \
		exit 0; \
	fi; \
	cd src/server && TEST_PG_ADMIN_DSN="$$TEST_PG_ADMIN_DSN" GOCACHE=$(GO_CACHE) go test -race -v ./internal/pkg/db/... ./internal/pkg/vector/...

web-dev:
	cd src/web && bun run dev

web-lint:
	cd src/web && bun run lint

web-test:
	cd src/web && bun run test

web-build:
	cd src/web && bun run api:check && bun run lint && bun run typecheck && bun run test && bun run build

test: test-server web-build

release-check: test
	docker compose --env-file deploy/.env.staging.example -f deploy/compose.yaml -f deploy/compose.staging.yaml config --quiet
	docker compose --env-file deploy/.env.prod.example -f deploy/compose.yaml -f deploy/compose.prod.yaml config --quiet

deploy-config:
	$(COMPOSE) config --quiet

deploy-deps: deploy-config
	$(COMPOSE) up -d postgres redis

deploy-migrate:
	set -a; . $(ENV_FILE); set +a; cd src/server && \
		DB_WRITE_DSN="$${DB_WRITE_DSN:-postgres://secondadmin:$$POSTGRES_PASSWORD@127.0.0.1:$${POSTGRES_PORT:-5432}/secondadmin?sslmode=disable}" \
		GOCACHE=$(GO_CACHE) go run ./cmd/cli migrate up

deploy-up: deploy-config
	$(COMPOSE) up -d --build

deploy-down:
	$(COMPOSE) down

deploy-logs:
	$(COMPOSE) logs -f api web gateway

deploy-backup:
	mkdir -p backups
	$(COMPOSE) exec -T postgres pg_dump -U secondadmin -d secondadmin -Fc > backups/secondadmin-$$(date +%Y%m%d-%H%M%S).dump
