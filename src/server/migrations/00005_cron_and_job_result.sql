-- +goose Up
-- 保存异步任务的结构化结果，旧任务默认没有输出。
ALTER TABLE sys_async_jobs ADD COLUMN result JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 平台任务不属于任何租户，租户任务必须绑定有效租户。
CREATE TABLE sys_cron_jobs (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    scope TEXT NOT NULL CHECK (scope IN ('platform', 'tenant')),
    tenant_id BIGINT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    code TEXT NOT NULL,
    name TEXT NOT NULL,
    kind TEXT NOT NULL,
    cron_expr TEXT NOT NULL,
    timezone TEXT NOT NULL DEFAULT 'Asia/Shanghai',
    payload JSONB NOT NULL DEFAULT '{}'::jsonb,
    enabled BOOLEAN NOT NULL DEFAULT true,
    trigger_now BOOLEAN NOT NULL DEFAULT false,
    last_run_at TIMESTAMPTZ,
    next_run_at TIMESTAMPTZ NOT NULL,
    last_job_id UUID,
    last_status TEXT NOT NULL DEFAULT 'idle' CHECK (last_status IN ('idle','enqueued','running','succeeded','failed')),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((scope = 'platform' AND tenant_id IS NULL) OR (scope = 'tenant' AND tenant_id IS NOT NULL))
);

-- 租户编号为正，平台编码独占零值空间。手动触发允许停用的任务执行一次。
CREATE UNIQUE INDEX uq_sys_cron_jobs_scope_code ON sys_cron_jobs (COALESCE(tenant_id, 0), code);
CREATE INDEX idx_sys_cron_jobs_due ON sys_cron_jobs (next_run_at, id) WHERE enabled = true;
CREATE INDEX idx_sys_cron_jobs_trigger ON sys_cron_jobs (id) WHERE trigger_now = true;

-- 两种作用域均须在事务内显式开启，未绑定时禁止读写。
ALTER TABLE sys_cron_jobs ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_cron_jobs FORCE ROW LEVEL SECURITY;
CREATE POLICY scope_isolation ON sys_cron_jobs
    USING (
        (scope = 'tenant' AND tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
        OR (scope = 'platform' AND tenant_id IS NULL AND current_setting('app.platform_scope', true) = 'on')
    )
    WITH CHECK (
        (scope = 'tenant' AND tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
        OR (scope = 'platform' AND tenant_id IS NULL AND current_setting('app.platform_scope', true) = 'on')
    );

-- +goose Down
-- 回退调度表及其策略、索引，并移除任务结果。
DROP TABLE sys_cron_jobs;
ALTER TABLE sys_async_jobs DROP COLUMN result;
