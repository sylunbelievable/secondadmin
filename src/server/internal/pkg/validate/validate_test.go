package validate

import (
	"slices"
	"strings"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/apperr"
)

func TestValid(t *testing.T) {
	var v Validator
	v.Required("a", " 字 ").MinRunes("a", "中🙂", 2).MaxRunes("a", "中🙂", 2).
		RangeInt("n", 1, 1, 2).RangeInt("n", 2, 1, 2).Email("e", "").Email("e", "a+b@example.com").
		Phone("p", "").Phone("p", "+8613800000000").Phone("p", "13800000000").Phone("p", "010-12345678").
		Code("c", "a_1.2:b-c").Code("c", strings.Repeat("x", 64)).Path("path", "/a/b").
		HTTPSURL("url", "https://example.org/a?q=1").URL("url", "http://localhost:8080").
		Password("pw", "密码密码").Password("pw", strings.Repeat("汉", 24)).When(false, "x", "错误")
	if OneOf(&v, "n", 2, 1, 2).Err() != nil || v.HasErrors() {
		t.Fatal(v.fields)
	}
}

func TestValidationDetails(t *testing.T) {
	v := New().Required("a", " \t").MinRunes("a", "汉", 2, "太短").MaxRunes("b", "汉字", 1).
		RangeInt("quota.maxStorageBytes", -1, 0, 10).Email("e", "张三 <a@example.com>").Email("e", "x@-bad.com").Email("e", "x@local").Email("e", "bad").
		Phone("p", "123456").Phone("p", "12+345678").Phone("p", strings.Repeat("1", 21)).
		Code("c", "_abc").Code("c", "Abc").Code("c", strings.Repeat("x", 65)).
		Path("path", "a").Path("path", "/a b").Path("path", "/?").Path("path", "/#").
		HTTPSURL("secure", "http://example.com").URL("url", "ftp://example.com").URL("url", "https:///").
		Password("pw", "12345678901").Password("pw", strings.Repeat("汉", 25)).Password("pw", "123456789012\xff").
		Add("custom", "错误").When(true, "custom", "错误二")
	e := apperr.From(OneOf(v, "n", 3, 1, 2).Err())
	if !v.HasErrors() || e.Code != "VALIDATION_ERROR" || e.HTTPStatus != 400 || e.Message != "请求参数校验失败" {
		t.Fatal(e)
	}
	fields := e.Details.(map[string]any)["fields"].(map[string][]string)
	v.fields["a"][0] = "改变"
	v.Add("later", "新增")
	if !slices.Equal(fields["a"], []string{"不能为空", "太短"}) || fields["later"] != nil {
		t.Fatal(fields)
	}
	for k, n := range map[string]int{"b": 1, "quota.maxStorageBytes": 1, "e": 4, "p": 3, "c": 3, "path": 4, "secure": 1, "url": 2, "pw": 3, "custom": 2, "n": 1} {
		if len(fields[k]) != n {
			t.Errorf("%s: %v", k, fields[k])
		}
	}
}
