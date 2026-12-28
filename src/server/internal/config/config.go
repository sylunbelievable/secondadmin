package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/spf13/viper"
)

const (
	// EngineGin 默认 HTTP 引擎（Gin）
	EngineGin = "gin"
	// EngineIris14 可切换 HTTP 引擎（Iris v14）
	EngineIris14 = "iris14"
	// TenancyMulti 默认多租户模式
	TenancyMulti = "multi"
	// TenancySingle 单租户退化模式（隐藏租户概念，固定绑定单一默认租户）
	TenancySingle = "single"
)

// Config 保存 SecondAdmin 后端全部运行时配置。
type Config struct {
	Environment string   `mapstructure:"-"`
	HTTP        HTTP     `mapstructure:"http"`
	Database    Database `mapstructure:"database"`
	Redis       Redis    `mapstructure:"redis"`
	NATS        NATS     `mapstructure:"nats"`
	Storage     Storage  `mapstructure:"storage"`
	Auth        Auth     `mapstructure:"auth"`
	ID          ID       `mapstructure:"id"`
	Log         Log      `mapstructure:"log"`
}

// HTTP 配置可替换传输层及服务端超时预算。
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

// Database 配置 PostgreSQL 17 + pgvector 及自动折叠读写分离参数。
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
	// EnableRLS 开启 PostgreSQL 事务级 FORCE RLS（通过 set_config 写入 app.tenant_id）
	EnableRLS bool `mapstructure:"enableRls"`
}

// Redis 配置 Redis 7 会话、限流与热点缓存连接。
type Redis struct {
	Addr     string `mapstructure:"addr"`
	Password string `mapstructure:"password"`
	Database int    `mapstructure:"database"`
}

// NATS 配置 NATS Server 2.14+ / JetStream 与 Outbox Relay 参数。
type NATS struct {
	URL                string        `mapstructure:"url"`
	User               string        `mapstructure:"user"`
	Password           string        `mapstructure:"password"`
	Token              string        `mapstructure:"token"`
	StreamReplicas     int           `mapstructure:"streamReplicas"`
	StreamMaxAge       time.Duration `mapstructure:"streamMaxAge"`
	AckWait            time.Duration `mapstructure:"ackWait"`
	MaxDeliver         int           `mapstructure:"maxDeliver"`
	OutboxBatchSize    int           `mapstructure:"outboxBatchSize"`
	OutboxPollInterval time.Duration `mapstructure:"outboxPollInterval"`
	OutboxLeaseTTL     time.Duration `mapstructure:"outboxLeaseTTL"`
}

// Storage 配置 S3 兼容对象存储（兼容 MinIO / AWS S3 / OSS / COS / R2）。
type Storage struct {
	Provider         string        `mapstructure:"provider"`
	Endpoint         string        `mapstructure:"endpoint"`
	PublicEndpoint   string        `mapstructure:"publicEndpoint"`
	Region           string        `mapstructure:"region"`
	Bucket           string        `mapstructure:"bucket"`
	AccessKey        string        `mapstructure:"accessKey"`
	SecretKey        string        `mapstructure:"secretKey"`
	UsePathStyle     bool          `mapstructure:"usePathStyle"`
	PresignPutTTL    time.Duration `mapstructure:"presignPutTTL"`
	PresignGetTTL    time.Duration `mapstructure:"presignGetTTL"`
	PendingTTL       time.Duration `mapstructure:"pendingTTL"`
	MaxFileSizeBytes int64         `mapstructure:"maxFileSizeBytes"`
	AllowedMIMEs     []string      `mapstructure:"allowedMimes"`
}

// Auth 配置 JWT、Redis 会话、Cookie、CSRF、单/多租户模式与登录域名映射。
type Auth struct {
	JWTSecret            string            `mapstructure:"jwtSecret"`
	AccessTokenTTL       time.Duration     `mapstructure:"accessTokenTTL"`
	RefreshTokenTTL      time.Duration     `mapstructure:"refreshTokenTTL"`
	ImpersonationTTL     time.Duration     `mapstructure:"impersonationTTL"`
	MaxDevices           int               `mapstructure:"maxDevices"`
	// TenancyMode 控制租户运行形态："multi"（默认多租户）或 "single"（单租户退化模式）
	TenancyMode          string            `mapstructure:"tenancyMode"`
	// SingleTenantCode 在单租户模式下自动绑定的唯一租户编码（默认 "default"）
	SingleTenantCode     string            `mapstructure:"singleTenantCode"`
	Cookie               Cookie            `mapstructure:"cookie"`
	// TrustedTenantDomains 将可信主机名映射到租户编码（例如 "acme.example.com": "acme"）
	TrustedTenantDomains map[string]string `mapstructure:"trustedTenantDomains"`
}

