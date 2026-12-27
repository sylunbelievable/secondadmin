-- +goose Up

-- 全局租户目录，策略版本用于权限缓存失效。
CREATE TABLE sys_tenants (
    session_version BIGINT NOT NULL DEFAULT 1,
    id BIGINT PRIMARY KEY CHECK (id > 0),
    code TEXT NOT NULL UNIQUE CHECK (code = lower(code) AND length(trim(code)) > 0),
    name TEXT NOT NULL,
    status SMALLINT NOT NULL DEFAULT 1,
    plan TEXT NOT NULL DEFAULT 'standard',
    quota JSONB NOT NULL DEFAULT '{}'::jsonb,
    expires_at TIMESTAMPTZ,
    policy_version BIGINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 平台管理员独立于租户用户。
CREATE TABLE sys_platform_admins (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    status SMALLINT NOT NULL DEFAULT 1,
    password_changed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 平台操作审计保留目标用户标识。
CREATE TABLE sys_platform_audit_logs (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    actor_id BIGINT NOT NULL REFERENCES sys_platform_admins(id) ON DELETE RESTRICT,
    action TEXT NOT NULL,
    target_tenant_id BIGINT REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    subject_user_id BIGINT,
    reason TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 按管理员追溯近期操作。
CREATE INDEX idx_sys_platform_audit_actor ON sys_platform_audit_logs (actor_id, created_at DESC);

-- 按目标租户追溯平台操作。
CREATE INDEX idx_sys_platform_audit_target ON sys_platform_audit_logs (target_tenant_id, created_at DESC);

-- 全局菜单树。
CREATE TABLE sys_menus (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    parent_id BIGINT REFERENCES sys_menus(id) ON DELETE RESTRICT,
    code TEXT NOT NULL UNIQUE,
    name TEXT NOT NULL,
    type SMALLINT NOT NULL DEFAULT 1,
    path TEXT NOT NULL DEFAULT '',
    component TEXT NOT NULL DEFAULT '',
    icon TEXT NOT NULL DEFAULT '',
    permission TEXT NOT NULL DEFAULT '',
    sort INT NOT NULL DEFAULT 0,
    visible BOOLEAN NOT NULL DEFAULT true,
    status SMALLINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- 按顺序加载子菜单。
CREATE INDEX idx_sys_menus_parent ON sys_menus (parent_id, sort);

-- 全局接口按方法和路径唯一标识。
CREATE TABLE sys_apis (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    code TEXT NOT NULL UNIQUE,
    group_name TEXT NOT NULL DEFAULT '',
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status SMALLINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (method, path)
);

-- 用户名在租户内唯一，租户与主键的组合供关联表引用。
CREATE TABLE sys_users (
    session_version BIGINT NOT NULL DEFAULT 1,
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    username TEXT NOT NULL,
    password_hash TEXT NOT NULL,
    display_name TEXT NOT NULL DEFAULT '',
    email TEXT NOT NULL DEFAULT '',
    phone TEXT NOT NULL DEFAULT '',
    status SMALLINT NOT NULL DEFAULT 1,
    password_changed_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_login_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, username)
);

-- 角色编码在租户内唯一。
CREATE TABLE sys_roles (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    code TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status SMALLINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, code)
);

-- 两个复合外键确保用户和角色同属当前租户。
CREATE TABLE sys_user_roles (
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    user_id BIGINT NOT NULL,
    role_id BIGINT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, user_id, role_id),
    FOREIGN KEY (tenant_id, user_id) REFERENCES sys_users(tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, role_id) REFERENCES sys_roles(tenant_id, id) ON DELETE RESTRICT
);

-- 支持按角色反查用户和删除前的外键检查。
CREATE INDEX idx_sys_user_roles_role ON sys_user_roles (tenant_id, role_id);

-- 复合外键限定本租户角色，菜单引用全局目录。
CREATE TABLE sys_role_menus (
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    role_id BIGINT NOT NULL,
    menu_id BIGINT NOT NULL REFERENCES sys_menus(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, role_id, menu_id),
    FOREIGN KEY (tenant_id, role_id) REFERENCES sys_roles(tenant_id, id) ON DELETE CASCADE
);

-- 支持全局菜单删除前检查授权引用。
CREATE INDEX idx_sys_role_menus_menu ON sys_role_menus (menu_id);

-- 复合外键限定本租户角色，接口引用全局目录。
CREATE TABLE sys_role_apis (
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    role_id BIGINT NOT NULL,
    api_id BIGINT NOT NULL REFERENCES sys_apis(id) ON DELETE RESTRICT,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, role_id, api_id),
    FOREIGN KEY (tenant_id, role_id) REFERENCES sys_roles(tenant_id, id) ON DELETE CASCADE
);

