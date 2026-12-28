package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeTempConfig(t *testing.T, content string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "config.dev.yaml"), []byte(content), 0o600); err != nil {
		t.Fatalf("write config: %v", err)
	}
	return dir
}

func TestLoadDefaultsAndEngineSelection(t *testing.T) {
	dir := writeTempConfig(t, `
database:
  writeDsn: "postgres://app:secret@127.0.0.1:5432/secondadmin?sslmode=disable"
`)
	t.Setenv("APP_ENV", "dev")
	t.Setenv("HTTP_ENGINE", "")
	t.Setenv("DB_WRITE_DSN", "")
	t.Setenv("DB_WRITER_DSN", "")
	t.Setenv("DB_DSN", "")
	t.Setenv("DB_READ_DSNS_JSON", "")

	cfg, err := LoadFromDir(dir)
	if err != nil {
		t.Fatalf("LoadFromDir failed: %v", err)
	}
	if cfg.HTTP.Engine != EngineGin {
		t.Fatalf("expected default engine %q, got %q", EngineGin, cfg.HTTP.Engine)
	}

	t.Setenv("HTTP_ENGINE", "iris14")
	cfg, err = LoadFromDir(dir)
	if err != nil {
		t.Fatalf("LoadFromDir iris14 failed: %v", err)
	}
	if cfg.HTTP.Engine != EngineIris14 {
		t.Fatalf("expected iris14, got %q", cfg.HTTP.Engine)
	}

	t.Setenv("HTTP_ENGINE", "fiber")
	if _, err := LoadFromDir(dir); err == nil {
		t.Fatal("expected error for invalid HTTP_ENGINE")
	}
}

func TestWriteDSNAndReadDSNsJSONValidation(t *testing.T) {
	dir := writeTempConfig(t, `
http:
  engine: gin
`)
	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_WRITE_DSN", "postgres://a@127.0.0.1:5432/db")
	t.Setenv("DB_WRITER_DSN", "postgres://a@127.0.0.1:5432/db")
	t.Setenv("DB_DSN", "")
	if _, err := LoadFromDir(dir); err == nil {
		t.Fatal("expected error when legacy DB_WRITER_DSN is set")
	}

	t.Setenv("DB_WRITER_DSN", "")
	t.Setenv("DB_DSN", "postgres://a@127.0.0.1:5432/db")
	if _, err := LoadFromDir(dir); err == nil {
		t.Fatal("expected error when legacy DB_DSN is set")
	}

	t.Setenv("DB_DSN", "")
	t.Setenv("DB_READ_DSNS_JSON", `["postgres://r1@127.0.0.1:5433/db?options=-c%20search_path%3Da,b"]`)
	cfg, err := LoadFromDir(dir)
	if err != nil {
		t.Fatalf("LoadFromDir with JSON read DSNs failed: %v", err)
	}
	if len(cfg.Database.ReadDSNs) != 1 {
		t.Fatalf("expected 1 read DSN (no comma split), got %d", len(cfg.Database.ReadDSNs))
	}

	for _, bad := range []string{"postgres://a,postgres://b", "null", `[null]`, `[123]`, `["postgres://ok", null]`} {
		t.Setenv("DB_READ_DSNS_JSON", bad)
		if _, err := LoadFromDir(dir); err == nil {
			t.Fatalf("expected error for invalid DB_READ_DSNS_JSON=%s", bad)
		}
	}

	t.Setenv("DB_READ_DSNS_JSON", "[]")
	t.Setenv("DB_ENABLE_RLS", "true")
	cfg, err = LoadFromDir(dir)
	if err != nil || !cfg.Database.EnableRLS {
		t.Fatalf("expected DB_ENABLE_RLS=true to load cleanly, got cfg=%+v err=%v", cfg.Database, err)
	}
}

