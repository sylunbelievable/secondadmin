package notification

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"go.uber.org/zap"
	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/queue"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi/middleware"
)

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// 每次新建独立数据库，业务池切换到非所有者且不可绕过行级安全的角色。
func database(t *testing.T) (*db.DB, *sql.DB) {
	raw := os.Getenv("TEST_PG_ADMIN_DSN")
	if raw == "" {
		t.Skip("需要 TEST_PG_ADMIN_DSN")
	}
	u, err := url.Parse(raw)
	check(t, err)
	admin, err := sql.Open("pgx", raw)
	check(t, err)
	t.Cleanup(func() { admin.Close() })
	name := "notify_" + strings.ToLower(rand.Text())
	role := name + "_app"
	exec := func(q string) {
		_, err := admin.Exec(q)
		if err != nil {
			t.Error(err)
		}
	}
	_, err = admin.Exec("CREATE ROLE " + role + " NOLOGIN NOSUPERUSER NOBYPASSRLS")
	check(t, err)
	t.Cleanup(func() { exec("DROP ROLE " + role) })
	_, err = admin.Exec("CREATE DATABASE " + name)
	check(t, err)
	t.Cleanup(func() { exec("DROP DATABASE " + name) })
	u.Path = "/" + name
	q := u.Query()
	q.Del("database")
	q.Del("dbname")
	u.RawQuery = q.Encode()
	ctx := t.Context()
	check(t, db.Migrate(ctx, u.String(), "up"))
	root, err := sql.Open("pgx", u.String())
	check(t, err)
	t.Cleanup(func() { root.Close() })
	_, err = root.Exec("GRANT USAGE ON SCHEMA public TO " + role + "; GRANT SELECT,INSERT,UPDATE ON sys_notifications,sys_notifications,sys_outbox_events,sys_users,sys_departments,sys_roles,sys_user_roles TO " + role + "; INSERT INTO sys_tenants(id,code,name) VALUES(1,'a','A'),(2,'b','B'),(3,'c','C')")
	check(t, err)
	q.Set("role", role)
	u.RawQuery = q.Encode()
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: u.String(), EnableRLS: true, MaxOpenConnections: 1, MaxIdleConnections: 1}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	t.Cleanup(func() { d.Close() })
	var limited bool
	check(t, d.WithPrimary(ctx).Raw(`SELECT NOT rolsuper AND NOT rolbypassrls AND relowner <> r.oid AND relforcerowsecurity FROM pg_roles r,pg_class WHERE rolname=current_user AND relname='sys_notifications'`).Row().Scan(&limited))
	if !limited {
		t.Fatal("测试连接未启用租户隔离")
	}
	_, err = root.Exec(`INSERT INTO sys_departments(id,tenant_id,code,name,ancestors) VALUES(10,1,'a','A','0'),(11,1,'b','B','0,10'),(12,1,'c','C','0,110');
INSERT INTO sys_users(id,tenant_id,username,password_hash,dept_id,status) VALUES(1,1,'a','x',10,1),(2,1,'b','x',11,1),(3,1,'c','x',12,1),(4,1,'d','x',10,2),(5,2,'e','x',NULL,1);
INSERT INTO sys_roles(id,tenant_id,code,name) VALUES(1,1,'a','a'),(2,1,'b','b');
INSERT INTO sys_user_roles(tenant_id,user_id,role_id) VALUES(1,1,1),(1,1,2),(1,2,2),(1,4,1)`)
	check(t, err)
	return d, root
}

func generator(t *testing.T) *idgen.Generator {
	ids, err := idgen.NewStatic(123)
	check(t, err)
	t.Cleanup(func() { ids.Close(context.Background()) })
	return ids
}

// TestValidation 检查站内跳转、元数据及倒计时约束。
func TestValidation(t *testing.T) {
	for _, path := range []string{"//example.org", "javascript:alert(1)", "/\\evil", "/\r\n", "/\t/evil"} {
		in := SendInput{Category: CategoryAlert, Title: "提醒", ActionURL: path}
		if _, err := in.normalize(); err == nil {
			t.Fatal(path)
		}
	}
	for _, in := range []SendInput{
		{Category: CategoryCountdownTodo, Title: "待办"},
		{Category: CategorySystem, Title: "空", Meta: json.RawMessage("null")},
		{Category: CategoryTodo, Title: "空", Meta: []int{1}},
		{Category: CategorySystem, Title: strings.Repeat("字", 201)},
		{Category: CategorySystem, Title: "空", Priority: "other"},
		{Category: "other", Title: "空"},
	} {
		if _, err := in.normalize(); err == nil {
			t.Fatal(in)
		}
	}
}