-- 支持全局接口删除前检查授权引用。
CREATE INDEX idx_sys_role_apis_api ON sys_role_apis (api_id);

-- 字典编码在租户内唯一。
CREATE TABLE sys_dictionaries (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    code TEXT NOT NULL,
    name TEXT NOT NULL,
    description TEXT NOT NULL DEFAULT '',
    status SMALLINT NOT NULL DEFAULT 1,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, code)
);

-- 复合外键禁止字典项挂到其他租户的字典。
CREATE TABLE sys_dictionary_items (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    dictionary_id BIGINT NOT NULL,
    label TEXT NOT NULL,
    value TEXT NOT NULL,
    sort INT NOT NULL DEFAULT 0,
    status SMALLINT NOT NULL DEFAULT 1,
    remark TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id),
    UNIQUE (tenant_id, dictionary_id, value),
    FOREIGN KEY (tenant_id, dictionary_id) REFERENCES sys_dictionaries(tenant_id, id) ON DELETE RESTRICT
);

-- 登录记录保留用户标识，允许未知用户登录失败。
CREATE TABLE sys_login_logs (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    user_id BIGINT,
    username TEXT NOT NULL,
    status SMALLINT NOT NULL,
    message TEXT NOT NULL DEFAULT '',
    client_ip TEXT NOT NULL DEFAULT '',
    user_agent TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id)
);

-- 租户操作记录保留平台代操作人标识。
CREATE TABLE sys_operation_logs (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    tenant_id BIGINT NOT NULL REFERENCES sys_tenants(id) ON DELETE RESTRICT,
    user_id BIGINT,
    username TEXT NOT NULL DEFAULT '',
    method TEXT NOT NULL,
    path TEXT NOT NULL,
    route_pattern TEXT NOT NULL DEFAULT '',
    status_code INT NOT NULL,
    duration_ms BIGINT NOT NULL DEFAULT 0,
    client_ip TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '',
    actor_platform_admin_id BIGINT,
    detail JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (tenant_id, id)
);

-- 按租户和时间倒序分页检索日志。
CREATE INDEX idx_sys_login_logs_recent ON sys_login_logs (tenant_id, created_at DESC, id DESC);

-- 按租户和时间倒序分页检索日志。
CREATE INDEX idx_sys_operation_logs_recent ON sys_operation_logs (tenant_id, created_at DESC, id DESC);

-- 强制表所有者也遵守租户隔离。事务未设置租户或设置已清空时，禁止读取和写入。
ALTER TABLE sys_users ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_users FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_users
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_roles FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_roles
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_user_roles ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_user_roles FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_user_roles
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_role_menus ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_role_menus FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_role_menus
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_role_apis ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_role_apis FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_role_apis
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_dictionaries ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_dictionaries FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_dictionaries
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_dictionary_items ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_dictionary_items FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_dictionary_items
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_login_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_login_logs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_login_logs
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

ALTER TABLE sys_operation_logs ENABLE ROW LEVEL SECURITY;
ALTER TABLE sys_operation_logs FORCE ROW LEVEL SECURITY;
CREATE POLICY tenant_isolation ON sys_operation_logs
    USING (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.tenant_id', true), '')::bigint);

-- +goose Down
-- 按外键依赖逆序删除，随表清理策略和索引。
DROP TABLE sys_operation_logs;
DROP TABLE sys_login_logs;
DROP TABLE sys_dictionary_items;
DROP TABLE sys_dictionaries;
DROP TABLE sys_role_apis;
DROP TABLE sys_role_menus;
DROP TABLE sys_user_roles;
DROP TABLE sys_roles;
DROP TABLE sys_users;
DROP TABLE sys_apis;
DROP TABLE sys_menus;
DROP TABLE sys_platform_audit_logs;
DROP TABLE sys_platform_admins;
DROP TABLE sys_tenants;
