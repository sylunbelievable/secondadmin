package auth_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/redis/go-redis/v9"
	"golang.org/x/crypto/bcrypt"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/tenant"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/user"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestAuthParity 在独立的临时数据库和 Redis 上验证两种引擎的相同行为。
func TestAuthParity(t *testing.T) {
	dsn, addr := os.Getenv("AUTH_TEST_DSN"), os.Getenv("AUTH_TEST_REDIS")
	if dsn == "" || addr == "" {
		t.Skip("需要 AUTH_TEST_DSN 和 AUTH_TEST_REDIS 指向临时实例")
	}
	ctx := t.Context()
	check(t, db.Migrate(ctx, dsn, "up"))
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, MaxIdleConnections: 3, EnableRLS: true})
	check(t, err)
	defer d.Close()
	r := redis.NewClient(&redis.Options{Addr: addr})
	defer r.Close()
	ids, err := idgen.NewStatic(1)
	check(t, err)
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			exercise(t, d, r, ids, engine)
		})
	}
}

type result struct {
	auth.Tokens
	ID            string         `json:"id"`
	Code          string         `json:"code"`
	Total         int            `json:"total"`
	PolicyVersion int            `json:"policyVersion"`
	Cookies       []*http.Cookie `json:"-"`
}

func exercise(t *testing.T, d *db.DB, r *redis.Client, ids *idgen.Generator, engine string) {
	ctx := t.Context()
	sql := d.WithPrimary(ctx)
	tid, uid, aid := ids.Next(), ids.Next(), ids.Next()
	code := fmt.Sprintf("test%d", tid)
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), bcrypt.MinCost)
	check(t, err)
	exec := func(q string, args ...any) { t.Helper(); check(t, sql.Exec(q, args...).Error) }
	count := func(want int, q string, args ...any) {
		t.Helper()
		var n int
		check(t, sql.Raw(q, args...).Scan(&n).Error)
		if n != want {
			t.Fatalf("%s 返回 %d，预期 %d", q, n, want)
		}
	}
	exec("INSERT INTO sys_tenants(id,code,name) VALUES(?,?,?)", tid, code, engine)
	exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,'user',?)", uid, tid, string(hash))
	exec("INSERT INTO sys_platform_admins(id,username,password_hash) VALUES(?,?,?)", aid, code, string(hash))
	cfg := config.Auth{JWTSecret: strings.Repeat("a", 32), AccessTokenTTL: time.Minute, RefreshTokenTTL: time.Hour, ImpersonationTTL: 30 * time.Second, MaxDevices: 3, TrustedTenantDomains: map[string]string{"ACME.TEST": code}}
	s := auth.NewService(cfg, d, r, ids)
	reg := httpapi.NewRegistry()
	reg.AccessMiddleware[httpapi.AccessAccount] = []httpapi.Middleware{s.TenantAuthMiddleware()}
	reg.AccessMiddleware[httpapi.AccessPlatformAdmin] = []httpapi.Middleware{s.PlatformAuthMiddleware()}
	reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{s.TenantAuthMiddleware()}
	check(t, user.Register(reg, d, ids, nil))
	check(t, s.RegisterRoutes(reg))
	check(t, tenant.NewService(d, ids, s).RegisterRoutes(reg))
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	h, err := build(reg.Routes())
	check(t, err)
	request := func(want int, path, body, bearer string, cookies []*http.Cookie, csrf, host string) result {
		t.Helper()
		method, path, _ := strings.Cut(path, " ")
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("X-Tenant-ID", "999")
		req.Header.Set("Content-Type", "application/json")
		if host != "" {
			req.Host = host
		}
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if csrf != "" {
			req.Header.Set("X-CSRF-Token", csrf)
		}
		for _, c := range cookies {
			req.AddCookie(c)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != want {
			t.Fatalf("%s %s 返回 %d，预期 %d", method, path, w.Code, want)
		}
		var out struct {
			Data result `json:"data"`
		}
		if want == 200 {
			check(t, json.Unmarshal(w.Body.Bytes(), &out))
		}
		out.Data.Cookies = w.Result().Cookies()
		return out.Data
	}
	call := func(want int, path, body, token string) result {
		t.Helper()
		return request(want, path, body, token, nil, "", "")
	}
	const login = "POST auth/login"
	const me = "GET auth/me"
	const refresh = "POST auth/refresh"
	const change = "POST auth/change-password"
	const password = `{"oldPassword":"password","newPassword":"new-password"}`
	credentials := fmt.Sprintf(`{"tenantCode":"%s","username":"user","password":"password"}`, code)
	domain := `{"username":"user","password":"password"}`
	call(400, login, domain, "")
	request(400, login, strings.Replace(credentials, code, "other", 1), "", nil, "", "acme.test")
	call(401, login, strings.Replace(credentials, `:"password"`, `:"wrong"`, 1), "")
	first := request(200, login, domain, "", nil, "", "Acme.Test:443")
	if first.Principal.TenantID != tid || len(first.Cookies) != 3 {
		t.Fatal("租户或凭证错误")
	}
	count(1, "SELECT count(*) FROM sys_login_logs WHERE tenant_id=? AND status=2", tid)
	count(1, "SELECT count(*) FROM sys_login_logs WHERE tenant_id=? AND status=1", tid)
	request(401, me, "", "bad", first.Cookies, "", "")
	request(200, me, "", "", first.Cookies, "", "")
	for _, csrf := range []string{"", "wrong"} {
		request(403, change, password, "", first.Cookies, csrf, "")
		request(403, refresh, "", "", first.Cookies, csrf, "")
	}
	prefix := fmt.Sprintf("auth:t:%d:", tid)
	zset := fmt.Sprintf("%suser:%d:sessions", prefix, uid)
	for _, key := range []string{zset, prefix + "sessions"} {
		check(t, r.Expire(ctx, key, 10*time.Second).Err())
	}
	request(401, refresh, "", "bad", first.Cookies, first.CSRFToken, "")
	next := request(200, refresh, "", "", first.Cookies, first.CSRFToken, "")
	if next.AccessToken == first.AccessToken || next.CSRFToken == first.CSRFToken || next.RefreshToken == first.RefreshToken || len(next.Cookies) != 3 {
		t.Fatal("刷新未轮换")
	}
	for _, key := range []string{zset, prefix + "sessions"} {
		if r.TTL(ctx, key).Val() < 59*time.Minute {
			t.Fatal("索引未续期")
		}
	}
	call(401, refresh, fmt.Sprintf(`{"refreshToken":"%s"}`, first.RefreshToken), "")
	call(401, me, "", next.AccessToken)
	if r.ZCard(ctx, zset).Val() != 0 {
		t.Fatal("重放未撤销")
	}
	oldest := call(200, login, credentials, "")
	for range cfg.MaxDevices {
		call(200, login, credentials, "")
	}
	call(401, me, "", oldest.AccessToken)
	if r.ZCard(ctx, zset).Val() != int64(cfg.MaxDevices) || r.SCard(ctx, prefix+"sessions").Val() != int64(cfg.MaxDevices) {
		t.Fatal("设备淘汰索引错误")
	}
	check(t, s.RevokeUserSessions(ctx, tid, uid))
	a := call(200, login, credentials, "")
	b := call(200, login, credentials, "")
	request(204, change, password, "", a.Cookies, a.CSRFToken, "")
	count(1, "SELECT count(*) FROM sys_users WHERE id=? AND session_version=2", uid)
	call(401, me, "", b.AccessToken)
	if r.ZCard(ctx, zset).Val() != 0 {
		t.Fatal("改密未撤销")
	}
	credentials = strings.Replace(credentials, `:"password"`, `:"new-password"`, 1)
	a = call(200, login, credentials, "")
	exec("UPDATE sys_users SET status=2 WHERE id=?", uid)
	call(401, me, "", a.AccessToken)
	exec("UPDATE sys_users SET status=1 WHERE id=?", uid)
	admin := call(200, "POST platform/auth/login", fmt.Sprintf(`{"username":"%s","password":"password"}`, code), "")
	token := admin.AccessToken
	call(200, "GET platform/auth/me", "", token)
	call(403, me, "", token)
	const imp = "POST platform/impersonations"
	input := fmt.Sprintf(`{"targetTenantId":"%d","targetUserId":"%d","password":"password","reason":"support"}`, tid, uid)
	call(403, imp, strings.Replace(input, `:"password"`, `:"bad"`, 1), token)
	call(400, imp, strings.Replace(input, "support", " xx ", 1), token)
	proxy := call(200, imp, input, token)
	if proxy.RefreshToken != "" || !proxy.Principal.IsImpersonation || proxy.Principal.ActorPlatformAdminID != aid || time.Until(proxy.ExpiresAt) > cfg.ImpersonationTTL {
		t.Fatal("代理身份错误")
	}
	count(1, "SELECT count(*) FROM sys_platform_audit_logs WHERE actor_id=? AND target_tenant_id=? AND subject_user_id=? AND action='impersonate'", aid, tid, uid)
	call(200, me, "", proxy.AccessToken)
	call(403, refresh, fmt.Sprintf(`{"refreshToken":"%s"}`, proxy.AccessToken), "")
	call(403, change, password, proxy.AccessToken)
	resetPath := fmt.Sprintf("POST users/%d/reset-password", uid)
	const resetBody = `{"password":"new-password"}`
	call(403, resetPath, resetBody, proxy.AccessToken)
	a = call(200, login, credentials, "")
	call(403, "GET platform/tenants", "", a.AccessToken)
	create := fmt.Sprintf(`{"code":" NEW%s ","name":"New","quota":{"limit":5}}`, code)
	const post = "POST platform/tenants"
	// 模拟审计失败，验证租户和已写入的事件均回滚。
	exec(fmt.Sprintf("ALTER TABLE sys_platform_audit_logs ADD CONSTRAINT fail_audit CHECK (actor_id<>%d OR action<>'tenant.create')", aid))
	call(500, post, create, token)
	exec("ALTER TABLE sys_platform_audit_logs DROP CONSTRAINT fail_audit")
	count(0, "SELECT count(*) FROM sys_tenants WHERE code=?", "new"+code)
	count(0, "SELECT count(*) FROM sys_outbox_events WHERE payload->>'code'=?", "new"+code)
	created := call(200, post, create, token)
	call(409, post, create, token)
	if created.Code != "new"+code || created.PolicyVersion != 1 {
		t.Fatal("租户初始化错误")
	}
	count(1, "SELECT count(*) FROM sys_outbox_events WHERE tenant_id=? AND subject='events.tenant.initialized'", created.ID)
	count(1, "SELECT count(*) FROM sys_platform_audit_logs WHERE target_tenant_id=? AND actor_id=?", created.ID, aid)
	call(200, "GET platform/tenants/"+created.ID, "", token)
	call(200, "PATCH platform/tenants/"+created.ID, `{"expiresAt":"2030-01-01T00:00:00Z"}`, token)
	count(1, "SELECT count(*) FROM sys_tenants WHERE id=? AND expires_at IS NOT NULL AND policy_version=1", created.ID)
	call(200, "PATCH platform/tenants/"+created.ID, `{"expiresAt":null}`, token)
	count(1, "SELECT count(*) FROM sys_tenants WHERE id=? AND expires_at IS NULL AND policy_version=1", created.ID)
	if call(200, "GET platform/tenants?page=1&pageSize=2&keyword=new"+code+"&status=1", "", token).Total != 1 {
		t.Fatal("租户筛选错误")
	}
	patch := fmt.Sprintf("PATCH platform/tenants/%d", tid)
	// 保存未撤销的会话，分别模拟两个凭证在清理失败后被使用。
	stale := func(tok result) func() {
		key := prefix + "sess:" + tok.Principal.SessionID
		data, err := r.Dump(ctx, key).Result()
		check(t, err)
		return func() {
			check(t, r.RestoreReplace(ctx, key, time.Minute, data).Err())
			call(401, me, "", tok.AccessToken)
			check(t, r.RestoreReplace(ctx, key, time.Minute, data).Err())
			call(401, refresh, fmt.Sprintf(`{"refreshToken":"%s"}`, tok.RefreshToken), "")
		}
	}
	checkTenant := stale(a)
	updated := call(200, patch, `{"status":2,"name":"Disabled","quota":{"users":8}}`, token)
	if updated.PolicyVersion != 2 {
		t.Fatal("策略版本未递增")
	}
	count(1, "SELECT count(*) FROM sys_outbox_events WHERE tenant_id=? AND subject='events.authz.changed'", tid)
	count(1, "SELECT count(*) FROM sys_platform_audit_logs WHERE target_tenant_id=? AND action='tenant.update'", tid)
	if r.Exists(ctx, zset, prefix+"sessions", prefix+"sess:"+a.Principal.SessionID, prefix+"sess:"+proxy.Principal.SessionID).Val() != 0 {
		t.Fatal("租户会话未清理")
	}
	call(401, me, "", a.AccessToken)
	call(401, me, "", proxy.AccessToken)
	call(401, login, credentials, "")
	call(200, patch, `{"status":1}`, token)
	call(401, me, "", a.AccessToken)
	checkTenant()
	other := ids.Next()
	exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,'other',?)", other, tid, string(hash))
	operator := call(200, login, fmt.Sprintf(`{"tenantCode":"%s","username":"other","password":"password"}`, code), "")
	target := fmt.Sprintf("PATCH users/%d", uid)
	checkUser := stale(call(200, login, credentials, ""))
	call(200, target, `{"status":2}`, operator.AccessToken)
	call(200, target, `{"status":1}`, operator.AccessToken)
	checkUser()
	call(204, resetPath, resetBody, operator.AccessToken)
	count(1, "SELECT count(*) FROM sys_users WHERE id=? AND session_version=4", uid)
	call(204, "POST platform/auth/logout", "", token)
	call(401, "GET platform/auth/me", "", token)
}

