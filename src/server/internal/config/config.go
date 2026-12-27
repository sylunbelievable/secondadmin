package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	EngineGin    = "gin"
	EngineIris14 = "iris14"
)

// Config holds all runtime settings for the SecondAdmin backend.
type Config struct {
	Environment string   `mapstructure:"-"`
	HTTP        HTTP     `mapstructure:"http"`
	Database    Database `mapstructure:"database"`
	Redis       Redis    `mapstructure:"redis"`
	Log         Log      `mapstructure:"log"`
}

// HTTP configures the swappable HTTP transport layer and server budgets.
type HTTP struct {
	Engine            string        `mapstructure:"engine"`
	Addr              string        `mapstructure:"addr"`
	ReadHeaderTimeout time.Duration `mapstructure:"readHeaderTimeout"`
	ReadTimeout       time.Duration `mapstructure:"readTimeout"`
	WriteTimeout      time.Duration `mapstructure:"writeTimeout"`
	IdleTimeout       time.Duration `mapstructure:"idleTimeout"`
	RequestTimeout    time.Duration `mapstructure:"requestTimeout"`
	ShutdownTimeout   time.Duration `mapstructure:"shutdownTimeout"`
	DrainDelay        time.Duration `mapstructure:"drainDelay"`
	MaxBodyBytes      int64         `mapstructure:"maxBodyBytes"`
	TrustedProxies    []string      `mapstructure:"trustedProxies"`
	CORSOrigins       []string      `mapstructure:"corsOrigins"`
}

// Database configures PostgreSQL 17 + pgvector with automatic read-write collapse.
type Database struct {
	WriteDSN              string        `mapstructure:"writeDsn"`
	ReadDSNs              []string      `mapstructure:"readDsns"`
	MaxOpenConnections    int           `mapstructure:"maxOpenConnections"`
	MaxIdleConnections    int           `mapstructure:"maxIdleConnections"`
	ConnectionMaxLifetime time.Duration `mapstructure:"connectionMaxLifetime"`
	ConnectionMaxIdleTime time.Duration `mapstructure:"connectionMaxIdleTime"`
	ProbeInterval         time.Duration `mapstructure:"probeInterval"`
	ProbeTimeout          time.Duration `mapstructure:"probeTimeout"`
	MaxReplicaLagBytes    int64         `mapstructure:"maxReplicaLagBytes"`
	EnableRLS             bool          `mapstructure:"enableRls"`
}

// Redis configures Redis 7 connections.
type Redis struct {
	Addr     string `mapstructure:"addr"`
	Password string `mapstructure:"password"`
	Database int    `mapstructure:"database"`
}

// Log configures structured Zap logging.
type Log struct {
	Level  string `mapstructure:"level"`
	Format string `mapstructure:"format"`
}

// Load reads configuration from CONFIG_DIR (default "configs") and environment overrides.
func Load() (Config, error) {
	return LoadFromDir(envOr("CONFIG_DIR", "configs"))
}

