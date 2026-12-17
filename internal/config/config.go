// Package config loads and validates gateway configuration from environment
// variables. It has no dependency on other internal packages.
package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// Config is the fully resolved gateway configuration.
type Config struct {
	Listen      string
	AdminListen string
	AdminPublic bool
	// DBDriver selects the database backend: "sqlite", "postgres" or "mysql".
	// It is required whenever DBDSN is set; the type is never inferred from
	// the DSN string.
	DBDriver     string
	DBDSN        string
	MasterKey    []byte
	ProvidersDir string

	AllowPrivateUpstream bool
	LogLevel             string
	LogRequestsBody      bool
	RetentionDays        int

	MaxAttempts       int
	UpstreamTimeout   time.Duration
	ClientDeadline    time.Duration
	StreamIdle        time.Duration
	HeartbeatInterval time.Duration

	// KeyLeaseLocal keeps concurrency leases in process memory. It removes a
	// database transaction per request and is correct for a single instance;
	// a multi-instance deploy must use the database lease instead.
	KeyLeaseLocal bool

	JSPoolSize     int
	JSHookTimeout  time.Duration
	JSStreamEventT time.Duration

	BodyLimitJSON      int64
	BodyLimitMultipart int64

	GatewayKeyPepper string
	AdminBootstrap   string

	FXDefaultBase  string
	FXDefaultQuote string

	JobWorkers int

	// NotifyBackend selects how change hints reach other instances:
	// "auto" (Redis when a URL is set, else PostgreSQL when the database is
	// PostgreSQL, else polling), or one of redis|postgres|poll|off.
	NotifyBackend string
	// RedisURL enables Redis Pub/Sub when set.
	RedisURL string
	// NotifyPollInterval is the fallback refresh period.
	NotifyPollInterval time.Duration

	// StatsCacheTTL enables a read-through cache for expensive dashboard
	// aggregations. Zero disables it. Backed by Redis when RedisURL is set,
	// otherwise per-process memory.
	StatsCacheTTL time.Duration
}

// Default returns the documented defaults.
func Default() Config {
	return Config{
		Listen:             "127.0.0.1:4327",
		AdminListen:        "",
		DBDriver:           "",
		DBDSN:              "",
		ProvidersDir:       "./providers",
		LogLevel:           "info",
		RetentionDays:      90,
		MaxAttempts:        3,
		UpstreamTimeout:    120 * time.Second,
		ClientDeadline:     300 * time.Second,
		StreamIdle:         120 * time.Second,
		HeartbeatInterval:  15 * time.Second,
		KeyLeaseLocal:      true,
		JSPoolSize:         PoolSize(runtime.GOMAXPROCS(0)),
		JSHookTimeout:      200 * time.Millisecond,
		JSStreamEventT:     5 * time.Millisecond,
		BodyLimitJSON:      32 << 20,
		BodyLimitMultipart: 200 << 20,
		FXDefaultBase:      "USD",
		FXDefaultQuote:     "CNY",
		JobWorkers:         8,
		NotifyBackend:      "auto",
		NotifyPollInterval: 30 * time.Second,
		StatsCacheTTL:      0,
	}
}

// PoolSize implements clamp(4, 4*procs, 64).
func PoolSize(procs int) int {
	n := 4 * procs
	if n < 4 {
		return 4
	}
	if n > 64 {
		return 64
	}
	return n
}