// TestInbox 验证两个引擎的个人范围、状态转换、受众和发件箱防重。
func TestInbox(t *testing.T) {
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			d, root := database(t)
			ids := generator(t)
			r := httpapi.NewRegistry()
			pass := []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
			r.AccessMiddleware[httpapi.AccessAccount] = pass
			r.AccessMiddleware[httpapi.AccessTenantAdmin] = pass
			check(t, Register(r, d, ids))
			_, err := r.OpenAPI31(httpapi.OpenAPIInfo{})
			check(t, err)
			build, err := httpapi.SelectEngine(engine)
			check(t, err)
			h, err := build(r.Routes())
			check(t, err)
			req := func(uid uint64, path, body string, status int, out any) {
				t.Helper()
				tid := uint64(1)
				if uid == 5 {
					tid = 2
				}
				ctx := auth.WithPrincipal(t.Context(), auth.Principal{TenantID: tid, UserID: uid})
				method := "POST"
				if path == "" || strings.HasPrefix(path, "?") || path == "/summary" {
					method = "GET"
				}
				w := httptest.NewRecorder()
				h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, method, basePath+path, strings.NewReader(body)))
				if w.Code != status {
					t.Fatalf("%s %s %d %s", path, body, w.Code, w.Body)
				}
				if out != nil {
					var res struct{ Data json.RawMessage }
					check(t, json.Unmarshal(w.Body.Bytes(), &res))
					check(t, json.Unmarshal(res.Data, out))
				}
			}
			dispatch := func(target string, count int) {
				t.Helper()
				var out DispatchResult
				req(1, "/dispatch", `{"category":"system","title":"范围",`+target+"}", 200, &out)
				if out.SentCount != count || out.RecipientCount != count {
					t.Fatal(target, out)
				}
			}
			for _, category := range []string{"system", "alert", "todo", "countdown_todo"} {
				body := fmt.Sprintf(`{"targetType":"users","userIds":["1","1"],"priority":"urgent","category":"%s","title":"提醒","dueAt":"%s","bizType":" tickets ","dedupKey":"%s"}`, category, time.Now().Add(time.Minute).UTC().Format(time.RFC3339), category)
				for _, want := range []int{1, 0} {
					var out DispatchResult
					req(1, "/dispatch", body, 200, &out)
					if out.SentCount != want || out.RecipientCount != 1 {
						t.Fatal(out)
					}
				}
			}
			var events int
			check(t, root.QueryRow("SELECT count(*) FROM sys_outbox_events").Scan(&events))
			if events != 4 {
				t.Fatal(events)
			}
			check(t, d.WithTx(db.WithTenant(t.Context(), 2), func(tx *gorm.DB) error {
				var n int
				if err := tx.Raw("SELECT count(*) FROM sys_notifications").Row().Scan(&n); err != nil {
					return err
				}
				if n != 0 {
					return fmt.Errorf("行级安全泄露 %d 行", n)
				}
				return nil
			}))
			var s Summary
			req(1, "/summary", "", 200, &s)
			if s != (Summary{UnreadCount: 4, PendingTodoCount: 2, UrgentCount: 4, DueSoonCount: 1, BadgeCount: 4}) {
				t.Fatal(s)
			}
			var page system.Page[NotificationItem]
			req(1, "?bizType=tickets&keyword=提醒&priority=urgent&unreadOnly=true&todoStatus=pending", "", 200, &page)
			if page.Total != 2 {
				t.Fatal(page)
			}
			first := fmt.Sprintf("/%d", page.Items[0].ID)
			second := fmt.Sprintf("/%d", page.Items[1].ID)
			for _, uid := range []uint64{2, 5} {
				req(uid, "", "", 200, &page)
				if page.Total != 0 {
					t.Fatal(page)
				}
				for _, action := range []string{"/read", "/complete", "/dismiss", "/archive"} {
					req(uid, first+action, "", 404, nil)
				}
			}
			req(1, first+"/read", "", 200, nil)
			req(1, first+"/complete", "", 200, nil)
			req(1, second+"/dismiss", "", 200, nil)
			req(1, second+"/archive", "", 200, nil)
			req(1, "/read-all", `{"category":"alert"}`, 200, nil)
			req(1, "/summary", "", 200, &s)
			if s.BadgeCount != 1 || s.PendingTodoCount != 0 {
				t.Fatal(s)
			}
			req(1, "/read-all", "", 200, nil)
			req(1, "/summary", "", 200, &s)
			if s != (Summary{}) {
				t.Fatal(s)
			}
			req(1, "?includeArchived=true", "", 200, &page)
			if page.Total != 4 {
				t.Fatal(page)
			}
			for _, id := range []string{"4", "5", "99"} {
				req(1, "/dispatch", `{"targetType":"users","userIds":["`+id+`"],"category":"system","title":"无效"}`, 400, nil)
			}
			dispatch(`"targetType":"roles","roleIds":["1","2"]`, 2)
			dispatch(`"targetType":"departments","deptIds":["10"]`, 2)
			dispatch(`"targetType":"departments","deptIds":["10"],"includeSubDepts":false`, 1)
			dispatch(`"targetType":"all_tenant"`, 3)
		})
	}
}

