package storage

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/url"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/sylunbelievable/secondadmin/server/internal/config"
)

// S3Provider 分离内网读写和浏览器预签名端点。
type S3Provider struct {
	client         *s3.Client
	sign           *s3.PresignClient
	bucket, region string
}

// NewS3Provider 直接对公网地址签名，签名后替换主机会破坏签名。
func NewS3Provider(cfg config.Storage) (*S3Provider, error) {
	if cfg.Bucket == "" || cfg.Region == "" || cfg.AccessKey == "" || cfg.SecretKey == "" {
		return nil, errors.New("对象存储配置不完整")
	}
	client := func(endpoint string) *s3.Client {
		return s3.New(s3.Options{
			Region:                     cfg.Region,
			BaseEndpoint:               optional(endpoint),
			UsePathStyle:               cfg.UsePathStyle,
			Credentials:                credentials.NewStaticCredentialsProvider(cfg.AccessKey, cfg.SecretKey, ""),
			RequestChecksumCalculation: aws.RequestChecksumCalculationWhenRequired,
		})
	}
	internal := client(cfg.Endpoint)
	public := internal
	if cfg.PublicEndpoint != "" {
		public = client(cfg.PublicEndpoint)
	}
	return &S3Provider{internal, s3.NewPresignClient(public), cfg.Bucket, cfg.Region}, nil
}

// Name 返回存储协议名称。
func (p *S3Provider) Name() string { return "s3" }

// Bucket 返回写入桶名。
func (p *S3Provider) Bucket() string { return p.bucket }

func optional(v string) *string {
	if v == "" {
		return nil
	}
	return &v
}

func missing(err error) bool {
	var status interface{ HTTPStatusCode() int }
	var api smithy.APIError
	if errors.As(err, &status) && status.HTTPStatusCode() == 404 {
		return true
	}
	if errors.As(err, &api) {
		switch api.ErrorCode() {
		case "NoSuchKey", "NotFound", "NoSuchVersion", "NoSuchBucket":
			return true
		}
	}
	return false
}

// EnsureBucket 仅供开发与测试环境初始化桶，权限错误直接返回。
func (p *S3Provider) EnsureBucket(ctx context.Context) error {
	_, err := p.client.HeadBucket(ctx, &s3.HeadBucketInput{Bucket: &p.bucket})
	if !missing(err) {
		return err
	}
	in := &s3.CreateBucketInput{Bucket: &p.bucket}
	if p.region != "us-east-1" {
		in.CreateBucketConfiguration = &types.CreateBucketConfiguration{LocationConstraint: types.BucketLocationConstraint(p.region)}
	}
	_, err = p.client.CreateBucket(ctx, in)
	return err
}

func putInput(bucket, key string, m Meta) (*s3.PutObjectInput, error) {
	in := &s3.PutObjectInput{Bucket: &bucket, Key: &key, ContentLength: &m.Size, ContentType: optional(m.ContentType)}
	if m.ChecksumSHA256 != "" {
		sum, err := hex.DecodeString(m.ChecksumSHA256)
		if err != nil || len(sum) != 32 {
			return nil, errors.New("无效的 SHA-256")
		}
		in.ChecksumSHA256 = aws.String(base64.StdEncoding.EncodeToString(sum))
	}
	return in, nil
}

// Put 写入指定长度的对象。
func (p *S3Provider) Put(ctx context.Context, key string, r io.Reader, m Meta) (Meta, error) {
	in, err := putInput(p.bucket, key, m)
	if err != nil {
		return Meta{}, err
	}
	in.Body = r
	out, err := p.client.PutObject(ctx, in)
	if err != nil {
		return Meta{}, err
	}
	m.ETag, m.VersionID = aws.ToString(out.ETag), aws.ToString(out.VersionId)
	return m, nil
}

// Head 获取对象元数据，统一映射不存在的对象。
func (p *S3Provider) Head(ctx context.Context, r Ref) (Meta, error) {
	o, err := p.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: optional(r.VersionID)})
	if missing(err) {
		return Meta{}, ErrNotFound
	}
	if err != nil {
		return Meta{}, err
	}
	sum, _ := base64.StdEncoding.DecodeString(aws.ToString(o.ChecksumSHA256))
	return Meta{Size: aws.ToInt64(o.ContentLength), ContentType: aws.ToString(o.ContentType), ETag: aws.ToString(o.ETag), VersionID: aws.ToString(o.VersionId), ChecksumSHA256: hex.EncodeToString(sum)}, nil
}

// Get 返回对象流，由调用方关闭。
func (p *S3Provider) Get(ctx context.Context, r Ref) (io.ReadCloser, error) {
	o, err := p.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: optional(r.VersionID)})
	if missing(err) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return o.Body, nil
}

// Delete 删除指定版本，重复清理视为成功。
func (p *S3Provider) Delete(ctx context.Context, r Ref) error {
	_, err := p.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: optional(r.VersionID)})
	if missing(err) {
		return nil
	}
	return err
}

// Copy 只保留服务端确认的类型，避免继承客户端可控的元数据。
func (p *S3Provider) Copy(ctx context.Context, r Ref, key, contentType string) (Meta, error) {
	src := (&url.URL{Path: r.Bucket + "/" + r.Key}).EscapedPath()
	if r.VersionID != "" {
		src += "?versionId=" + url.QueryEscape(r.VersionID)
	}
	o, err := p.client.CopyObject(ctx, &s3.CopyObjectInput{Bucket: &p.bucket, Key: &key, CopySource: &src, ContentType: &contentType, MetadataDirective: types.MetadataDirectiveReplace})
	if err != nil {
		return Meta{}, err
	}
	m := Meta{ContentType: contentType, VersionID: aws.ToString(o.VersionId)}
	if o.CopyObjectResult != nil {
		m.ETag = aws.ToString(o.CopyObjectResult.ETag)
	}
	return m, nil
}

