package file

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"testing"

	"github.com/sylunbelievable/secondadmin/server/internal/pkg/storage"
)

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
		{"PK\x03\x04", ".docx", docx, false},
		{"PK\x03\x04", ".xlsx", xlsx, false},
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

type archiveProvider struct {
	storage.Provider
	data []byte
}

func (p archiveProvider) Get(context.Context, storage.Ref) (io.ReadCloser, error) {
	return io.NopCloser(bytes.NewReader(p.data)), nil
}

func TestOfficeArchive(t *testing.T) {
	for _, tc := range []struct{ ext, mime, main string }{{".docx", docx, "word/document.xml"}, {".xlsx", xlsx, "xl/workbook.xml"}} {
		t.Run(tc.ext, func(t *testing.T) {
			for _, test := range []struct {
				names []string
				valid bool
			}{
				{[]string{"[Content_Types].xml", tc.main}, true},
				{[]string{"plain.txt"}, false},
				{[]string{"[Content_Types].xml"}, false},
				{[]string{tc.main}, false},
				{append([]string{"[Content_Types].xml", tc.main}, make([]string, 2047)...), false},
			} {
				var buf bytes.Buffer
				w := zip.NewWriter(&buf)
				for _, name := range test.names {
					if name == "" {
						name = "extra"
					}
					entry, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
					check(t, err)
					_, err = entry.Write(make([]byte, 1024))
					check(t, err)
				}
				check(t, w.Close())
				s := service{provider: archiveProvider{data: buf.Bytes()}}
				f := record{FileItem: FileItem{OriginalName: "sample" + tc.ext, MIMEType: tc.mime, ExpectedSize: int64(buf.Len())}}
				if err := s.inspect(t.Context(), storage.Ref{}, f); (err == nil) != test.valid {
					t.Fatal(len(test.names), err)
				}
			}
		})
	}
}
