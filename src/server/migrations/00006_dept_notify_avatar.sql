-- +goose Up

-- 租户部门树，使用物化路径 ancestors 支持 O(log N) 查询本部门及全部子部门成员。
CREATE TABLE sys_departments (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    parent_id BIGINT NULL,
    ancestors TEXT NOT NULL DEFAULT '0',
    code TEXT NOT NULL CHECK (length(trim(code)) > 0),
    name TEXT NOT NULL CHECK (length(trim(name)) > 0),
    leader_user_id BIGINT NULL,
    phone TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    sort INT NOT NULL DEFAULT 0,
    status SMALLINT NOT NULL DEFAULT 1 CHECK (status IN (1, 2)),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, code),
    FOREIGN KEY (tenant_id, parent_id) REFERENCES sys_departments(tenant_id, id) ON DELETE RESTRICT,
    FOREIGN KEY (tenant_id, leader_user_id) REFERENCES sys_users(tenant_id, id) ON DELETE SET NULL (leader_user_id)
);

-- 支持按父节点排序加载部门树及按物化路径前缀检索子树。
CREATE INDEX idx_sys_departments_parent ON sys_departments (tenant_id, parent_id, sort, id);
CREATE INDEX idx_sys_departments_ancestors ON sys_departments (tenant_id, ancestors text_pattern_ops);

-- 为租户用户增加单部门归属与多类型头像配置（image/icon/text）；为平台管理员增加头像配置。
ALTER TABLE sys_users
    ADD COLUMN dept_id BIGINT NULL,
    ADD COLUMN avatar JSONB NOT NULL DEFAULT '{}'::jsonb;

ALTER TABLE sys_users
    ADD CONSTRAINT fk_sys_users_tenant_dept
    FOREIGN KEY (tenant_id, dept_id) REFERENCES sys_departments(tenant_id, id) ON DELETE RESTRICT;

CREATE INDEX idx_sys_users_dept ON sys_users (tenant_id, dept_id);

ALTER TABLE sys_platform_admins
    ADD COLUMN avatar JSONB NOT NULL DEFAULT '{}'::jsonb;

-- 租户个人消息通知与待办收件箱，支持常规通知、紧急提醒、普通待办与带倒计时的 SLA 待办。
CREATE TABLE sys_notifications (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    user_id BIGINT NOT NULL,
    sender_user_id BIGINT NULL,
    category TEXT NOT NULL CHECK (category IN ('system', 'alert', 'todo', 'countdown_todo')),
    priority TEXT NOT NULL DEFAULT 'normal' CHECK (priority IN ('low', 'normal', 'high', 'urgent')),
    title TEXT NOT NULL CHECK (length(trim(title)) > 0),
    content TEXT NOT NULL DEFAULT '',
    biz_type TEXT NOT NULL DEFAULT '',
    biz_id TEXT NOT NULL DEFAULT '',
    action_url TEXT NOT NULL DEFAULT '',
    meta JSONB NOT NULL DEFAULT '{}'::jsonb,
    dedup_key TEXT NULL,
    is_read BOOLEAN NOT NULL DEFAULT false,
    read_at TIMESTAMPTZ NULL,
    todo_status TEXT NOT NULL DEFAULT 'none' CHECK (todo_status IN ('none', 'pending', 'done', 'dismissed')),
    due_at TIMESTAMPTZ NULL,
    remind_at TIMESTAMPTZ NULL,
    completed_at TIMESTAMPTZ NULL,
    archived_at TIMESTAMPTZ NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    CHECK ((category IN ('todo', 'countdown_todo') AND todo_status <> 'none') OR (category IN ('system', 'alert') AND todo_status = 'none')),
    CHECK (category <> 'countdown_todo' OR due_at IS NOT NULL),
    FOREIGN KEY (tenant_id, user_id) REFERENCES sys_users(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, sender_user_id) REFERENCES sys_users(tenant_id, id) ON DELETE SET NULL (sender_user_id)
);

-- 按用户收件箱倒序分页、未读与待办统计、倒计时截止时间及业务防重键建索引。
CREATE INDEX idx_sys_notifications_inbox ON sys_notifications (tenant_id, user_id, created_at DESC, id DESC) WHERE archived_at IS NULL;
CREATE INDEX idx_sys_notifications_unread ON sys_notifications (tenant_id, user_id, priority, due_at) WHERE archived_at IS NULL AND (is_read = false OR todo_status = 'pending');
CREATE UNIQUE INDEX uq_sys_notifications_dedup ON sys_notifications (tenant_id, user_id, dedup_key) WHERE dedup_key IS NOT NULL;

-- 强制行级安全策略：未绑定 app.tenant_id 时拒绝任何读写。
ALTER TABLE sys_departments ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_departments FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_departments
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_notifications ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_notifications FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_notifications
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

-- +goose Down
DROP TABLE sys_notifications;
ALTER TABLE sys_platform_admins DROP COLUMN avatar;
DROP INDEX idx_sys_users_dept;
ALTER TABLE sys_users DROP CONSTRAINT fk_sys_users_tenant_dept;
ALTER TABLE sys_users DROP COLUMN avatar;
ALTER TABLE sys_users DROP COLUMN dept_id;
DROP TABLE sys_departments;
