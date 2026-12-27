-- +goose Up

-- 文件复合外键限制所有者必须属于同一租户。
CREATE TABLE sys_files (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    owner_id BIGINT NOT NULL,
    biz_code TEXT,
    provider TEXT NOT NULL,
    bucket TEXT NOT NULL,
    object_key TEXT NOT NULL UNIQUE,
    temp_key TEXT NOT NULL DEFAULT '',
    version_id TEXT NOT NULL DEFAULT '',
    original_name TEXT NOT NULL DEFAULT '',
    expected_size BIGINT NOT NULL CHECK (expected_size >= 0),
    actual_size BIGINT NOT NULL DEFAULT 0 CHECK (actual_size >= 0),
    mime_type TEXT NOT NULL DEFAULT '',
    checksum_sha256 TEXT NOT NULL DEFAULT '',
    etag TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN ('pending','ready','deleted','failed')),
    expires_at TIMESTAMPTZ,
    deleted_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, owner_id) REFERENCES sys_users(tenant_id, id) ON DELETE RESTRICT
);

-- 软删除后可复用租户内的业务编码。
CREATE UNIQUE INDEX uq_sys_files_tenant_biz_code ON sys_files(tenant_id, biz_code) WHERE biz_code IS NOT NULL AND deleted_at IS NULL;

-- 按状态扫描过期文件以便回收。
CREATE INDEX idx_sys_files_gc ON sys_files (status, expires_at);

-- 按租户和所有者查询文件。
CREATE INDEX idx_sys_files_owner ON sys_files (tenant_id, owner_id);

-- 发件箱同时承载平台和租户事件，供投递器统一扫描。
CREATE TABLE sys_outbox_events (
    id UUID PRIMARY KEY,
    tenant_id BIGINT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    subject TEXT NOT NULL,
    payload JSONB NOT NULL,
    headers JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    attempts INT NOT NULL DEFAULT 0,
    lease_id UUID,
    lease_until TIMESTAMPTZ,
    published_at TIMESTAMPTZ,
    last_error TEXT NOT NULL DEFAULT ''
);

-- 仅按可投递时间检索尚未发布的事件。
CREATE INDEX idx_sys_outbox_events_pending ON sys_outbox_events (available_at, id) WHERE published_at IS NULL;

-- 同租户同类任务按幂等键去重，原任务删除时清空重放来源。
CREATE TABLE sys_async_jobs (
    id UUID PRIMARY KEY,
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    kind TEXT NOT NULL,
    idem_key TEXT NOT NULL,
    status TEXT NOT NULL CHECK (status IN ('pending','running','succeeded','failed','dead_letter')),
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    attempts INT NOT NULL DEFAULT 0,
    stream_seq BIGINT NOT NULL DEFAULT 0,
    last_error TEXT NOT NULL DEFAULT '',
    replay_of UUID,
    UNIQUE (tenant_id, id),
    FOREIGN KEY (tenant_id, replay_of) REFERENCES sys_async_jobs(tenant_id, id) ON DELETE SET NULL (replay_of),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, kind, idem_key)
);

-- 每个来源最多保留一个在途或成功的重放任务。
CREATE UNIQUE INDEX uq_sys_async_jobs_active_replay ON sys_async_jobs (tenant_id, replay_of)
    WHERE replay_of IS NOT NULL AND status IN ('pending', 'running', 'succeeded');

-- 收件箱按消费者与事件标识去重，兼容平台事件。
CREATE TABLE sys_inbox_events (
    consumer TEXT NOT NULL,
    event_id UUID NOT NULL,
    tenant_id BIGINT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    processed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (consumer, event_id)
);

-- 强制表所有者也遵守租户隔离。事务未设置租户或设置已清空时，禁止读取和写入。
ALTER TABLE sys_files ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_files FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_files
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_async_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_async_jobs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_async_jobs
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

-- +goose Down
-- 按外键依赖逆序删除，随表清理策略和索引。
DROP TABLE sys_inbox_events;
DROP TABLE sys_async_jobs;
DROP TABLE sys_outbox_events;
DROP TABLE sys_files;