func signed(o *v4.PresignedHTTPRequest, expires time.Time, err error) (SignedURL, error) {
	if err != nil {
		return SignedURL{}, err
	}
	h := map[string]string{}
	for k, v := range o.SignedHeader {
		if !strings.EqualFold(k, "Host") {
			h[k] = strings.Join(v, ",")
		}
	}
	return SignedURL{URL: o.URL, Method: o.Method, Headers: h, ExpiresAt: expires}, nil
}

// PresignPut 将长度、类型及可选摘要绑定到短期签名，禁止无期限或不限大小的上传。
func (p *S3Provider) PresignPut(ctx context.Context, key string, opt PresignOptions) (SignedURL, error) {
	if opt.Expires < time.Second || opt.Expires > 7*24*time.Hour || opt.ContentLength <= 0 || opt.ContentType == "" {
		return SignedURL{}, errors.New("无效的上传签名参数")
	}
	in, err := putInput(p.bucket, key, Meta{Size: opt.ContentLength, ContentType: opt.ContentType, ChecksumSHA256: opt.ChecksumSHA256})
	if err != nil {
		return SignedURL{}, err
	}
	expires := time.Now().UTC().Truncate(time.Second).Add(opt.Expires.Truncate(time.Second))
	o, err := p.sign.PresignPutObject(ctx, in, func(o *s3.PresignOptions) { o.Expires = opt.Expires })
	return signed(o, expires, err)
}

// PresignGet 签名同时约束对象版本与附件下载方式。
func (p *S3Provider) PresignGet(ctx context.Context, r Ref, opt PresignOptions) (SignedURL, error) {
	if opt.Expires < time.Second || opt.Expires > 7*24*time.Hour {
		return SignedURL{}, errors.New("无效的下载有效期")
	}
	expires := time.Now().UTC().Truncate(time.Second).Add(opt.Expires.Truncate(time.Second))
	o, err := p.sign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: &r.Bucket, Key: &r.Key, VersionId: optional(r.VersionID), ResponseContentDisposition: optional(opt.ContentDisposition)}, func(o *s3.PresignOptions) { o.Expires = opt.Expires })
	return signed(o, expires, err)
}

// DeleteAllVersions 只清理精确匹配的键，不删除同前缀的其他对象。
func (p *S3Provider) DeleteAllVersions(ctx context.Context, bucket, key string) error {
	in := &s3.ListObjectVersionsInput{Bucket: &bucket, Prefix: &key}
	remove := func(k, id *string) error {
		if aws.ToString(k) != key {
			return nil
		}
		if aws.ToString(id) == "" {
			return errors.New("对象版本编号为空")
		}
		return p.Delete(ctx, Ref{Bucket: bucket, Key: key, VersionID: *id})
	}
	for {
		page, err := p.client.ListObjectVersions(ctx, in)
		if err != nil {
			var api smithy.APIError
			var status interface{ HTTPStatusCode() int }
			if errors.As(err, &status) && status.HTTPStatusCode() == 501 ||
				errors.As(err, &api) && (api.ErrorCode() == "NotImplemented" || api.ErrorCode() == "UnsupportedOperation" || api.ErrorCode() == "NotSupported") {
				return p.Delete(ctx, Ref{Bucket: bucket, Key: key})
			}
			return err
		}
		for _, v := range page.Versions {
			if err := remove(v.Key, v.VersionId); err != nil {
				return err
			}
		}
		for _, v := range page.DeleteMarkers {
			if err := remove(v.Key, v.VersionId); err != nil {
				return err
			}
		}
		if !aws.ToBool(page.IsTruncated) {
			return nil
		}
		if page.NextKeyMarker == nil || aws.ToString(page.NextKeyMarker) == aws.ToString(in.KeyMarker) && aws.ToString(page.NextVersionIdMarker) == aws.ToString(in.VersionIdMarker) {
			return errors.New("对象版本分页标记无效")
		}
		in.KeyMarker, in.VersionIdMarker = page.NextKeyMarker, page.NextVersionIdMarker
	}
}

// EnsureTmpLifecycle 保留其他规则，分开配置过期天数和删除标记清理。
func (p *S3Provider) EnsureTmpLifecycle(ctx context.Context, expireDays int32) error {
	if expireDays <= 0 {
		return errors.New("临时对象过期天数必须为正数")
	}
	const current = "secondadmin-tmp-expiration"
	const markers = "secondadmin-tmp-markers"
	filter := &types.LifecycleRuleFilter{Prefix: aws.String("tmp/")}
	rules := []types.LifecycleRule{
		{ID: aws.String(current), Status: types.ExpirationStatusEnabled, Filter: filter, Expiration: &types.LifecycleExpiration{Days: &expireDays}, NoncurrentVersionExpiration: &types.NoncurrentVersionExpiration{NoncurrentDays: &expireDays}},
		{ID: aws.String(markers), Status: types.ExpirationStatusEnabled, Filter: filter, Expiration: &types.LifecycleExpiration{ExpiredObjectDeleteMarker: aws.Bool(true)}},
	}
	existing, err := p.client.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: &p.bucket})
	if err != nil {
		var api smithy.APIError
		if !errors.As(err, &api) || api.ErrorCode() != "NoSuchLifecycleConfiguration" {
			return err
		}
	} else {
		for _, rule := range existing.Rules {
			if id := aws.ToString(rule.ID); id != current && id != markers {
				rules = append(rules, rule)
			}
		}
	}
	_, err = p.client.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{Bucket: &p.bucket, LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: rules}})
	return err
}
