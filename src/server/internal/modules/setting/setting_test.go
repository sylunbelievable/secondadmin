package setting

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"gorm.io/gorm"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/auth"
	"github.com/sylunbelievable/secondadmin/server/internal/modules/role/system"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/db"
	"github.com/sylunbelievable/secondadmin/server/internal/pkg/idgen"
	"github.com/sylunbelievable/secondadmin/server/internal/transport/httpapi"
)

// TestValidation 检查字节与字符边界、枚举和有限数字。
func TestValidation(t *testing.T) {
	for _, tc := range []struct {
		kind, value string
		valid       bool
	}{
		{"string", strings.Repeat("字", 5461) + "a", true}, {"string", strings.Repeat("字", 5462), false},
		{"number", "-1.25e3", true}, {"number", "NaN", false}, {"number", "+Inf", false}, {"number", "1e309", false}, {"number", "", false},
		{"boolean", "true", true}, {"boolean", "false", true}, {"boolean", "TRUE", false}, {"boolean", "0", false},
		{"json", strings.Repeat(" ", 32766) + "{}", true}, {"json", strings.Repeat(" ", 32767) + "{}", false}, {"json", "{", false}, {"other", "", false},
	} {
		r := record{Key: " x ", Name: " 名 ", ValueType: tc.kind, Value: tc.value}
		if err := r.apply(patch{}); (err == nil) != tc.valid || r.GroupName != "general" || r.Name != "名" || r.Key != "x" {
			t.Errorf("%s 长度 %d 校验错误 %v", tc.kind, len(tc.value), err)
		}
	}
	base := record{GroupName: strings.Repeat("a", 64), Key: strings.Repeat("b", 128), Name: strings.Repeat("名", 128), Description: strings.Repeat("文", 500), ValueType: "string"}
	check(t, base.apply(patch{}))
	for _, change := range []func(*record){
		func(r *record) { r.GroupName += "a" }, func(r *record) { r.GroupName = "a:b" }, func(r *record) { r.Key += "a" }, func(r *record) { r.Key = ".bad" }, func(r *record) { r.Key = " " }, func(r *record) { r.Name = " " }, func(r *record) { r.Name += "字" }, func(r *record) { r.Description += "字" },
	} {
		r := base
		change(&r)
		if r.apply(patch{}) == nil {
			t.Errorf("接受非法记录 %+v", r)
		}
	}
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// TestSettings 使用临时库迁移，业务连接仅授予设置表读写权限。
func TestSettings(t *testing.T) {
	dsn := os.Getenv("SETTING_TEST_DSN")
	if dsn == "" {
		t.Skip("需要 SETTING_TEST_DSN 指向独立临时库")
	}
	ctx := t.Context()
	check(t, db.Migrate(ctx, dsn, "up"))
	admin, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn, MaxIdleConnections: 2})
	check(t, err)
	defer admin.Close()
	ids, err := idgen.NewStatic(103)
	check(t, err)
	defer ids.Close(ctx)
	sql := admin.WithPrimary(ctx)
	role := fmt.Sprintf("setting_test_%d", ids.Next())
	check(t, sql.Exec("CREATE ROLE "+role+" NOLOGIN NOBYPASSRLS").Error)
	defer func() { check(t, sql.Exec("DROP OWNED BY "+role).Error); check(t, sql.Exec("DROP ROLE "+role).Error) }()
	check(t, sql.Exec("GRANT SELECT,INSERT,UPDATE,DELETE ON sys_settings TO "+role).Error)
	sep := "?"
	if strings.Contains(dsn, "?") {
		sep = "&"
	}
	d, err := db.OpenDatabase(ctx, config.Database{WriteDSN: dsn + sep + "role=" + role, MaxIdleConnections: 3, EnableRLS: true}, db.WithTenantTables(db.TenantTableNames()))
	check(t, err)
	defer d.Close()
	var enforced bool
	check(t, d.WithPrimary(ctx).Raw(`SELECT relforcerowsecurity AND row_security_active(oid) AND relowner<>current_user::regrole
 AND NOT (SELECT rolbypassrls FROM pg_roles WHERE rolname=current_user)
 FROM pg_class WHERE oid='sys_settings'::regclass`).Row().Scan(&enforced))
	if !enforced {
		t.Fatal("应用角色未受强制行级安全约束")
	}
	for _, engine := range []string{"gin", "iris14"} {
		t.Run(engine, func(t *testing.T) {
			tid, other := ids.Next(), ids.Next()
			for _, id := range []uint64{tid, other} {
				check(t, sql.Exec("INSERT INTO sys_tenants(id,code,name) VALUES(?,?,'测试')", id, fmt.Sprint(id)).Error)
			}
			testRoutes(t, d, ids, engine, tid, other)
		})
	}
}