// Load reads the configuration from the environment (prefix EG_) on top of
// the defaults, then validates it.
//
// A .env file in the working directory (or at EG_ENV_FILE) is loaded first;
// real environment variables always take precedence over it.
func Load() (Config, error) {
	envFile := os.Getenv("EG_ENV_FILE")
	if envFile == "" {
		envFile = ".env"
	}
	if _, err := LoadDotenv(envFile); err != nil {
		return Config{}, fmt.Errorf("load %s: %w", envFile, err)
	}

	c := Default()
	get := func(name string) (string, bool) {
		v, ok := os.LookupEnv("EG_" + name)
		return v, ok && strings.TrimSpace(v) != ""
	}

	if v, ok := get("LISTEN"); ok {
		c.Listen = v
	}
	if v, ok := get("ADMIN_LISTEN"); ok {
		c.AdminListen = v
	}
	if v, ok := get("ADMIN_PUBLIC"); ok {
		c.AdminPublic, _ = strconv.ParseBool(v)
	}
	// The driver is read first: DSN normalisation depends on it.
	if v, ok := get("DB_DRIVER"); ok {
		c.DBDriver = strings.ToLower(strings.TrimSpace(v))
	}
	if v, ok := get("DB_DSN"); ok {
		c.DBDSN = NormalizeDSN(c.DBDriver, v)
	} else if v := os.Getenv("DATABASE_URL"); strings.TrimSpace(v) != "" {
		// Accept the common DATABASE_URL form used by other tools. SQLAlchemy
		// style "postgresql+asyncpg://" is normalised in NormalizeDSN.
		c.DBDSN = NormalizeDSN(c.DBDriver, v)
	}
	if v, ok := get("PROVIDERS_DIR"); ok {
		c.ProvidersDir = v
	}
	if v, ok := get("ALLOW_PRIVATE_UPSTREAM"); ok {
		c.AllowPrivateUpstream, _ = strconv.ParseBool(v)
	}
	if v, ok := get("LOG_LEVEL"); ok {
		c.LogLevel = strings.ToLower(v)
	}
	if v, ok := get("LOG_REQUESTS_BODY"); ok {
		c.LogRequestsBody, _ = strconv.ParseBool(v)
	}
	if v, ok := get("RETENTION_REQUESTS_DAYS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.RetentionDays = n
		}
	}
	if v, ok := get("RETRY_MAX_ATTEMPTS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.MaxAttempts = n
		}
	}
	if v, ok := get("UPSTREAM_TIMEOUT_MS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.UpstreamTimeout = time.Duration(n) * time.Millisecond
		}
	}
	if v, ok := get("CLIENT_DEADLINE_MS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.ClientDeadline = time.Duration(n) * time.Millisecond
		}
	}
	if v, ok := get("STREAM_IDLE_TIMEOUT_MS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.StreamIdle = time.Duration(n) * time.Millisecond
		}
	}
	if v, ok := get("HEARTBEAT_INTERVAL_MS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.HeartbeatInterval = time.Duration(n) * time.Millisecond
		}
	}
	if v, ok := get("KEY_LEASE_LOCAL"); ok {
		c.KeyLeaseLocal, _ = strconv.ParseBool(v)
	}
	if v, ok := get("JS_POOL_SIZE"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.JSPoolSize = n
		}
	}
	if v, ok := get("BODY_LIMIT_JSON_MB"); ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			c.BodyLimitJSON = n << 20
		}
	}
	if v, ok := get("BODY_LIMIT_MULTIPART_MB"); ok {
		if n, err := strconv.ParseInt(v, 10, 64); err == nil {
			c.BodyLimitMultipart = n << 20
		}
	}
	if v, ok := get("JOB_WORKERS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.JobWorkers = n
		}
	}
	if v, ok := get("GATEWAY_KEY_PEPPER"); ok {
		c.GatewayKeyPepper = v
	}
	if v, ok := get("ADMIN_BOOTSTRAP_PASSWORD"); ok {
		c.AdminBootstrap = v
	}
	if v, ok := get("NOTIFY_BACKEND"); ok {
		c.NotifyBackend = strings.ToLower(strings.TrimSpace(v))
	}
	if v, ok := get("REDIS_URL"); ok {
		c.RedisURL = strings.TrimSpace(v)
	}
	if v, ok := get("NOTIFY_POLL_INTERVAL_SECONDS"); ok {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			c.NotifyPollInterval = time.Duration(n) * time.Second
		}
	}
	if v, ok := get("STATS_CACHE_TTL_SECONDS"); ok {
		if n, err := strconv.Atoi(v); err == nil {
			c.StatsCacheTTL = time.Duration(n) * time.Second
		}
	}

	// Master key: EG_MASTER_KEY (base64, 32 bytes) or ./master.key (0600).
	if v, ok := get("MASTER_KEY"); ok {
		k, err := base64.StdEncoding.DecodeString(v)
		if err != nil {
			return c, fmt.Errorf("EG_MASTER_KEY: %w", err)
		}
		c.MasterKey = k
	} else if b, err := os.ReadFile("master.key"); err == nil {
		c.MasterKey = b
	}

	if err := c.Validate(); err != nil {
		return c, err
	}
	return c, nil
}

