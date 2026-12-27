package file

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestFileLifecycle 使用独立测试库，迁移角色需预先为普通应用角色授予表读写权限。
func TestFileLifecycle(t *testing.T) {
	admin, dsn, endpoint := os.Getenv("TEST_FILE_ADMIN_DSN"), os.Getenv("TEST_FILE_DSN"), os.Getenv("TEST_FILE_ENDPOINT")
	if admin == "" || dsn == "" || endpoint == "" {
		t.Skip("需要独立的 TEST_FILE_ADMIN_DSN、TEST_FILE_DSN 和 TEST_FILE_ENDPOINT")
	}
	ctx := t.Context()
	check(t, db.Migrate(ctx, admin, "up"))
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, EnableRLS: true, MaxIdleConnections: 2})
	check(t, err)
	defer d.Close()
	var enforced bool
	check(t, d.WithPrimary(ctx).Raw(`SELECT relforcerowsecurity AND row_security_active(oid) AND relowner <> current_user::regrole FROM pg_class WHERE oid='sys_files'::regclass`).Row().Scan(&enforced))
	if !enforced {
		t.Fatal("需要非表所有者且行级安全生效")
	}
	cfg := config.Storage{Endpoint: endpoint, Region: "us-east-1", Bucket: "file-integration", UsePathStyle: true, AccessKey: "minioadmin", SecretKey: "minioadmin", MaxFileSizeBytes: 1024, PendingTTL: time.Hour, PresignPutTTL: time.Minute, PresignGetTTL: time.Minute}
	p, err := storage.NewS3Provider(cfg)
	check(t, err)
	check(t, p.EnsureBucket(ctx))
	ids, err := idgen.NewStatic(111)
	check(t, err)
	defer ids.Close(ctx)
	if addr := os.Getenv("TEST_FILE_NATS"); addr != "" {
		stop := startGC(t, d, p, addr)
		defer stop()
	}
	for _, engine := range []string{config.EngineGin, config.EngineIris14} {
		t.Run(engine, func(t *testing.T) { runLifecycle(t, d, ids, p, cfg, engine) })
	}
}