// TestStream 验证真实转发器、JetStream、普通订阅和长连接的完整链路。
func TestStream(t *testing.T) {
	addr := os.Getenv("TEST_FILE_NATS")
	if addr == "" {
		t.Skip("需要独立 TEST_FILE_NATS")
	}
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			d, _ := database(t)
			ids := generator(t)
			ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
			defer cancel()
			cfg := config.NATS{URL: addr, StreamReplicas: 1, StreamMaxAge: time.Hour, AckWait: 5 * time.Second, MaxDeliver: 3, OutboxBatchSize: 64, OutboxPollInterval: 20 * time.Millisecond, OutboxLeaseTTL: 5 * time.Second}
			bus, err := queue.Connect(ctx, cfg, nil)
			check(t, err)
			defer bus.Drain()
			check(t, bus.EnsureTopology(ctx))
			hub := NewHub(bus.Conn(), nil)
			hub.pingInterval = 50 * time.Millisecond
			check(t, hub.Start(ctx))
			defer hub.Close()
			relay := queue.NewOutboxRelay(d.WithPrimary(ctx), bus, cfg, nil)
			done := make(chan error, 1)
			go func() { done <- relay.Run(ctx) }()
			defer func() { cancel(); check(t, <-done) }()
			// 使用与并行导出测试不同的收件人，避免共用消息服务时串扰。
			p := auth.Principal{TenantID: 1, UserID: 3}
			route := StreamRoute(hub, func(h http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					h.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
				})
			})
			build, err := httpapi.SelectEngine(engine)
			check(t, err)
			h, err := build([]httpapi.Route{route})
			check(t, err)
			h, err = middleware.Chain(h, config.HTTP{Engine: engine, RequestTimeout: 30 * time.Millisecond}, zap.NewNop(), nil, nil)
			check(t, err)
			srv := httptest.NewUnstartedServer(h)
			srv.Config.WriteTimeout = 100 * time.Millisecond
			srv.Start()
			defer srv.Close()
			req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+route.Path, nil)
			check(t, err)
			res, err := srv.Client().Do(req)
			check(t, err)
			defer res.Body.Close()
			if res.StatusCode != 200 || !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
				t.Fatal(res)
			}
			reader := bufio.NewReader(res.Body)
			line := func() string {
				t.Helper()
				v, e := reader.ReadString('\n')
				check(t, e)
				return strings.TrimSuffix(v, "\n")
			}
			if line() != "event: connected" || line() != `data: {"ok":true}` || line() != "" {
				t.Fatal("连接帧错误")
			}
			userCtx := auth.WithPrincipal(ctx, p)
			at := time.Now().Add(450 * time.Millisecond)
			check(t, d.WithTx(userCtx, func(tx *gorm.DB) error {
				_, e := Send(userCtx, tx, ids, SendInput{UserIDs: []uint64{2, 3}, Category: CategoryAlert, Title: "延时通知", RemindAt: &at})
				return e
			}))
			s := service{system.Store{DB: d, IDs: ids}}
			summary, err := s.summary(userCtx)
			check(t, err)
			page, err := s.list(userCtx, filter{})
			check(t, err)
			if summary.BadgeCount != 0 || page.Total != 0 {
				t.Fatal("提前显示提醒")
			}
			pings := 0
			for {
				v := line()
				if v == ": ping" {
					pings++
					line()
					continue
				}
				if v != "event: notification" || pings == 0 || time.Now().Before(at) {
					t.Fatal(v, pings)
				}
				data := line()
				if !strings.Contains(data, "延时通知") || strings.Contains(data, "userIds") {
					t.Fatal(data)
				}
				break
			}
			page, err = s.list(userCtx, filter{})
			check(t, err)
			if page.Total != 1 {
				t.Fatal(page)
			}
			hub.Close()
			_, err = io.ReadAll(res.Body)
			check(t, err)
		})
	}
}

// TestHubIsolation 检查身份拒绝、跨租户隔离、慢连接及重复关闭。
func TestHubIsolation(t *testing.T) {
	h := NewHub(nil, nil)
	check(t, h.Start(t.Context()))
	defer h.Close()
	for _, p := range []auth.Principal{{}, {UserID: 1, IsPlatformAdmin: true}} {
		w := httptest.NewRecorder()
		r := httptest.NewRequestWithContext(auth.WithPrincipal(t.Context(), p), "GET", basePath+"/stream", nil)
		StreamHandler(h).ServeHTTP(w, r)
		if w.Code != 401 && w.Code != 403 {
			t.Fatal(w.Code)
		}
	}
	slow, remove := h.subscribe(subscriberKey{1, 1})
	defer remove()
	other, _ := h.subscribe(subscriberKey{2, 1})
	peer, _ := h.subscribe(subscriberKey{1, 2})
	for i := 1; i <= 64; i++ {
		data, err := json.Marshal(event{Type: "notification.created", TenantID: 1, UserIDs: []uint64{1}, NotificationIDs: []uint64{uint64(i)}})
		check(t, err)
		h.receive(&nats.Msg{Subject: EventSubjectPrefix + "1", Data: data})
		h.receive(&nats.Msg{Subject: EventSubjectPrefix + "2", Data: data})
	}
	h.Close()
	if len(other.frames) != 0 || len(peer.frames) != 0 || len(slow.frames) != 32 {
		t.Fatal("订阅隔离或缓冲上限失效")
	}
	var last []byte
	for frame := range slow.frames {
		last = frame
	}
	if !strings.Contains(string(last), `"notificationId":"64"`) {
		t.Fatal(string(last))
	}
}