// TestAuthDefaultConfigNonOwnerRLS 验证默认配置（EnableRLS=false）下，非特权 NOBYPASSRLS 角色仍能完成登录、鉴权、刷新与租户 CRUD。
func TestAuthDefaultConfigNonOwnerRLS(t *testing.T) {
	dsn, addr := os.Getenv("AUTH_TEST_DSN"), os.Getenv("AUTH_TEST_REDIS")
	if dsn == "" || addr == "" {
		t.Skip("需要 AUTH_TEST_DSN 和 AUTH_TEST_REDIS 指向临时实例")
	}
	ctx := t.Context()
	check(t, db.Migrate(ctx, dsn, "up"))
	adminDB, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, MaxIdleConnections: 2})
	check(t, err)
	defer adminDB.Close()

	ids, err := idgen.NewStatic(2)
	check(t, err)
	role := fmt.Sprintf("auth_rls_%d", ids.Next())
	tid, uid := ids.Next(), ids.Next()
	code := fmt.Sprintf("rls%d", tid)
	hash, err := bcrypt.GenerateFromPassword([]byte("password"), bcrypt.MinCost)
	check(t, err)

	sql := adminDB.WithPrimary(ctx)
	check(t, sql.Exec("CREATE ROLE "+role+" NOLOGIN NOBYPASSRLS").Error)
	defer func() {
		_ = sql.Exec("REVOKE ALL PRIVILEGES ON ALL TABLES IN SCHEMA public FROM " + role).Error
		_ = sql.Exec("REVOKE USAGE ON SCHEMA public FROM " + role).Error
		_ = sql.Exec("DROP ROLE " + role).Error
	}()
	check(t, sql.Exec("GRANT USAGE ON SCHEMA public TO "+role).Error)
	check(t, sql.Exec("GRANT SELECT, INSERT, UPDATE ON sys_tenants, sys_users, sys_user_roles, sys_login_logs TO "+role).Error)
	check(t, sql.Exec("INSERT INTO sys_tenants(id,code,name) VALUES(?,?,?)", tid, code, "RLS Tenant").Error)
	check(t, sql.Exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,'alice',?)", uid, tid, string(hash)).Error)

	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	rlsDSN := dsn + sep + "role=" + role
	// 显式保持默认 EnableRLS: false，验证事务自动绑定 app.tenant_id。
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: rlsDSN, MaxOpenConnections: 2, MaxIdleConnections: 2, EnableRLS: false}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	defer d.Close()

	rdb := redis.NewClient(&redis.Options{Addr: addr})
	defer rdb.Close()
	reg := httpapi.NewRegistry()
	svc := auth.NewService(config.Auth{JWTSecret: "0123456789abcdef0123456789abcdef", AccessTokenTTL: time.Minute, RefreshTokenTTL: time.Hour, ImpersonationTTL: time.Minute, MaxDevices: 5}, d, rdb, ids)
	reg.AccessMiddleware[httpapi.AccessAccount] = []httpapi.Middleware{svc.TenantAuthMiddleware()}
	reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{svc.TenantAuthMiddleware()}
	reg.AccessMiddleware[httpapi.AccessPlatformAdmin] = []httpapi.Middleware{svc.PlatformAuthMiddleware()}
	check(t, svc.RegisterRoutes(reg))
	check(t, user.Register(reg, d, ids, svc))

	build, err := httpapi.SelectEngine(config.EngineGin)
	check(t, err)
	h, err := build(reg.Routes())
	check(t, err)

	do := func(method, path, body, bearer string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		if body != "" {
			r.Header.Set("Content-Type", "application/json")
		}
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}

	loginW := do("POST", "auth/login", fmt.Sprintf(`{"tenantCode":"%s","username":"alice","password":"password"}`, code), "")
	if loginW.Code != 200 {
		t.Fatalf("默认配置 NOBYPASSRLS 登录失败: %d %s", loginW.Code, loginW.Body.String())
	}
	var loginRes struct{ Data auth.Tokens }
	check(t, json.Unmarshal(loginW.Body.Bytes(), &loginRes))

	if w := do("GET", "auth/me", "", loginRes.Data.AccessToken); w.Code != 200 {
		t.Fatalf("默认配置 NOBYPASSRLS /auth/me 失败: %d %s", w.Code, w.Body.String())
	}
	if w := do("POST", "auth/refresh", fmt.Sprintf(`{"refreshToken":"%s"}`, loginRes.Data.RefreshToken), ""); w.Code != 200 {
		t.Fatalf("默认配置 NOBYPASSRLS /auth/refresh 失败: %d %s", w.Code, w.Body.String())
	}
	if w := do("PATCH", fmt.Sprintf("users/%d", uid), `{"displayName":"Alice Updated"}`, loginRes.Data.AccessToken); w.Code != 200 {
		t.Fatalf("默认配置 NOBYPASSRLS 租户 CRUD 更新失败: %d %s", w.Code, w.Body.String())
	}
}
