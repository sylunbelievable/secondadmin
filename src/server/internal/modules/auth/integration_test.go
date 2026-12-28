package auth_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"io"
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
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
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
	SessionID   string
	DisplayName string
	Avatar      auth.Avatar
	AvatarURL   string
	Items       []result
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
	var provider storage.Provider
	var signer *avatarSigner
	if endpoint := os.Getenv("TEST_FILE_ENDPOINT"); endpoint != "" {
		p, err := storage.NewS3Provider(config.Storage{Endpoint: endpoint, Region: "us-east-1", Bucket: "auth-avatars", UsePathStyle: true, AccessKey: "minioadmin", SecretKey: "minioadmin"})
		check(t, err)
		check(t, p.EnsureBucket(ctx))
		signer = &avatarSigner{Provider: p}
		provider = signer
		s.SetStorage(provider)
	}
	reg := httpapi.NewRegistry()
	reg.AccessMiddleware[httpapi.AccessAccount] = []httpapi.Middleware{s.TenantAuthMiddleware()}
	reg.AccessMiddleware[httpapi.AccessPlatformAdmin] = []httpapi.Middleware{s.PlatformAuthMiddleware()}
	reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{s.TenantAuthMiddleware()}
	check(t, user.Register(reg, d, ids, s, provider))
	check(t, s.RegisterRoutes(reg))
	check(t, s.RegisterSessionAdminRoutes(reg))
	check(t, tenant.NewService(d, ids, s).RegisterRoutes(reg))
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	h, err := build(reg.Routes())
	check(t, err)
	ip, err := middleware.RealIP(nil)
	check(t, err)
	h = ip(h)
	request := func(want int, path, body, bearer string, cookies []*http.Cookie, csrf, host string) result {
		t.Helper()
		method, path, _ := strings.Cut(path, " ")
		req := httptest.NewRequest(method, "/api/v1/"+path, strings.NewReader(body))
		req.Header.Set("User-Agent", strings.Repeat("测", 86))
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
			t.Fatalf("%s %s 返回 %d，预期 %d，响应 %s", method, path, w.Code, want, w.Body)
		}
		var out struct {
			Data result `json:"data"`
		}
		if want == 429 && !strings.Contains(w.Body.String(), "ACCOUNT_LOCKED") {
			t.Fatal(w.Body)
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
	const profile = "PATCH auth/profile"
	const icon = `{"displayName":"小林","avatar":{"type":"icon","icon":"RocketOutlined","color":"#abc123","bgColor":"#def456","text":"无"}}`
	const text = `{"avatar":{"type":"text","text":" 林🌱 ","icon":"无"}}`
	for _, bad := range []string{
		`{"type":"other"}`, `{"type":"icon","icon":"BadOutlined"}`, `{"type":"icon","icon":"UserOutlined","color":"#abc"}`,
		`{"type":"text","text":"三字符"}`, `{"type":"text","text":"a\u0001"}`, `{"type":"text","text":" " }`,
		`{"type":"text","text":"字","bgColor":"#zzzzzz"}`, `{"type":"image","fileId":"0"}`,
	} {
		call(400, profile, `{"avatar":`+bad+"}", first.AccessToken)
	}
	verifyProfile := func(path, read, token string) {
		t.Helper()
		got := call(200, path, icon, token)
		if got.DisplayName != "小林" || got.Avatar != (auth.Avatar{Type: "icon", Icon: "RocketOutlined", Color: "#ABC123", BgColor: "#DEF456"}) {
			t.Fatal("图标头像更新错误", got.Avatar)
		}
		got = call(200, path, text, token)
		if got.Avatar != (auth.Avatar{Type: "text", Text: "林🌱"}) || got.DisplayName != "小林" || call(200, read, "", token).Avatar != got.Avatar {
			t.Fatal("文字头像更新错误", got.Avatar)
		}
		if call(200, path, `{"avatar":{}}`, token).Avatar != (auth.Avatar{}) {
			t.Fatal("恢复默认头像失败")
		}
	}
	verifyProfile(profile, me, first.AccessToken)
	t.Run("图片头像", func(t *testing.T) {
		if provider == nil {
			t.Skip("需要 TEST_FILE_ENDPOINT 指向临时对象存储")
		}
		var buf bytes.Buffer
		check(t, png.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 2, 2))))
		file, svg, cross, peerUser, peerFile, other, owner := ids.Next(), ids.Next(), ids.Next(), ids.Next(), ids.Next(), ids.Next(), ids.Next()
		key := fmt.Sprintf("tenant/%d/avatar/%d.png", tid, file)
		meta, err := provider.Put(ctx, key, bytes.NewReader(buf.Bytes()), storage.Meta{ContentType: "image/png", Size: int64(buf.Len())})
		check(t, err)
		defer func() { check(t, provider.DeleteAllVersions(ctx, provider.Bucket(), key)) }()
		exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,'peer',?)", peerUser, tid, string(hash))
		exec("INSERT INTO sys_tenants(id,code,name) VALUES(?,?,'其他')", other, fmt.Sprint(other))
		exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,'user','')", owner, other)
		insert := func(id, tenant, user uint64, mime, object string) {
			exec(`INSERT INTO sys_files(id,tenant_id,owner_id,provider,bucket,object_key,version_id,expected_size,mime_type,status) VALUES(?,?,?,'s3',?,?,?,?,?,'ready')`, id, tenant, user, provider.Bucket(), object, meta.VersionID, buf.Len(), mime)
		}
		insert(file, tid, uid, "image/png", key)
		insert(peerFile, tid, peerUser, "image/png", key+".peer")
		insert(svg, tid, uid, "image/svg+xml", key+".svg")
		insert(cross, other, owner, "image/png", key+".other")
		body := func(id uint64) string {
			return fmt.Sprintf(`{"avatar":{"type":"image","fileId":"%d","color":"#abc123"}}`, id)
		}
		call(400, profile, body(svg), first.AccessToken)
		call(400, profile, body(cross), first.AccessToken)
		// 同租户其他成员的私有图片禁止被绑定为本人头像（防 IDOR）。
		call(400, profile, body(peerFile), first.AccessToken)
		// 即使历史数据或异常状态写入了他人文件编号，读取与列表接口也绝不能为其签发下载链接。
		exec(`UPDATE sys_users SET avatar=?::jsonb WHERE tenant_id=? AND id=?`, fmt.Sprintf(`{"type":"image","fileId":"%d"}`, peerFile), tid, uid)
		if call(200, me, "", first.AccessToken).AvatarURL != "" || call(200, fmt.Sprint("GET users/", uid), "", first.AccessToken).AvatarURL != "" {
			t.Fatal("不应为同租户他人私有文件签发头像链接")
		}
		got := call(200, profile, body(file), first.AccessToken)
		if got.Avatar != (auth.Avatar{Type: "image", FileID: fmt.Sprint(file)}) || !strings.Contains(got.AvatarURL, "X-Amz-Expires=900") {
			t.Fatal("签名头像错误")
		}
		resp, err := http.Get(got.AvatarURL)
		check(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		check(t, err)
		if resp.StatusCode != 200 || !bytes.Equal(data, buf.Bytes()) {
			t.Fatal("签名下载错误")
		}
		page := call(200, "GET users", "", first.AccessToken)
		if len(page.Items) != 2 {
			t.Fatal("用户列表数量错误")
		}
		var selfRow result
		for _, item := range page.Items {
			if item.ID == fmt.Sprint(uid) {
				selfRow = item
			}
		}
		for _, v := range []result{call(200, me, "", first.AccessToken), call(200, fmt.Sprint("GET users/", uid), "", first.AccessToken), selfRow} {
			if v.Avatar != got.Avatar || v.AvatarURL == "" {
				t.Fatal("用户头像缺失")
			}
		}
		signer.fail = true
		var failedSelf result
		for _, item := range call(200, "GET users", "", first.AccessToken).Items {
			if item.ID == fmt.Sprint(uid) {
				failedSelf = item
			}
		}
		if call(200, me, "", first.AccessToken).AvatarURL != "" || failedSelf.AvatarURL != "" {
			t.Fatal("签名失败时未降级")
		}
		signer.fail = false
		exec("UPDATE sys_files SET deleted_at=now() WHERE id=?", file)
		call(400, profile, body(file), first.AccessToken)
		if call(200, me, "", first.AccessToken).AvatarURL != "" {
			t.Fatal("已删除头像仍有签名")
		}
		call(200, profile, `{"avatar":{}}`, first.AccessToken)
		exec("DELETE FROM sys_files WHERE tenant_id=? AND id=?", tid, peerFile)
		exec("DELETE FROM sys_users WHERE tenant_id=? AND id=?", tid, peerUser)
	})
	prefix := fmt.Sprintf("auth:t:%d:", tid)
	zset := fmt.Sprintf("%suser:%d:sessions", prefix, uid)
	for _, key := range []string{zset, prefix + "sessions"} {
		check(t, r.Expire(ctx, key, 10*time.Second).Err())
	}
	request(401, refresh, "", "bad", first.Cookies, first.CSRFToken, "")
	sessionKey := prefix + "sess:" + first.Principal.SessionID
	check(t, r.HSet(ctx, sessionKey, "last_seen_at", 1).Err())
	next := request(200, refresh, "", "", first.Cookies, first.CSRFToken, "")
	if r.HGet(ctx, sessionKey, "last_seen_at").Val() == "1" {
		t.Fatal("刷新未更新活跃时间")
	}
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
	verifyProfile("PATCH platform/auth/profile", "GET platform/auth/me", token)
	call(400, "PATCH platform/auth/profile", `{"avatar":{"type":"image","fileId":"1"}}`, token)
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
	call(403, "DELETE auth/sessions", "", proxy.AccessToken)
	call(403, "DELETE auth/sessions/"+proxy.Principal.SessionID, "", proxy.AccessToken)
	call(403, fmt.Sprintf("DELETE sessions/%d/%s", uid, proxy.Principal.SessionID), "", proxy.AccessToken)
	call(403, profile, icon, proxy.AccessToken)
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
	count(1, "SELECT count(*) FROM sys_roles WHERE tenant_id=? AND code='tenant_admin'", created.ID)
	ready := call(200, post, fmt.Sprintf(`{"code":"on%s","name":"On","plan":"pro","adminUsername":"owner","adminPassword":"initial-1234","adminDisplayName":"管理员"}`, code), token)
	owner := call(200, login, fmt.Sprintf(`{"tenantCode":"on%s","username":"owner","password":"initial-1234"}`, code), "")
	self := call(200, me, "", owner.AccessToken)
	if owner.Tenant == nil || owner.Tenant.Plan != "pro" || self.Tenant == nil || self.Tenant.Plan != "pro" || self.DisplayName != "管理员" {
		t.Fatal("初始管理员资料错误")
	}
	count(1, "SELECT count(*) FROM sys_user_roles WHERE tenant_id=? AND user_id=?", ready.ID, owner.Principal.UserID)
	count(0, "SELECT count(*) FROM sys_platform_audit_logs WHERE target_tenant_id=? AND detail::text LIKE '%initial-1234%'", ready.ID)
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
	// 一致处理已注册与未知账号，校验解锁、重置密码及成功登录清零。
	wrong := strings.Replace(credentials, "new-password", "bad", 1)
	lock := func(body string) {
		for range 5 {
			call(401, login, body, "")
		}
		call(429, login, body, "")
	}
	lock(strings.Replace(wrong, `"user"`, `"unknown"`, 1))
	lock(wrong)
	call(429, login, credentials, "")
	count(3, "SELECT count(*) FROM sys_login_logs WHERE tenant_id=? AND status=2 AND message='账号已锁定'", tid)
	call(404, "POST users/999/unlock", "", operator.AccessToken)
	call(204, fmt.Sprintf("POST users/%d/unlock", uid), "", operator.AccessToken)
	call(401, login, wrong, "")
	victim := call(200, login, credentials, "")
	lock(wrong)
	call(204, resetPath, resetBody, operator.AccessToken)
	call(401, me, "", victim.AccessToken)
	victim = call(200, login, credentials, "")
	call(404, "DELETE auth/sessions/"+victim.Principal.SessionID, "", operator.AccessToken)
	kick := fmt.Sprintf("DELETE sessions/%d/%s", uid, victim.Principal.SessionID)
	call(404, fmt.Sprintf("DELETE sessions/%d/%s", other, victim.Principal.SessionID), "", operator.AccessToken)
	call(204, kick, "", operator.AccessToken)
	call(404, kick, "", operator.AccessToken)
	call(401, me, "", victim.AccessToken)
	for _, platform := range []bool{false, true} {
		base, body, current := "", credentials, operator
		if platform {
			base = "platform/"
			body = fmt.Sprintf(`{"username":"%s","password":"password"}`, code)
			current = admin
		} else {
			body = fmt.Sprintf(`{"tenantCode":"%s","username":"other","password":"password"}`, code)
		}
		path := base + "auth/sessions"
		second := call(200, "POST "+base+"auth/login", body, "")
		if !platform {
			key := fmt.Sprintf("%suser:%d:sessions", prefix, other)
			check(t, r.ZAdd(ctx, key, redis.Z{Member: "expired"}).Err())
			check(t, r.SAdd(ctx, prefix+"sessions", fmt.Sprint(other, ":expired")).Err())
			check(t, r.ZAdd(ctx, prefix+"sessions:by_seen", redis.Z{Score: float64(time.Now().Unix() + 120), Member: fmt.Sprint(other, ":expired")}).Err())
			check(t, r.HSet(ctx, prefix+"sess:"+current.Principal.SessionID, "last_seen_at", time.Now().Unix()+60).Err())
			// 验证租户级无关键字分页直接按活跃时间索引分页并清理过期成员。
			indexedPage := call(200, "GET sessions?page=1&pageSize=1", "", current.AccessToken)
			if indexedPage.Total != 2 || len(indexedPage.Items) != 1 || r.ZCard(ctx, prefix+"sessions:by_seen").Val() != 2 {
				t.Fatal("租户索引分页或过期清理失败", indexedPage.Total, len(indexedPage.Items))
			}
			// 验证升级前仅存在于旧 SET 中的存量会话在缺失 by_seen 索引时自动有界回填可见。
			check(t, r.Del(ctx, prefix+"sessions:by_seen").Err())
			backfilled := call(200, "GET sessions?page=1&pageSize=10", "", current.AccessToken)
			if backfilled.Total != 2 || len(backfilled.Items) != 2 || r.ZCard(ctx, prefix+"sessions:by_seen").Val() != 2 {
				t.Fatalf("升级存量会话回填失败: total=%d len=%d", backfilled.Total, len(backfilled.Items))
			}
			// 验证关键字未命中时 JSON items 必为 [] 而非 null。
			missReq := httptest.NewRequest("GET", "/api/v1/sessions?keyword=no-such-session-match", nil)
			missReq.Header.Set("Authorization", "Bearer "+current.AccessToken)
			missW := httptest.NewRecorder()
			h.ServeHTTP(missW, missReq)
			if missW.Code != 200 || !strings.Contains(missW.Body.String(), `"items":[]`) {
				t.Fatalf("关键字未命中应返回空数组而非 null: %d %s", missW.Code, missW.Body.String())
			}
			// 验证超过 2000 名的深页查询仍可正常读取（仅限制单次扫描工作量，不截断排名）。
			zpipe := r.Pipeline()
			baseScore := float64(time.Now().Unix() + 1000)
			for i := range 2005 {
				zpipe.ZAdd(ctx, prefix+"sessions:by_seen", redis.Z{Score: baseScore + float64(i), Member: fmt.Sprintf("999999:synthetic-%d", i)})
			}
			_, err := zpipe.Exec(ctx)
			check(t, err)
			deepPage := call(200, "GET sessions?page=101&pageSize=20", "", current.AccessToken)
			if len(deepPage.Items) == 0 {
				t.Fatalf("深页（>2000）不应隐藏真实会话: total=%d len=%d", deepPage.Total, len(deepPage.Items))
			}
			// 清理合成占位成员并重建干净索引。
			check(t, r.ZRemRangeByScore(ctx, prefix+"sessions:by_seen", fmt.Sprintf("%f", baseScore), "+inf").Err())
			// 验证既有 43 个中文字符（129 字节、<=128 字符）的存量账号仍可正常登录。
			longName := strings.Repeat("中", 43)
			longUID := ids.Next()
			exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,?,?)", longUID, tid, longName, string(hash))
			longLogin := call(200, login, fmt.Sprintf(`{"tenantCode":"%s","username":"%s","password":"password"}`, code, longName), "")
			call(204, "POST auth/logout", "", longLogin.AccessToken)
			exec("DELETE FROM sys_login_logs WHERE tenant_id=? AND user_id=?", tid, longUID)
			exec("DELETE FROM sys_users WHERE tenant_id=? AND id=?", tid, longUID)

			page := call(200, fmt.Sprintf("GET sessions?keyword=OtHeR&pageSize=1&userId=%d", other), "", current.AccessToken)
			if page.Total != 2 || len(page.Items) != 1 || page.Items[0].SessionID != current.Principal.SessionID || r.ZCard(ctx, key).Val() != 2 || r.SCard(ctx, prefix+"sessions").Val() != 2 {
				t.Fatal("分页或过期清理失败", page.Total)
			}
			if call(200, "GET sessions?keyword=192.0.2.1", "", current.AccessToken).Total != 2 {
				t.Fatal("租户会话筛选失败")
			}
			// 验证超长 deviceId 被截断至 128 字节上限，避免元数据无限写入 Redis。
			longDev := call(200, "POST auth/login", fmt.Sprintf(`{"tenantCode":"%s","username":"other","password":"password","deviceId":"%s"}`, code, strings.Repeat("d", 200)), "")
			if gotDev := r.HGet(ctx, prefix+"sess:"+longDev.Principal.SessionID, "device_id").Val(); len(gotDev) != 128 {
				t.Fatalf("deviceId 未按 128 字节截断: %d", len(gotDev))
			}
			call(204, "DELETE auth/sessions/"+longDev.Principal.SessionID, "", longDev.AccessToken)
		}
		req := httptest.NewRequest("GET", "/api/v1/"+path, nil)
		req.Header.Set("Authorization", "Bearer "+current.AccessToken)
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		var list struct{ Data []auth.SessionInfo }
		check(t, json.Unmarshal(w.Body.Bytes(), &list))
		if len(list.Data) != 2 || list.Data[0].SessionID != second.Principal.SessionID || !list.Data[1].IsCurrent || list.Data[0].UserAgent != strings.Repeat("测", 85) || list.Data[0].LastSeenAt.Before(list.Data[0].CreatedAt) {
			t.Fatal(w.Body)
		}
		call(204, "DELETE "+path, "", current.AccessToken)
		call(401, "GET "+base+"auth/me", "", second.AccessToken)
		second = call(200, "POST "+base+"auth/login", body, "")
		deleted := call(204, "DELETE "+path+"/"+second.Principal.SessionID, "", second.AccessToken)
		if len(deleted.Cookies) != 3 || deleted.Cookies[0].MaxAge != -1 {
			t.Fatal("未清除凭证")
		}
		call(404, "DELETE "+path+"/"+second.Principal.SessionID, "", current.AccessToken)
	}
	count(1, "SELECT count(*) FROM sys_users WHERE id=? AND session_version=4", uid)
	// 验证长连接会话复核在活跃会话通过、登出后立即失效。
	if err := s.ValidateActiveSession(ctx, operator.Principal); err != nil {
		t.Fatalf("活跃会话复核应通过: %v", err)
	}
	call(204, "POST auth/logout", "", operator.AccessToken)
	if err := s.ValidateActiveSession(ctx, operator.Principal); err == nil {
		t.Fatal("登出后活跃会话复核必须拒绝")
	}
	// 验证不同大小写用户名使用独立失败计数（与数据库大小写敏感唯一约束一致），且超长用户名不写入 Redis。
	oversized := strings.Repeat("x", 200)
	call(401, "POST platform/auth/login", fmt.Sprintf(`{"username":"%s","password":"wrong"}`, oversized), "")
	overHash := sha256.Sum256([]byte(oversized))
	if r.Exists(ctx, "auth:loginfail:platform:"+hex.EncodeToString(overHash[:])).Val() != 0 {
		t.Fatal("超长用户名不应写入失败计数键")
	}
	for range 5 {
		call(401, "POST platform/auth/login", fmt.Sprintf(`{"username":" %s ","password":"wrong"}`, strings.ToUpper(code)), "")
	}
	// 大写变体锁定不应牵连原小写平台管理员账号。
	okLogin := call(200, "POST platform/auth/login", fmt.Sprintf(`{"username":"%s","password":"password"}`, code), "")
	call(204, "POST platform/auth/logout", "", okLogin.AccessToken)
	for range 5 {
		call(401, "POST platform/auth/login", fmt.Sprintf(`{"username":" %s ","password":"wrong"}`, code), "")
	}
	call(429, "POST platform/auth/login", fmt.Sprintf(`{"username":"%s","password":"password"}`, code), "")
	count(1, "SELECT count(*) FROM sys_platform_audit_logs WHERE actor_id=? AND action='login.locked'", aid)
	codeHash := sha256.Sum256([]byte(code))
	lockKey := "auth:loginfail:platform:" + hex.EncodeToString(codeHash[:])
	if ttl := r.TTL(ctx, lockKey).Val(); ttl < 14*time.Minute || ttl > 15*time.Minute {
		t.Fatal("锁定时长错误", ttl)
	}
	check(t, s.UnlockAccount(ctx, 0, code))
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
	check(t, sql.Exec("GRANT SELECT, INSERT, UPDATE ON sys_tenants, sys_users, sys_user_roles, sys_login_logs, sys_departments TO "+role).Error)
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

