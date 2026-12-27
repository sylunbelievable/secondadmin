// Package storage 为文件服务提供私有对象存储接口。
package storage

import (
	"context"
	"errors"
	"io"
	"time"
)

// ErrNotFound 表示对象或指定版本不存在。
var ErrNotFound = errors.New("对象不存在")

// Ref 指向桶中的对象，可固定到指定版本。
type Ref struct{ Bucket, Key, VersionID string }

// Meta 使用十六进制表示 SHA-256。
type Meta struct {
	Size                                         int64
	ContentType, ETag, ChecksumSHA256, VersionID string
}

// PresignOptions 限定授权时长、上传内容和下载文件名。
type PresignOptions struct {
	Expires                            time.Duration
	ContentType                        string
	ContentLength                      int64
	ChecksumSHA256, ContentDisposition string
}

// SignedURL 包含客户端必须携带的签名请求头。
type SignedURL struct {
	URL       string            `json:"url"`
	Method    string            `json:"method"`
	Headers   map[string]string `json:"headers,omitempty"`
	ExpiresAt time.Time         `json:"expiresAt"`
}

// Provider 隔离对象存储协议，写入只使用配置桶。
type Provider interface {
	Name() string
	Bucket() string
	Put(context.Context, string, io.Reader, Meta) (Meta, error)
	Get(context.Context, Ref) (io.ReadCloser, error)
	Delete(context.Context, Ref) error
	DeleteAllVersions(context.Context, string, string) error
	Head(context.Context, Ref) (Meta, error)
	Copy(context.Context, Ref, string, string) (Meta, error)
	PresignPut(context.Context, string, PresignOptions) (SignedURL, error)
	PresignGet(context.Context, Ref, PresignOptions) (SignedURL, error)
}
