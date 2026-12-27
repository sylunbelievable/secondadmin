package config

import (
	"os"
	"path/filepath"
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

func TestWriteDSNConflictAndReadDSNsJSON(t *testing.T) {
	dir := writeTempConfig(t, `
http:
  engine: gin
`)
	t.Setenv("APP_ENV", "dev")
	t.Setenv("DB_WRITE_DSN", "postgres://a@127.0.0.1:5432/db")
	t.Setenv("DB_WRITER_DSN", "postgres://b@127.0.0.1:5432/db")
	t.Setenv("DB_DSN", "")
	if _, err := LoadFromDir(dir); err == nil {
		t.Fatal("expected conflict error when DB_WRITE_DSN and DB_WRITER_DSN differ")
	}

	t.Setenv("DB_WRITER_DSN", "")
	t.Setenv("DB_READ_DSNS_JSON", `["postgres://r1@127.0.0.1:5433/db?options=-c%20search_path%3Da,b"]`)
	cfg, err := LoadFromDir(dir)
	if err != nil {
		t.Fatalf("LoadFromDir with JSON read DSNs failed: %v", err)
	}
	if len(cfg.Database.ReadDSNs) != 1 {
		t.Fatalf("expected 1 read DSN (no comma split), got %d", len(cfg.Database.ReadDSNs))
	}

	t.Setenv("DB_READ_DSNS_JSON", "postgres://a,postgres://b")
	if _, err := LoadFromDir(dir); err == nil {
		t.Fatal("expected error for non-JSON DB_READ_DSNS_JSON")
	}
}