// Validate checks the invariants needed for startup.
func (c *Config) Validate() error {
	var problems []string
	if c.Listen == "" {
		problems = append(problems, "EG_LISTEN is empty")
	}
	if len(c.MasterKey) != 32 {
		problems = append(problems, "master key must be 32 bytes (EG_MASTER_KEY base64 or master.key)")
	}
	// Database: the driver is explicit. Nothing here inspects the DSN to guess
	// the backend. Empty driver + empty DSN means the default SQLite file.
	switch {
	case c.DBDriver == "" && c.DBDSN == "":
		// Defaults to SQLite (data/gateway.db).
	case c.DBDriver == "":
		problems = append(problems, "EG_DB_DRIVER is required when EG_DB_DSN or DATABASE_URL is set (sqlite|postgres|mysql)")
	case !ValidDriver(c.DBDriver):
		problems = append(problems, "EG_DB_DRIVER must be sqlite, postgres or mysql")
	case c.DBDriver != "sqlite" && c.DBDSN == "":
		problems = append(problems, "EG_DB_DSN is required when EG_DB_DRIVER is "+c.DBDriver)
	case c.DBDriver == "sqlite" && foreignURLDSN(c.DBDSN):
		problems = append(problems, "EG_DB_DSN is a URL but EG_DB_DRIVER is sqlite; sqlite takes a file path, set the matching driver instead")
	}
	switch c.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		problems = append(problems, "EG_LOG_LEVEL must be debug|info|warn|error")
	}
	if c.MaxAttempts < 1 {
		problems = append(problems, "EG_RETRY_MAX_ATTEMPTS must be >= 1")
	}
	if c.JSPoolSize < 1 {
		problems = append(problems, "EG_JS_POOL_SIZE must be >= 1")
	}
	if c.RetentionDays < 1 {
		problems = append(problems, "EG_RETENTION_REQUESTS_DAYS must be >= 1")
	}
	switch c.NotifyBackend {
	case "auto", "redis", "postgres", "poll", "off":
	default:
		problems = append(problems, "EG_NOTIFY_BACKEND must be auto|redis|postgres|poll|off")
	}
	if c.NotifyBackend == "redis" && c.RedisURL == "" {
		problems = append(problems, "EG_REDIS_URL is required when EG_NOTIFY_BACKEND=redis")
	}
	if c.NotifyBackend == "postgres" && c.DBDriver != "postgres" {
		problems = append(problems, "EG_NOTIFY_BACKEND=postgres requires EG_DB_DRIVER=postgres")
	}
	if c.StatsCacheTTL < 0 {
		problems = append(problems, "EG_STATS_CACHE_TTL_SECONDS must be >= 0")
	}
	if len(problems) > 0 {
		return errors.New("config: " + strings.Join(problems, "; "))
	}
	return nil
}

// NotifyChoice reports the transport to build: "redis", "postgres", "poll" or
// "off". It resolves "auto" against what is configured.
func (c Config) NotifyChoice() string {
	switch c.NotifyBackend {
	case "", "auto":
		switch {
		case c.RedisURL != "":
			return "redis"
		case c.DBDriver == "postgres" && c.DBDSN != "":
			return "postgres"
		default:
			return "poll"
		}
	default:
		return c.NotifyBackend
	}
}