// 仅在同步请求之间切换签名故障，验证对象存储不可用时仍可读取用户资料。
type avatarSigner struct {
	storage.Provider
	fail bool
}

// PresignGet 按测试场景模拟签名失败，其余请求使用真实存储。
func (p *avatarSigner) PresignGet(ctx context.Context, ref storage.Ref, opts storage.PresignOptions) (storage.SignedURL, error) {
	if p.fail {
		return storage.SignedURL{}, fmt.Errorf("模拟签名失败")
	}
	return p.Provider.PresignGet(ctx, ref, opts)
}

// TestAvatarModes 验证白名单完整性、模式切换和非法输入。
func TestAvatarModes(t *testing.T) {
	seen := map[string]bool{}
	for _, icon := range auth.AllowedAvatarIcons() {
		a, err := auth.ValidateAvatar(auth.Avatar{Type: "icon", Icon: icon, FileID: "1", Text: "林"}, false)
		check(t, err)
		if a != (auth.Avatar{Type: "icon", Icon: icon}) {
			t.Fatal(a)
		}
		seen[icon] = true
	}
	if len(seen) != 24 {
		t.Fatal("图标数量不符")
	}
	for _, a := range []auth.Avatar{{Text: "林"}, {Type: "text", Text: "林\n"}, {Type: "image", FileID: "1"}, {Type: "icon", Icon: "useroutlined"}} {
		if _, err := auth.ValidateAvatar(a, false); err == nil {
			t.Fatal(a)
		}
	}
}
