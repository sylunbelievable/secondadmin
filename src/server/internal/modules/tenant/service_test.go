package tenant

import (
	"encoding/json"
	"strings"
	"testing"
)

// TestPatchExpiry 验证未传入、清空、设置及格式错误四类更新。
func TestPatchExpiry(t *testing.T) {
	for _, tc := range []struct {
		body string
		want expiry
		bad  bool
	}{
		{`{}`, "", false},
		{`{"expiresAt":null}`, "null", false},
		{`{"expiresAt":"2030-01-01T00:00:00Z"}`, "2030-01-01T00:00:00Z", false},
		{`{"expiresAt":"tomorrow"}`, "", true},
	} {
		var in patchTenantInput
		err := json.Unmarshal([]byte(tc.body), &in)
		if (err != nil) != tc.bad || in.ExpiresAt != tc.want {
			t.Fatalf("到期时间解析错误 %s", tc.body)
		}
	}
}

// TestAdminValidation 验证初始账号必须成对提供，并区分密码字符和字节限制。
func TestAdminValidation(t *testing.T) {
	const password = "abcdefghijkl"
	for _, in := range []createTenantInput{
		{AdminUsername: "a"}, {AdminPassword: password}, {AdminUsername: "a b", AdminPassword: password},
		{AdminUsername: "a\x01", AdminPassword: password}, {AdminUsername: strings.Repeat("人", 43), AdminPassword: password},
		{AdminUsername: strings.Repeat("人", 129), AdminPassword: password},
		{AdminUsername: "a", AdminPassword: strings.Repeat("密", 11)}, {AdminUsername: "a", AdminPassword: strings.Repeat("密", 25)},
	} {
		if _, err := in.adminHash(); err == nil {
			t.Fatal("错误接受无效管理员参数")
		}
	}
}