// Cookie 配置认证与 CSRF Cookie 安全属性。
type Cookie struct {
	Secure   bool   `mapstructure:"secure"`
	SameSite string `mapstructure:"sameSite"`
	Domain   string `mapstructure:"domain"`
}

// ID 配置雪花算法（Snowflake）节点 ID 与 Redis 租约自动分配。
type ID struct {
	WorkerID      int64         `mapstructure:"workerId"`
	UseRedisLease bool          `mapstructure:"useRedisLease"`
	LeaseTTL      time.Duration `mapstructure:"leaseTTL"`
}

// Log 配置结构化 Zap 日志输出。
type Log struct {
	Level  string `mapstructure:"level"`
	Format string `mapstructure:"format"`
}

// Load 从 CONFIG_DIR（默认 "configs"）加载配置并合并环境变量覆盖。
func Load() (Config, error) {
	return LoadFromDir(envOr("CONFIG_DIR", "configs"))
}

// LoadFromDir 从指定目录加载 config.<APP_ENV>.yaml 并校验所有配置项。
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
		"http.engine":                    "HTTP_ENGINE",
		"http.addr":                      "HTTP_ADDR",
		"http.readHeaderTimeout":         "HTTP_READ_HEADER_TIMEOUT",
		"http.readTimeout":               "HTTP_READ_TIMEOUT",
		"http.writeTimeout":              "HTTP_WRITE_TIMEOUT",
		"http.idleTimeout":               "HTTP_IDLE_TIMEOUT",
		"http.requestTimeout":            "HTTP_REQUEST_TIMEOUT",
		"http.shutdownTimeout":           "HTTP_SHUTDOWN_TIMEOUT",
		"http.drainDelay":                "HTTP_DRAIN_DELAY",
		"http.maxBodyBytes":              "HTTP_MAX_BODY_BYTES",
		"database.maxOpenConnections":    "DB_MAX_OPEN_CONNS",
		"database.maxIdleConnections":    "DB_MAX_IDLE_CONNS",
		"database.connectionMaxLifetime": "DB_CONN_MAX_LIFETIME",
		"database.connectionMaxIdleTime": "DB_CONN_MAX_IDLE_TIME",
		"database.probeInterval":         "DB_PROBE_INTERVAL",
		"database.probeTimeout":          "DB_PROBE_TIMEOUT",
		"database.maxReplicaLagBytes":    "DB_MAX_REPLICA_LAG_BYTES",
		"database.enableRls":             "DB_ENABLE_RLS",
		"redis.addr":                     "REDIS_ADDR",
		"redis.password":                 "REDIS_PASSWORD",
		"redis.database":                 "REDIS_DB",
		"nats.url":                       "NATS_URL",
		"nats.user":                      "NATS_USER",
		"nats.password":                  "NATS_PASSWORD",
		"nats.token":                     "NATS_TOKEN",
		"nats.streamReplicas":            "NATS_STREAM_REPLICAS",
		"nats.streamMaxAge":              "NATS_STREAM_MAX_AGE",
		"nats.ackWait":                   "NATS_ACK_WAIT",
		"nats.maxDeliver":                "NATS_MAX_DELIVER",
		"nats.outboxBatchSize":           "NATS_OUTBOX_BATCH_SIZE",
		"nats.outboxPollInterval":        "NATS_OUTBOX_POLL_INTERVAL",
		"nats.outboxLeaseTTL":            "NATS_OUTBOX_LEASE_TTL",
		"storage.provider":               "STORAGE_PROVIDER",
		"storage.endpoint":               "STORAGE_ENDPOINT",
		"storage.publicEndpoint":         "STORAGE_PUBLIC_ENDPOINT",
		"storage.region":                 "STORAGE_REGION",
		"storage.bucket":                 "STORAGE_BUCKET",
		"storage.accessKey":              "STORAGE_ACCESS_KEY",
		"storage.secretKey":              "STORAGE_SECRET_KEY",
		"storage.usePathStyle":           "STORAGE_USE_PATH_STYLE",
		"storage.presignPutTTL":          "STORAGE_PRESIGN_PUT_TTL",
		"storage.presignGetTTL":          "STORAGE_PRESIGN_GET_TTL",
		"storage.pendingTTL":             "STORAGE_PENDING_TTL",
		"storage.maxFileSizeBytes":       "STORAGE_MAX_FILE_SIZE_BYTES",
		"auth.jwtSecret":                 "JWT_SECRET",
		"auth.accessTokenTTL":            "AUTH_ACCESS_TOKEN_TTL",
		"auth.refreshTokenTTL":           "AUTH_REFRESH_TOKEN_TTL",
		"auth.impersonationTTL":          "AUTH_IMPERSONATION_TTL",
		"auth.maxDevices":                "AUTH_MAX_DEVICES",
		"auth.tenancyMode":               "TENANCY_MODE",
		"auth.singleTenantCode":          "AUTH_SINGLE_TENANT_CODE",
		"auth.cookie.secure":             "COOKIE_SECURE",
		"auth.cookie.sameSite":           "COOKIE_SAME_SITE",
		"auth.cookie.domain":             "COOKIE_DOMAIN",
		"id.workerId":                    "ID_WORKER_ID",
		"id.useRedisLease":               "ID_USE_REDIS_LEASE",
		"id.leaseTTL":                    "ID_LEASE_TTL",
		"log.level":                      "LOG_LEVEL",
		"log.format":                     "LOG_FORMAT",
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

	if rawDomains, ok := os.LookupEnv("AUTH_TRUSTED_TENANT_DOMAINS_JSON"); ok && strings.TrimSpace(rawDomains) != "" {
		var domains map[string]string
		if err := json.Unmarshal([]byte(rawDomains), &domains); err != nil {
			return Config{}, fmt.Errorf("parse AUTH_TRUSTED_TENANT_DOMAINS_JSON: %w", err)
		}
		cfg.Auth.TrustedTenantDomains = domains
	}

	if rawMIMEs, ok := os.LookupEnv("STORAGE_ALLOWED_MIMES_JSON"); ok && strings.TrimSpace(rawMIMEs) != "" {
		var mimes []string
		if err := json.Unmarshal([]byte(rawMIMEs), &mimes); err != nil {
			return Config{}, fmt.Errorf("parse STORAGE_ALLOWED_MIMES_JSON: %w", err)
		}
		cfg.Storage.AllowedMIMEs = mimes
	}

	cfg.Auth.TenancyMode = strings.ToLower(strings.TrimSpace(cfg.Auth.TenancyMode))
	cfg.Auth.SingleTenantCode = strings.ToLower(strings.TrimSpace(cfg.Auth.SingleTenantCode))

	if err := cfg.Validate(); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// ParseReadDSNsJSON 解析读库 DSN JSON 数组，严禁按逗号切分，并拒绝 null 或非字符串元素。
