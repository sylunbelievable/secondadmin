package tenant

import (
	"encoding/json"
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
