package storage

import (
	"context"
	"errors"
	"io"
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

func TestDeleteAllVersions(t *testing.T) {
	for _, mode := range []string{"versions", "unsupported", "denied"} {
		t.Run(mode, func(t *testing.T) {
			deleted := make(chan string, 8)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method == "DELETE" {
					if r.URL.Path != "/test/tmp/a" {
						t.Error(r.URL)
					}
					deleted <- q.Get("versionId")
					w.WriteHeader(204)
					return
				}
				if !q.Has("versions") || q.Get("prefix") != "tmp/a" {
					t.Error(r.URL)
				}
				switch mode {
				case "unsupported":
					w.WriteHeader(400)
					w.Write([]byte("<Error><Code>NotImplemented</Code></Error>"))
				case "denied":
					w.WriteHeader(403)
					w.Write([]byte("<Error><Code>AccessDenied</Code></Error>"))
				default:
					if q.Get("key-marker") == "" {
						w.Write([]byte(`<ListVersionsResult><IsTruncated>true</IsTruncated><NextKeyMarker>tmp/a</NextKeyMarker><NextVersionIdMarker>one</NextVersionIdMarker><Version><Key>tmp/a</Key><VersionId>one</VersionId></Version><Version><Key>tmp/ab</Key><VersionId>other</VersionId></Version></ListVersionsResult>`))
					} else {
						if q.Get("key-marker") != "tmp/a" || q.Get("version-id-marker") != "one" {
							t.Error(r.URL)
						}
						w.Write([]byte(`<ListVersionsResult><Version><Key>tmp/a</Key><VersionId>two</VersionId></Version><DeleteMarker><Key>tmp/a</Key><VersionId>marker</VersionId></DeleteMarker><DeleteMarker><Key>tmp/ab</Key><VersionId>skip</VersionId></DeleteMarker></ListVersionsResult>`))
					}
				}
			}))
			defer server.Close()
			p, err := NewS3Provider(config.Storage{Endpoint: server.URL, Region: "us-east-1", Bucket: "test", AccessKey: "test", SecretKey: "test", UsePathStyle: true})
			if err != nil {
				t.Fatal(err)
			}
			err = p.DeleteAllVersions(t.Context(), "test", "tmp/a")
			if (err != nil) != (mode == "denied") {
				t.Fatal(err)
			}
			want := map[string][]string{"versions": {"one", "two", "marker"}, "unsupported": {""}}[mode]
			if len(deleted) != len(want) {
				t.Fatal(len(deleted))
			}
			for _, id := range want {
				if got := <-deleted; got != id {
					t.Fatal(got)
				}
			}
		})
	}
}

func TestEnsureTmpLifecycle(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !r.URL.Query().Has("lifecycle") {
			t.Error(r.URL)
		}
		switch r.Method {
		case http.MethodGet:
			w.Write([]byte(`<LifecycleConfiguration><Rule><ID>keep</ID><Status>Enabled</Status><Filter><Prefix>other/</Prefix></Filter><Expiration><Days>30</Days></Expiration></Rule></LifecycleConfiguration>`))
		case http.MethodPut:
			data, err := io.ReadAll(r.Body)
			if err != nil {
				t.Error(err)
			}
			body := string(data)
			for _, part := range []string{"<ID>keep</ID>", "<Days>3</Days>", "<NoncurrentDays>3</NoncurrentDays>", "<ExpiredObjectDeleteMarker>true</ExpiredObjectDeleteMarker>"} {
				if !strings.Contains(body, part) {
					t.Error(body, part)
				}
			}
			if strings.Count(body, "<Prefix>tmp/</Prefix>") != 2 {
				t.Error(body)
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error(r.Method)
		}
	}))
	defer server.Close()
	p, err := NewS3Provider(config.Storage{Endpoint: server.URL, Region: "us-east-1", Bucket: "test", AccessKey: "test", SecretKey: "test", UsePathStyle: true})
	if err != nil {
		t.Fatal(err)
	}
	if err := p.EnsureTmpLifecycle(t.Context(), 3); err != nil {
		t.Fatal(err)
	}
}