func TestProductionJWTSecret(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_WRITE_DSN", "postgres://app@localhost/test")
	cfg, err := LoadFromDir(writeTempConfig(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	cfg.Environment = "prod"
	cfg.Auth.Cookie.Secure = true
	cfg.Auth.JWTSecret = strings.Repeat("x", 32)
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
	for _, secret := range []string{"  " + strings.Repeat("x", 31) + "  ", "dev-only-secret-change-in-production-32bytes"} {
		cfg.Auth.JWTSecret = secret
		if err := cfg.Validate(); err == nil || !strings.Contains(err.Error(), "JWT_SECRET") {
			t.Fatal("弱密钥未被拒绝", err)
		}
	}
}

func TestProductionStorageEndpointsRequireHTTPS(t *testing.T) {
	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_WRITE_DSN", "postgres://app@localhost/test")
	base, err := LoadFromDir(writeTempConfig(t, "{}"))
	if err != nil {
		t.Fatal(err)
	}
	base.Environment = "prod"
	base.Auth.Cookie.Secure = true
	base.Auth.JWTSecret = strings.Repeat("k", 32)

	// 未启用存储桶时允许留空端点
	if err := base.Validate(); err != nil {
		t.Fatalf("prod without storage bucket should pass: %v", err)
	}

	// 启用存储桶且双端点均为合法 HTTPS 时通过
	okCfg := base
	okCfg.Storage.Bucket = "secondadmin-prod"
	okCfg.Storage.Endpoint = "https://s3.internal.example.com"
	okCfg.Storage.PublicEndpoint = "https://s3.example.com:8443"
	if err := okCfg.Validate(); err != nil {
		t.Fatalf("prod with https storage endpoints should pass: %v", err)
	}

	// 明文 HTTP、空端点或无主机的 URL 在生产均必须拒绝
	badCases := []struct {
		name           string
		endpoint       string
		publicEndpoint string
		wantField      string
	}{
		{"http internal endpoint", "http://storage:9000", "https://s3.example.com", "storage.endpoint"},
		{"http public endpoint", "https://s3.example.com", "http://storage:9000", "storage.publicEndpoint"},
		{"empty internal endpoint", "", "https://s3.example.com", "storage.endpoint"},
		{"empty public endpoint", "https://s3.example.com", "", "storage.publicEndpoint"},
		{"missing host", "https://", "https://s3.example.com", "storage.endpoint"},
		{"missing scheme", "s3.example.com", "https://s3.example.com", "storage.endpoint"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := base
			cfg.Storage.Bucket = "secondadmin-prod"
			cfg.Storage.Endpoint = tc.endpoint
			cfg.Storage.PublicEndpoint = tc.publicEndpoint
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), tc.wantField) {
				t.Fatalf("expected error mentioning %s, got %v", tc.wantField, err)
			}
		})
	}

	// staging 环境仍允许内置 local-s3 使用明文 HTTP
	stg := base
	stg.Environment = "staging"
	stg.Storage.Bucket = "secondadmin"
	stg.Storage.Endpoint = "http://storage:9000"
	stg.Storage.PublicEndpoint = "http://127.0.0.1:9000"
	if err := stg.Validate(); err != nil {
		t.Fatalf("staging with local-s3 http endpoints should pass: %v", err)
	}
}

func TestTenancyModeConfig(t *testing.T) {
	dir := writeTempConfig(t, `
database:
  writeDsn: "postgres://app:secret@127.0.0.1:5432/secondadmin?sslmode=disable"
`)
	t.Setenv("APP_ENV", "dev")
	t.Setenv("TENANCY_MODE", "")
	t.Setenv("AUTH_SINGLE_TENANT_CODE", "")
	cfg, err := LoadFromDir(dir)
	if err != nil {
		t.Fatalf("默认多租户配置加载失败: %v", err)
	}
	if cfg.Auth.TenancyMode != TenancyMulti || cfg.Auth.SingleTenantCode != "default" {
		t.Fatalf("默认租户模式异常: %+v", cfg.Auth)
	}

	t.Setenv("TENANCY_MODE", "SINGLE")
	t.Setenv("AUTH_SINGLE_TENANT_CODE", "Acme")
	cfg, err = LoadFromDir(dir)
	if err != nil {
		t.Fatalf("单租户配置加载失败: %v", err)
	}
	if cfg.Auth.TenancyMode != TenancySingle || cfg.Auth.SingleTenantCode != "acme" {
		t.Fatalf("单租户规范化异常: %+v", cfg.Auth)
	}

	t.Setenv("TENANCY_MODE", "hybrid")
	if _, err := LoadFromDir(dir); err == nil {
		t.Fatal("非法 TENANCY_MODE 未被拒绝")
	}

	t.Setenv("TENANCY_MODE", "single")
	cfg.Auth.TenancyMode = TenancySingle
	cfg.Auth.SingleTenantCode = "  "
	if err := cfg.Validate(); err == nil {
		t.Fatal("单租户模式下空 SingleTenantCode 未被拒绝")
	}
}