func ParseReadDSNsJSON(raw string) ([]string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	if trimmed == "null" {
		return nil, errors.New("must be a JSON string array, not null")
	}
	var entries []*string
	if err := json.Unmarshal([]byte(trimmed), &entries); err != nil {
		return nil, fmt.Errorf("must be a JSON string array: %w", err)
	}
	dsns := make([]string, len(entries))
	for i, entry := range entries {
		if entry == nil {
			return nil, fmt.Errorf("entry at index %d cannot be null", i)
		}
		dsns[i] = *entry
	}
	return dsns, nil
}

// ResolveWriteDSNFromEnv 解析唯一主库环境变量 DB_WRITE_DSN，并拒绝已废弃的旧环境变量。
func ResolveWriteDSNFromEnv(configDefault string) (string, error) {
	return resolveWriteDSN(configDefault)
}

func resolveWriteDSN(configDefault string) (string, error) {
	if strings.TrimSpace(os.Getenv("DB_WRITER_DSN")) != "" || strings.TrimSpace(os.Getenv("DB_DSN")) != "" {
		return "", errors.New("legacy DB_WRITER_DSN/DB_DSN are unsupported; use DB_WRITE_DSN")
	}
	if primary := strings.TrimSpace(os.Getenv("DB_WRITE_DSN")); primary != "" {
		return primary, nil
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

	v.SetDefault("nats.url", "nats://127.0.0.1:4222")
	v.SetDefault("nats.streamReplicas", 1)
	v.SetDefault("nats.streamMaxAge", 7*24*time.Hour)
	v.SetDefault("nats.ackWait", 30*time.Second)
	v.SetDefault("nats.maxDeliver", 5)
	v.SetDefault("nats.outboxBatchSize", 50)
	v.SetDefault("nats.outboxPollInterval", 500*time.Millisecond)
	v.SetDefault("nats.outboxLeaseTTL", 30*time.Second)

	v.SetDefault("storage.provider", "s3")
	v.SetDefault("storage.region", "us-east-1")
	v.SetDefault("storage.usePathStyle", true)
	v.SetDefault("storage.presignPutTTL", 15*time.Minute)
	v.SetDefault("storage.presignGetTTL", 10*time.Minute)
	v.SetDefault("storage.pendingTTL", time.Hour)
	v.SetDefault("storage.maxFileSizeBytes", int64(50<<20))

	v.SetDefault("auth.accessTokenTTL", 15*time.Minute)
	v.SetDefault("auth.refreshTokenTTL", 168*time.Hour)
	v.SetDefault("auth.impersonationTTL", 30*time.Minute)
	v.SetDefault("auth.maxDevices", 5)
	v.SetDefault("auth.tenancyMode", TenancyMulti)
	v.SetDefault("auth.singleTenantCode", "default")
	v.SetDefault("auth.cookie.sameSite", "lax")

	v.SetDefault("id.workerId", int64(0))
	v.SetDefault("id.useRedisLease", false)
	v.SetDefault("id.leaseTTL", 60*time.Second)

	v.SetDefault("log.level", "info")
	v.SetDefault("log.format", "json")
}

// Validate 校验全局配置不变量与环境安全红线。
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
	case c.NATS.StreamReplicas < 1 || c.NATS.StreamReplicas > 5:
		return errors.New("nats.streamReplicas must be between 1 and 5")
	case c.NATS.StreamMaxAge <= 0 || c.NATS.AckWait <= 0 || c.NATS.OutboxPollInterval <= 0 || c.NATS.OutboxLeaseTTL <= 0:
		return errors.New("nats durations must be positive")
	case c.NATS.MaxDeliver <= 0 || c.NATS.OutboxBatchSize <= 0:
		return errors.New("nats.maxDeliver and nats.outboxBatchSize must be positive")
	case c.Storage.PresignPutTTL <= 0 || c.Storage.PresignGetTTL <= 0 || c.Storage.PendingTTL <= 0:
		return errors.New("storage presign and pending TTLs must be positive")
	case c.Storage.MaxFileSizeBytes <= 0:
		return errors.New("storage.maxFileSizeBytes must be positive")
	case c.Auth.AccessTokenTTL <= 0 || c.Auth.RefreshTokenTTL <= 0 || c.Auth.ImpersonationTTL <= 0:
		return errors.New("auth token TTLs must be positive")
	case c.Auth.MaxDevices < 0:
		return errors.New("auth.maxDevices cannot be negative")
	case c.Auth.TenancyMode != "" && c.Auth.TenancyMode != TenancyMulti && c.Auth.TenancyMode != TenancySingle:
		return fmt.Errorf("auth.tenancyMode must be %q or %q, got %q", TenancyMulti, TenancySingle, c.Auth.TenancyMode)
	case c.Auth.TenancyMode == TenancySingle && strings.TrimSpace(c.Auth.SingleTenantCode) == "":
		return errors.New("auth.singleTenantCode (AUTH_SINGLE_TENANT_CODE) is required when tenancyMode is single")
	case !slices.Contains([]string{"lax", "strict", "none"}, strings.ToLower(strings.TrimSpace(c.Auth.Cookie.SameSite))):
		return fmt.Errorf("invalid auth.cookie.sameSite %q", c.Auth.Cookie.SameSite)
	case c.ID.WorkerID < 0 || c.ID.WorkerID > 1023:
		return errors.New("id.workerId must be between 0 and 1023")
	case c.ID.LeaseTTL <= 0:
		return errors.New("id.leaseTTL must be positive")
	}

	// staging/prod 环境强安全红线：禁止弱 JWT 密钥与非 HTTPS Cookie
	if c.Environment == "staging" || c.Environment == "prod" {
		secret := strings.TrimSpace(c.Auth.JWTSecret)
		if len(secret) < 32 || strings.EqualFold(secret, "dev-only-secret-change-in-production-32bytes") {
			return errors.New("JWT_SECRET must be at least 32 bytes and not a default value outside dev")
		}
		if !c.Auth.Cookie.Secure {
			return errors.New("auth.cookie.secure must be true outside dev")
		}
	}

	// 生产环境启用对象存储时，内网与浏览器预签名端点均必须为合法 HTTPS 地址，防止 HTTPS 页面直传明文 HTTP 失败或泄漏凭证
	if c.Environment == "prod" && strings.TrimSpace(c.Storage.Bucket) != "" {
		if err := validateHTTPSURL("storage.endpoint", c.Storage.Endpoint); err != nil {
			return err
		}
		if err := validateHTTPSURL("storage.publicEndpoint", c.Storage.PublicEndpoint); err != nil {
			return err
		}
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

// validateHTTPSURL 校验配置项是否为带有效主机的 HTTPS URL。
func validateHTTPSURL(field, raw string) error {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fmt.Errorf("%s must be a valid https URL in prod when storage.bucket is set", field)
	}
	u, err := url.Parse(trimmed)
	if err != nil || !strings.EqualFold(u.Scheme, "https") || strings.TrimSpace(u.Hostname()) == "" {
		return fmt.Errorf("%s must use https scheme with a valid host, got %q", field, raw)
	}
	return nil
}

func envOr(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(key)); value != "" {
		return value
	}
	return fallback
}
