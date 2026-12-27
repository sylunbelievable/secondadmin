-- +goose Up
-- 增量迁移：为异步任务重放增加部分唯一索引，确保同一失败源最多仅有一个在途或已成功的后继任务。
CREATE UNIQUE INDEX IF NOT EXISTS uq_sys_async_jobs_active_replay
    ON sys_async_jobs (tenant_id, replay_of)
    WHERE replay_of IS NOT NULL AND status IN ('pending', 'running', 'succeeded');

-- +goose Down
DROP INDEX IF EXISTS uq_sys_async_jobs_active_replay;
