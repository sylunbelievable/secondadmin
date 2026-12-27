package storage

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
)

// TestEndpoints 验证浏览器签名与内部请求分离，以及重复删除的语义。
func TestEndpoints(t *testing.T) {
	server := httptest.NewServer(http.NotFoundHandler())
	defer server.Close()
	p, err := NewS3Provider(config.Storage{Endpoint: server.URL, PublicEndpoint: "https://public.example", Region: "us-east-1", AccessKey: "test", SecretKey: "test", Bucket: "test", UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	signed, err := p.PresignPut(ctx, "tmp/1/test", PresignOptions{Expires: time.Minute, ContentType: "text/plain", ContentLength: 12, ChecksumSHA256: strings.Repeat("a", 64)})
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(signed.URL)
	if err != nil || u.Host != "public.example" || !strings.Contains(u.Query().Get("X-Amz-SignedHeaders"), "content-length;content-type;host") {
		t.Fatal(u, err)
	}
	ref := Ref{Bucket: p.Bucket(), Key: "absent"}
	if _, err = p.Head(ctx, ref); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	if err = p.Delete(ctx, ref); err != nil {
		t.Fatal(err)
	}
}
