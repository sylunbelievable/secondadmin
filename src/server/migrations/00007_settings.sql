-- +goose Up
-- 租户级与平台级 KV 系统参数配置表，支持类型校验、敏感值脱敏与 FORCE RLS 作用域隔离。
CREATE TABLE sys_settings (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    scope TEXT NOT NULL CHECK (scope IN ('platform', 'tenant')),
    tenant_id BIGINT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    group_name TEXT NOT NULL DEFAULT 'general' CHECK (length(trim(group_name)) > 0),
    key TEXT NOT NULL CHECK (length(trim(key)) > 0),
    name TEXT NOT NULL CHECK (length(trim(name)) > 0),
    value_type TEXT NOT NULL DEFAULT 'string' CHECK (value_type IN ('string', 'number', 'boolean', 'json')),
    value TEXT NOT NULL DEFAULT '',
    is_secret BOOLEAN NOT NULL DEFAULT false,
    description TEXT NOT NULL DEFAULT '',
    updated_by BIGINT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((scope = 'platform' AND tenant_id IS NULL) OR (scope = 'tenant' AND tenant_id IS NOT NULL))
);

-- 租户 ID 为正整数，平台级参数独占 0 空间保证同作用域下参数键唯一。
CREATE UNIQUE INDEX uq_sys_settings_scope_key ON sys_settings (COALESCE(tenant_id, 0), key);
CREATE INDEX idx_sys_settings_group ON sys_settings (scope, tenant_id, group_name, key);

-- 强制行级安全策略：租户参数需绑定 app.tenant_id，平台参数需显式开启 app.platform_scope = 'on'。
ALTER TABLE sys_settings ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_settings FORCE ROW LEVEL SECURITY;
CREATE POLICY scope_isolation ON sys_settings
    USING (
        (scope = 'tenant' AND tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
        OR (scope = 'platform' AND tenant_id IS NULL AND current_setting('app.platform_scope', true) = 'on')
    )
    WITH CHECK (
        (scope = 'tenant' AND tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
        OR (scope = 'platform' AND tenant_id IS NULL AND current_setting('app.platform_scope', true) = 'on')
    );

-- +goose Down
DROP TABLE sys_settings;