func testRoutes(t *testing.T, d *db.DB, ids *idgen.Generator, engine string, tid, other uint64) {
	ctx := t.Context()
	reg := httpapi.NewRegistry()
	for _, level := range []httpapi.AccessLevel{httpapi.AccessTenantAdmin, httpapi.AccessPlatformAdmin} {
		reg.AccessMiddleware[level] = []httpapi.Middleware{func(h http.Handler) http.Handler { return h }}
	}
	check(t, Register(reg, d, ids))
	build, err := httpapi.SelectEngine(engine)
	check(t, err)
	h, err := build(reg.Routes())
	check(t, err)
	uid := ids.Next()
	call := func(tenant uint64, want int, method, suffix, body string) []byte {
		t.Helper()
		path := "/api/v1/settings"
		if tenant == 0 {
			path = "/api/v1/platform/settings"
		}
		c := auth.WithPrincipal(ctx, auth.Principal{TenantID: tenant, UserID: uid, IsPlatformAdmin: tenant == 0})
		req := httptest.NewRequestWithContext(c, method, path+suffix, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Tenant-ID", fmt.Sprint(other))
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if strings.Contains(w.Body.String(), "hidden-") {
			t.Fatal("响应泄露敏感值")
		}
		if w.Code != want {
			t.Fatalf("%s %s 期望 %d 实际 %d %s", method, path+suffix, want, w.Code, w.Body)
		}
		return w.Body.Bytes()
	}
	item := func(raw []byte) SettingItem {
		t.Helper()
		var out struct{ Data SettingItem }
		check(t, json.Unmarshal(raw, &out))
		r := out.Data
		if r.ID == 0 || r.UpdatedBy == nil || *r.UpdatedBy != uid || r.CreatedAt.IsZero() || r.UpdatedAt.IsZero() || r.IsSecret && r.Value != "" {
			t.Fatal(r)
		}
		return r
	}
	scopes := []uint64{tid, other, 0}
	rows := map[uint64]SettingItem{}
	const create = `{"groupName":" svc ","key":" api.key ","name":" Token ","valueType":"string","isSecret":true,"value":"hidden-%d"}`
	for _, id := range scopes {
		body := fmt.Sprintf(create, id)
		r := item(call(id, 200, "POST", "", body))
		if !r.IsSecret || !r.HasValue || r.GroupName != "svc" || r.Key != "api.key" || r.Name != "Token" || (id == 0) != (r.Scope == "platform") {
			t.Fatal(r)
		}
		rows[id] = r
		call(id, 409, "POST", "", body)
		call(id, 400, "POST", "", `{"name":"缺少键","valueType":"string"}`)
		call(id, 400, "POST", "", `{"name":"无效","key":"invalid","valueType":"number","value":"NaN"}`)
	}
	// 绕开应用查询条件，直接验证数据库只能看到当前作用域的记录。
	for _, id := range scopes {
		s := service{Store: system.Store{DB: d}, scope: rows[id].Scope}
		check(t, s.transaction(db.WithTenant(ctx, id), func(tx *gorm.DB, _ uint64) error {
			var visible []uint64
			if err := tx.Raw("SELECT id FROM sys_settings WHERE key='api.key'").Scan(&visible).Error; err != nil {
				return err
			}
			if len(visible) != 1 || visible[0] != rows[id].ID {
				return fmt.Errorf("作用域 %d 可见 %v", id, visible)
			}
			return nil
		}))
	}
	var count int
	check(t, d.WithPrimary(ctx).Raw("SELECT count(*) FROM sys_settings").Row().Scan(&count))
	if count != 0 {
		t.Fatal("连接复用后残留作用域")
	}
	for _, id := range []uint64{other, 0} {
		if _, _, err := GetValue(db.WithTenant(ctx, tid), d, rows[id].Scope, id, "api.key"); err == nil {
			t.Fatal("允许越权读取")
		}
	}
	for _, id := range scopes {
		uid = ids.Next()
		r := rows[id]
		path := fmt.Sprintf("/%d", r.ID)
		for _, foreign := range scopes {
			if foreign != id {
				call(foreign, 404, "PATCH", path, `{"name":"非法"}`)
				call(foreign, 404, "DELETE", path, "")
			}
		}
		read := func(want string, exists bool) {
			t.Helper()
			got, found, err := GetValue(ctx, d, r.Scope, id, r.Key)
			check(t, err)
			if found != exists || got != want {
				t.Fatal("内部读取结果错误")
			}
		}
		list := func(query string, want int64) {
			t.Helper()
			var out struct{ Data system.Page[SettingItem] }
			check(t, json.Unmarshal(call(id, 200, "GET", query, ""), &out))
			p := out.Data
			if p.Total != want || len(p.Items) != int(want) || want == 1 && (p.Items[0].ID != r.ID || !p.Items[0].HasValue || !p.Items[0].IsSecret || p.Items[0].Value != "" || p.PageSize != 1) {
				t.Fatal(p)
			}
		}
		list("?groupName=svc&keyword=token&page=1&pageSize=1", 1)
		list("?keyword=hidden", 0)
		list("?groupName=general", 0)
		call(id, 400, "GET", "?pageSize=201", "")
		for _, body := range []string{`{}`, `{"value":""}`, `{"description":"更新"}`} {
			x := item(call(id, 200, "PATCH", path, body))
			if !x.HasValue || !x.IsSecret {
				t.Fatal(x)
			}
			read(fmt.Sprintf("hidden-%d", id), true)
		}
		call(id, 400, "PATCH", path, `{"isSecret":false}`)
		call(id, 400, "PATCH", path, `{"isSecret":false,"value":""}`)
		read(fmt.Sprintf("hidden-%d", id), true)
		if x := item(call(id, 200, "PATCH", path, `{"isSecret":false,"value":"public"}`)); x.Value != "public" || x.IsSecret {
			t.Fatal(x)
		}
		item(call(id, 200, "PATCH", path, `{"isSecret":true,"value":"hidden-new"}`))
		read("hidden-new", true)
		if x := item(call(id, 200, "PATCH", path, `{"clearValue":true}`)); x.HasValue || !x.IsSecret {
			t.Fatal(x)
		}
		read("", true)
		for _, pair := range [][2]string{{"number", "2.5"}, {"boolean", "false"}, {"json", "[1]"}} {
			item(call(id, 200, "PATCH", path, fmt.Sprintf(`{"valueType":%q,"value":%q}`, pair[0], pair[1])))
			call(id, 400, "PATCH", path, `{"clearValue":true}`)
			call(id, 400, "PATCH", path, `{"value":"bad"}`)
			read(pair[1], true)
		}
		item(call(id, 200, "PATCH", path, `{"valueType":"string","isSecret":false,"clearValue":true}`))
		read("", true)
		second := item(call(id, 200, "POST", "", `{"name":"第二项","key":"second","valueType":"string"}`))
		call(id, 409, "PATCH", path, `{"key":"second"}`)
		call(id, 204, "DELETE", fmt.Sprintf("/%d", second.ID), "")
		call(id, 204, "DELETE", path, "")
		read("", false)
		call(id, 404, "DELETE", path, "")
	}
}
