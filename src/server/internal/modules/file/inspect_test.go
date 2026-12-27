package file

import "testing"

// TestSniff 验证扩展名不会覆盖危险签名。
func TestSniff(t *testing.T) {
	s := service{}
	for _, m := range []string{"text/html", "image/svg+xml", "application/javascript"} {
		if s.allowed(m) {
			t.Fatal(m)
		}
	}
	for _, c := range []struct {
		data, ext, mime string
		accept          bool
	}{
		{"<html><script>alert(1)</script></html>", ".png", "image/png", false},
		{"<svg onload='alert(1)'>", ".txt", "text/plain", false},
		{"a,b\n1,2", ".csv", "text/csv", true},
		{"{}", ".json", "application/json", true},
		{"PK\x03\x04", ".docx", docx, true},
		{"PK\x03\x04", ".xlsx", xlsx, true},
		{"PK\x03\x04", ".png", "image/png", false},
	} {
		if (sniff([]byte(c.data), c.ext, c.mime) == c.mime) != c.accept {
			t.Fatal(c)
		}
	}
	if safeExt("中文.AbC") != ".abc" || safeExt("a.中文") != "" || safeExt("a.12345678901") != "" {
		t.Fatal("扩展名过滤失败")
	}
}