// LoadFromDir loads config.<APP_ENV>.yaml from dir and applies env overrides.
func LoadFromDir(dir string) (Config, error) {
	env := envOr("APP_ENV", "dev")
	if !slices.Contains([]string{"dev", "staging", "prod"}, env) {
		return Config{}, fmt.Errorf("unsupported APP_ENV %q", env)
	}

	v := viper.New()
	setDefaults(v)
	v.SetConfigName("config." + env)
	v.SetConfigType("yaml")
	v.AddConfigPath(dir)
	if err := v.ReadInConfig(); err != nil {
		return Config{}, fmt.Errorf("read config: %w", err)
	}

	bindings := map[string]string{
		"http.engine":                  "HTTP_ENGINE",
		"http.addr":                    "HTTP_ADDR",
		"http.readHeaderTimeout":       "HTTP_READ_HEADER_TIMEOUT",
		"http.readTimeout":             "HTTP_READ_TIMEOUT",
		"http.writeTimeout":            "HTTP_WRITE_TIMEOUT",
		"http.idleTimeout":             "HTTP_IDLE_TIMEOUT",
		"http.requestTimeout":          "HTTP_REQUEST_TIMEOUT",
		"http.shutdownTimeout":         "HTTP_SHUTDOWN_TIMEOUT",
		"http.drainDelay":              "HTTP_DRAIN_DELAY",
		"http.maxBodyBytes":            "HTTP_MAX_BODY_BYTES",
		"database.maxOpenConnections":  "DB_MAX_OPEN_CONNS",
		"database.maxIdleConnections":  "DB_MAX_IDLE_CONNS",
		"database.connectionMaxLifetime": "DB_CONN_MAX_LIFETIME",
		"database.connectionMaxIdleTime": "DB_CONN_MAX_IDLE_TIME",
		"database.probeInterval":       "DB_PROBE_INTERVAL",
		"database.probeTimeout":        "DB_PROBE_TIMEOUT",
		"database.maxReplicaLagBytes":  "DB_MAX_REPLICA_LAG_BYTES",
		"database.enableRls":           "DB_ENABLE_RLS",
		"redis.addr":                   "REDIS_ADDR",
		"redis.password":               "REDIS_PASSWORD",
		"redis.database":               "REDIS_DB",
		"log.level":                    "LOG_LEVEL",
		"log.format":                   "LOG_FORMAT",
	}
	for key, envVar := range bindings {
		if err := v.BindEnv(key, envVar); err != nil {
			return Config{}, fmt.Errorf("bind %s: %w", envVar, err)
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return Config{}, fmt.Errorf("decode config: %w", err)
	}
	cfg.Environment = env

	writeDSN, err := resolveWriteDSN(cfg.Database.WriteDSN)
	if err != nil {
		return Config{}, err
	}
	cfg.Database.WriteDSN = writeDSN

	if rawReadDSNs, ok := os.LookupEnv("DB_READ_DSNS_JSON"); ok {
		readDSNs, err := ParseReadDSNsJSON(rawReadDSNs)
		if err != nil {
			return Config{}, fmt.Errorf("parse DB_READ_DSNS_JSON: %w", err)
		}
		cfg.Database.ReadDSNs = readDSNs
	}

	if rawCORS, ok := os.LookupEnv("HTTP_CORS_ORIGINS_JSON"); ok && strings.TrimSpace(rawCORS) != "" {
		var origins []string
		if err := json.Unmarshal([]byte(rawCORS), &origins); err != nil {
			return Config{}, fmt.Errorf("parse HTTP_CORS_ORIGINS_JSON: %w", err)
		}
		cfg.HTTP.CORSOrigins = origins
	}

	if rawProxies, ok := os.LookupEnv("HTTP_TRUSTED_PROXIES_JSON"); ok && strings.TrimSpace(rawProxies) != "" {
		var proxies []string
		if err := json.Unmarshal([]byte(rawProxies), &proxies); err != nil {
			return Config{}, fmt.Errorf("parse HTTP_TRUSTED_PROXIES_JSON: %w", err)
		}
		cfg.HTTP.TrustedProxies = proxies
	}

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ParseReadDSNsJSON parses a JSON string array of read DSNs without comma splitting.
func ParseReadDSNsJSON(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var dsns []string
	if err := json.Unmarshal([]byte(trimmed), &dsns); err != nil {
		return nil, fmt.Errorf("must be a JSON string array: %w", err)
	}
	return dsns, nil
}

// ResolveWriteDSNFromEnv resolves DB_WRITE_DSN with safe legacy fallback (DB_WRITER_DSN / DB_DSN)
// for CLI tools (e.g., Goose migrations) that share the same parser.
func ResolveWriteDSNFromEnv(configDefault string) (string, error) {
	return resolveWriteDSN(configDefault)
}

func resolveWriteDSN(configDefault string) (string, error) {
	primary := strings.TrimSpace(os.Getenv("DB_WRITE_DSN"))
	legacyWriter := strings.TrimSpace(os.Getenv("DB_WRITER_DSN"))
	legacyDSN := strings.TrimSpace(os.Getenv("DB_DSN"))

	if primary != "" {
		if legacyWriter != "" && legacyWriter != primary {
			return "", errors.New("conflicting DB_WRITE_DSN and legacy DB_WRITER_DSN")
		}
		if legacyDSN != "" && legacyDSN != primary {
			return "", errors.New("conflicting DB_WRITE_DSN and legacy DB_DSN")
		}
		return primary, nil
	}
	if legacyWriter != "" && legacyDSN != "" && legacyWriter != legacyDSN {
		return "", errors.New("conflicting legacy DB_WRITER_DSN and DB_DSN")
	}
	if legacyWriter != "" {
		return legacyWriter, nil
	}
	if legacyDSN != "" {
		return legacyDSN, nil
	}
	return strings.TrimSpace(configDefault), nil
}

func setDefaults(v *viper.Viper) {
	v.SetDefault("http.engine", EngineGin)
	v.SetDefault("http.addr", ":8080")
	v.SetDefault("http.readHeaderTimeout", 5*time.Second)
	v.SetDefault("http.readTimeout", 15*time.Second)
	v.SetDefault("http.writeTimeout", 30*time.Second)
	v.SetDefault("http.idleTimeout", 60*time.Second)
	v.SetDefault("http.requestTimeout", 10*time.Second)
	v.SetDefault("http.shutdownTimeout", 15*time.Second)
	v.SetDefault("http.drainDelay", 2*time.Second)
	v.SetDefault("http.maxBodyBytes", int64(1<<20))
	v.SetDefault("database.maxOpenConnections", 30)
	v.SetDefault("database.maxIdleConnections", 10)
	v.SetDefault("database.connectionMaxLifetime", 30*time.Minute)
	v.SetDefault("database.connectionMaxIdleTime", 5*time.Minute)
	v.SetDefault("database.probeInterval", 5*time.Second)
	v.SetDefault("database.probeTimeout", 1*time.Second)
	v.SetDefault("log.level", "info")
	v.SetDefault("log.format", "json")
}

// Validate checks invariants across all configuration sections.
func (c Config) Validate() error {
	switch {
	case c.HTTP.Engine != EngineGin && c.HTTP.Engine != EngineIris14:
		return fmt.Errorf("http.engine must be %q or %q, got %q", EngineGin, EngineIris14, c.HTTP.Engine)
	case strings.TrimSpace(c.HTTP.Addr) == "":
		return errors.New("http.addr is required")
	case c.HTTP.ReadHeaderTimeout <= 0 || c.HTTP.ReadTimeout <= 0 || c.HTTP.WriteTimeout <= 0 || c.HTTP.IdleTimeout <= 0:
		return errors.New("http server timeouts must be positive")
	case c.HTTP.RequestTimeout <= 0 || c.HTTP.ShutdownTimeout <= 0:
		return errors.New("http request and shutdown timeouts must be positive")
	case c.HTTP.DrainDelay < 0:
		return errors.New("http.drainDelay cannot be negative")
	case c.HTTP.MaxBodyBytes <= 0:
		return errors.New("http.maxBodyBytes must be positive")
	case strings.TrimSpace(c.Database.WriteDSN) == "":
		return errors.New("database.writeDsn (DB_WRITE_DSN) is required")
	case c.Database.MaxOpenConnections <= 0:
		return errors.New("database.maxOpenConnections must be positive")
	case c.Database.MaxIdleConnections < 0 || c.Database.MaxIdleConnections > c.Database.MaxOpenConnections:
		return errors.New("database.maxIdleConnections must be between 0 and maxOpenConnections")
	case c.Database.ConnectionMaxLifetime <= 0 || c.Database.ConnectionMaxIdleTime <= 0:
		return errors.New("database connection lifetime and idle time must be positive")
	case c.Database.ProbeInterval <= 0 || c.Database.ProbeTimeout <= 0:
		return errors.New("database probe interval and timeout must be positive")
	case c.Database.MaxReplicaLagBytes < 0:
		return errors.New("database.maxReplicaLagBytes cannot be negative")
	}

	for _, raw := range c.HTTP.TrustedProxies {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			return errors.New("http.trustedProxies cannot contain empty entries")
		}
		if strings.Contains(entry, "/") {
			if _, err := netip.ParsePrefix(entry); err != nil {
				return fmt.Errorf("invalid trusted proxy CIDR %q: %w", entry, err)
			}
		} else if _, err := netip.ParseAddr(entry); err != nil {
			return fmt.Errorf("invalid trusted proxy IP %q: %w", entry, err)
		}
	}
	return nil
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
