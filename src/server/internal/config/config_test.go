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