func runLifecycle(t *testing.T, d *db.DB, ids *idgen.Generator, p storage.Provider, cfg config.Storage, engine string) {
	ctx := t.Context()
	next := func() uint64 { id, err := ids.NextID(); check(t, err); return id }
	tenant, other, user, second := next(), next(), next(), next()
	for tid, uid := range map[uint64]uint64{tenant: user, other: second} {
		check(t, d.WithTx(db.WithTenant(ctx, tid), func(tx *gorm.DB) error {
			if err := tx.Exec(`INSERT INTO sys_tenants(id,code,name,quota) VALUES(?,?,'测试','{"maxStorageBytes":64}')`, tid, fmt.Sprint(tid)).Error; err != nil {
				return err
			}
			return tx.Exec("INSERT INTO sys_users(id,tenant_id,username,password_hash) VALUES(?,?,'测试','')", uid, tid).Error
		}))
	}

	reg := httpapi.NewRegistry()
	reg.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
	check(t, Register(reg, d, ids, p, cfg))
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	handler, err := build(reg.Routes())
	check(t, err)
	principal := auth.Principal{TenantID: tenant, UserID: user}
	api := func(method, path string, input any, status int, dest any) {
		t.Helper()
		var body bytes.Buffer
		if input != nil {
			check(t, json.NewEncoder(&body).Encode(input))
		}
		req := httptest.NewRequestWithContext(auth.WithPrincipal(ctx, principal), method, "/api/v1/files"+path, &body)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != status {
			t.Fatalf("%s %s 返回 %d，预期 %d，%s", method, path, res.Code, status, res.Body.String())
		}
		if dest != nil {
			check(t, json.Unmarshal(res.Body.Bytes(), &struct {
				Data any `json:"data"`
			}{dest}))
		}
	}
	quota := func(want int) {
		t.Helper()
		var used int
		check(t, d.WithPrimary(ctx).Raw("SELECT (quota->>'usedStorageBytes')::bigint FROM sys_tenants WHERE id=?", tenant).Row().Scan(&used))
		if want != used {
			t.Fatalf("配额 %d，预期 %d", used, want)
		}
	}
	upload := func(in initInput, data string) (string, storage.SignedURL) {
		t.Helper()
		var result initResult
		api("POST", "/init-upload", in, 200, &result)
		transfer(t, result.Upload, data)
		return fmt.Sprintf("/%d", result.FileID), result.Upload
	}

	data := "private file"
	in := initInput{OriginalName: "私有.TXT", MIMEType: "text/plain", ExpectedSize: int64(len(data)), BizCode: "test"}
	path, old := upload(in, data)
	quota(len(data))
	api("POST", "/init-upload", in, 409, nil)
	quota(len(data))
	api("POST", "/init-upload", initInput{OriginalName: "big.txt", ExpectedSize: 60, MIMEType: "text/plain"}, 409, nil)
	principal.UserID = next()
	api("POST", path+"/complete-upload", nil, 403, nil)
	principal = auth.Principal{TenantID: other, UserID: second}
	api("POST", path+"/complete-upload", nil, 404, nil)
	principal = auth.Principal{TenantID: tenant, UserID: user}
	var item FileItem
	api("POST", path+"/complete-upload", nil, 200, &item)
	if item.Status != "ready" || item.ActualSize != in.ExpectedSize || item.OwnerID != user {
		t.Fatal(item)
	}
	api("POST", path+"/complete-upload", nil, 409, nil)
	transfer(t, old, strings.Repeat("x", len(data)))
	var get storage.SignedURL
	api("GET", path+"/download-url", nil, 200, &get)
	if transfer(t, get, "") != data {
		t.Fatal("旧签名覆盖了最终对象")
	}
	var list struct {
		Total int
		Items []FileItem
	}
	api("GET", "?page=1&pageSize=2&keyword=TXT&status=ready&bizCode=test", nil, 200, &list)
	if list.Total != 1 || len(list.Items) != 1 || list.Items[0].ID != item.ID {
		t.Fatal(list)
	}
	principal = auth.Principal{TenantID: other, UserID: second}
	api("GET", path+"/download-url", nil, 404, nil)
	api("DELETE", path, nil, 404, nil)
	principal = auth.Principal{TenantID: tenant, UserID: user}
	api("DELETE", path, nil, 204, nil)
	api("GET", path+"/download-url", nil, 404, nil)
	quota(0)

	var raw []byte
	check(t, d.WithPrimary(ctx).Raw("SELECT payload FROM sys_outbox_events WHERE tenant_id=? AND subject=? AND payload->>'objectKey'<>''", tenant, SubjectFileGC).Row().Scan(&raw))
	var job gcPayload
	check(t, json.Unmarshal(raw, &job))
	if !strings.HasPrefix(job.ObjectKey, fmt.Sprintf("tenants/%d/", tenant)) || !strings.HasSuffix(job.ObjectKey, ".txt") {
		t.Fatal(job)
	}
	if os.Getenv("TEST_FILE_NATS") != "" {
		deadline := time.Now().Add(10 * time.Second)
		for {
			_, err := p.Head(ctx, storage.Ref{Bucket: p.Bucket(), Key: job.ObjectKey})
			if errors.Is(err, storage.ErrNotFound) {
				break
			}
			check(t, err)
			if time.Now().After(deadline) {
				t.Fatal("发件箱回收超时")
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Log("已通过发件箱与 JetStream 回收最终对象")
	}
	handle := gcHandler(p, d)
	for range 2 {
		check(t, handle(ctx, queue.JobMeta{TenantID: tenant}, job))
	}
	missing := func(key string) {
		_, err := p.Head(ctx, storage.Ref{Bucket: p.Bucket(), Key: key})
		if !errors.Is(err, storage.ErrNotFound) {
			t.Fatalf("对象未清理 %s %v", key, err)
		}
	}
	missing(job.ObjectKey)
	missing(job.TempKey)

	html := "<html><script>alert(1)</script></html>"
	bad, _ := upload(initInput{OriginalName: "fake.png", ExpectedSize: int64(len(html)), MIMEType: "image/png"}, html)
	api("POST", bad+"/complete-upload", nil, 400, nil)
	quota(len(html))
	check(t, d.WithTx(db.WithTenant(ctx, tenant), func(tx *gorm.DB) error {
		return tx.Exec("UPDATE sys_files SET expires_at=now()-interval '1 second' WHERE tenant_id=? AND status='pending'", tenant).Error
	}))
	api("POST", bad+"/complete-upload", nil, 409, nil)
	for _, want := range []int{1, 0} {
		n, err := SweepExpiredPending(ctx, d, p, 10)
		check(t, err)
		if n != want {
			t.Fatal(n)
		}
		quota(0)
	}
	api("DELETE", bad, nil, 204, nil)
	quota(0)

	in.ChecksumSHA256 = fmt.Sprintf("%x", sha256.Sum256([]byte(data)))
	var signed initResult
	api("POST", "/init-upload", in, 200, &signed)
	path = fmt.Sprintf("/%d", signed.FileID)
	var temp string
	check(t, d.WithTx(db.WithTenant(ctx, tenant), func(tx *gorm.DB) error {
		return tx.Raw("SELECT temp_key FROM sys_files WHERE tenant_id=? AND id=?", tenant, signed.FileID).Row().Scan(&temp)
	}))
	// 模拟未在上传阶段强制校验长度或摘要的兼容服务。
	for _, wrong := range []string{"short", strings.Repeat("x", len(data))} {
		_, err := p.Put(ctx, temp, strings.NewReader(wrong), storage.Meta{Size: int64(len(wrong)), ContentType: "text/plain"})
		check(t, err)
		api("POST", path+"/complete-upload", nil, 400, nil)
	}
	transfer(t, signed.Upload, data)
	api("POST", path+"/complete-upload", nil, 200, nil)
	api("DELETE", path, nil, 204, nil)
	quota(0)

	s := service{system.Store{DB: d, IDs: ids}, p, cfg}
	type result struct {
		out initResult
		err error
	}
	results := make(chan result, 2)
	for range 2 {
		go func() {
			out, err := s.initUpload(auth.WithPrincipal(ctx, principal), initInput{OriginalName: "test.txt", MIMEType: "text/plain", ExpectedSize: 40})
			results <- result{out, err}
		}()
	}
	a, b := <-results, <-results
	if a.err != nil {
		a, b = b, a
	}
	check(t, a.err)
	if b.err == nil || apperr.From(b.err).Code != "QUOTA_EXCEEDED" {
		t.Fatalf("并发预占失败 %v", b.err)
	}
	quota(40)
	api("DELETE", fmt.Sprintf("/%d", a.out.FileID), nil, 204, nil)
	quota(0)
}

// startGC 在独立测试环境运行真实发件箱和消费循环。
func startGC(t *testing.T, d *db.DB, p storage.Provider, addr string) func() {
	cfg := config.NATS{URL: addr, StreamReplicas: 1, StreamMaxAge: time.Hour, AckWait: 5 * time.Second, MaxDeliver: 3, OutboxBatchSize: 64, OutboxPollInterval: 25 * time.Millisecond, OutboxLeaseTTL: 5 * time.Second}
	ctx := t.Context()
	c, err := queue.Connect(ctx, cfg, nil)
	check(t, err)
	check(t, c.EnsureTopology(ctx))
	w := queue.NewWorker(c, d.WithPrimary(ctx))
	check(t, RegisterGCHandler(w, p, d))
	relay := queue.NewOutboxRelay(d.WithPrimary(ctx), c, cfg, nil)
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 2)
	go func() { done <- w.Run(ctx) }()
	go func() { done <- relay.Run(ctx) }()
	return func() {
		cancel()
		err := errors.Join(<-done, <-done, c.Drain())
		check(t, err)
	}
}

func transfer(t *testing.T, u storage.SignedURL, data string) string {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), u.Method, u.URL, strings.NewReader(data))
	check(t, err)
	for k, v := range u.Headers {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	check(t, err)
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	check(t, err)
	if res.StatusCode != 200 {
		t.Fatalf("%s %d %s", u.Method, res.StatusCode, body)
	}
	if u.Method == "GET" && !strings.HasPrefix(res.Header.Get("Content-Disposition"), "attachment") {
		t.Fatal("未强制附件下载")
	}
	return string(body)
}

func TestNoStorage(t *testing.T) {
	for _, engine := range []string{config.EngineGin, config.EngineIris14} {
		r := httpapi.NewRegistry()
		r.AccessMiddleware[httpapi.AccessTenantAdmin] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
		check(t, Register(r, nil, nil, nil, config.Storage{}))
		build, err := httpapi.SelectEngine(engine)
		check(t, err)
		h, err := build(r.Routes())
		check(t, err)
		for _, tc := range []struct{ method, path, body string }{
			{"POST", "/init-upload", `{"originalName":"a.txt","expectedSize":1,"mimeType":"text/plain"}`},
			{"POST", "/1/complete-upload", ""},
			{"GET", "/1/download-url", ""},
		} {
			res := httptest.NewRecorder()
			h.ServeHTTP(res, httptest.NewRequest(tc.method, "/api/v1/files"+tc.path, strings.NewReader(tc.body)))
			if res.Code != 503 || !strings.Contains(res.Body.String(), "SERVICE_UNAVAILABLE") {
				t.Fatal(engine, tc.path, res.Code, res.Body)
			}
		}
	}
}
