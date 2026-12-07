package config

import (
	"errors"
	"fmt"
	"log"
	"net"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
	"github.com/subosito/gotenv"
)

// Init is retained for callers that only need to load configuration.
// Servers should use Load and Validate so configuration errors stop startup.
func Init() {
	if err := Load(); err != nil {
		log.Printf("load configuration: %v", err)
	}
}

// Load reads optional configuration files. Environment variables take precedence.
func Load() error {
	if err := gotenv.Load(); err != nil && !os.IsNotExist(err) {
		return errors.New("load .env failed; check its syntax and file permissions")
	}

	defaults := map[string]interface{}{
		"ENV": "prod", "PORT": "8808", "DB_DSN": "", "LOG_LEVEL": "info",
		"JWT_SECRET": "dev_secret_change_me", "JWT_EXPIRE_DURATION": "1h",
		"HTTP_READ_HEADER_TIMEOUT": "5s", "HTTP_READ_TIMEOUT": "15s",
		"HTTP_WRITE_TIMEOUT": "15s", "HTTP_IDLE_TIMEOUT": "60s",
		"HTTP_SHUTDOWN_TIMEOUT": "10s", "HTTP_MAX_BODY_BYTES": 1 << 20,
		"DB_CONNECT_TIMEOUT": "5s", "DB_HEALTH_TIMEOUT": "2s",
		"DB_MAX_OPEN_CONNS": 25, "DB_MAX_IDLE_CONNS": 25,
		"DB_CONN_MAX_LIFETIME": "30m", "DB_CONN_MAX_IDLE_TIME": "5m",
		"CORS_ALLOWED_ORIGINS": []string{}, "TRUSTED_PROXIES": []string{},
		"LOGIN_RATE_LIMIT_CAPACITY": 10, "LOGIN_RATE_LIMIT_INTERVAL": "6s",
		"OSS_ENDPOINT": "", "OSS_ACCESS_KEY_ID": "", "OSS_ACCESS_KEY_SECRET": "",
		"OSS_BUCKET_NAME": "", "OSS_REGION": "", "OSS_TOKEN_EXPIRE_SECONDS": 3600,
		"DOCS_ENABLED": false, "EXAMPLE_NOTES_ENABLED": false,
		"FILES_ENABLED": false, "FILES_LOCAL_DIR": "./data/uploads",
		"FILES_MAX_BYTES": 8 << 20, "FILES_ALLOWED_TYPES": []string{"image/png", "image/jpeg", "application/pdf", "text/plain"},
		"SESSION_ENABLED": false, "SESSION_STORE": "memory", "SESSION_MEMORY_CAPACITY": 10000,
		"SESSION_ACCESS_TTL": "15m", "SESSION_REFRESH_TTL": "168h",
		"CACHE_DRIVER": "none", "CACHE_MEMORY_ENTRIES": 1024, "CACHE_MEMORY_BYTES": 16 << 20,
		"REDIS_URL": "", "REDIS_TIMEOUT": "2s", "REDIS_PREFIX": "minigo:",
		"METRICS_ENABLED": false, "METRICS_TOKEN": "",
	}
	for key, value := range defaults {
		viper.SetDefault(key, value)
	}
	viper.AutomaticEnv()
	viper.AllowEmptyEnv(true)
	viper.SetConfigName("config")
	viper.AddConfigPath(".")
	viper.AddConfigPath("./cmd/server")
	viper.AddConfigPath("./backend")
	viper.AddConfigPath("./backend/cmd/server")
	if err := viper.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if !errors.As(err, &notFound) {
			return errors.New("read config file failed; check its syntax and file permissions")
		}
	}
	return nil
}

// Validate checks startup settings without including secrets in error messages.
func Validate() error {
	var problems []error
	if GetEnv() != "dev" && GetEnv() != "prod" {
		problems = append(problems, errors.New("ENV must be dev or prod"))
	}
	port, err := strconv.Atoi(GetPort())
	if err != nil || port < 1 || port > 65535 {
		problems = append(problems, errors.New("PORT must be an integer between 1 and 65535"))
	}
	dsn, err := url.Parse(GetDBDsn())
	// Keep pgdriver's default-host and Unix-socket URL forms available.
	if err != nil || dsn == nil ||
		(dsn.Scheme != "postgres" && dsn.Scheme != "postgresql" && (dsn.Scheme != "unix" || dsn.Path == "")) ||
		(dsn.User != nil && dsn.User.Username() == "") {
		problems = append(problems, errors.New("DB_DSN must be a PostgreSQL connection URL (postgres://, postgresql:// or unix://)"))
	}
	secret := strings.TrimSpace(GetJWTSecret())
	if secret == "" || (IsProdEnv() && (len(secret) < 32 || strings.Contains(strings.ToLower(secret), "change_me") || strings.Contains(strings.ToLower(secret), "changeme"))) {
		problems = append(problems, errors.New("JWT_SECRET must be set; production requires at least 32 bytes and no example placeholder"))
	}
	for _, key := range []string{
		"JWT_EXPIRE_DURATION", "HTTP_SHUTDOWN_TIMEOUT", "DB_CONNECT_TIMEOUT",
		"DB_HEALTH_TIMEOUT", "LOGIN_RATE_LIMIT_INTERVAL",
	} {
		d, err := time.ParseDuration(viper.GetString(key))
		if err != nil || d <= 0 {
			problems = append(problems, fmt.Errorf("%s must be a positive duration (for example 5s or 30m)", key))
		} else if key == "JWT_EXPIRE_DURATION" && d < time.Second {
			problems = append(problems, errors.New("JWT_EXPIRE_DURATION must be at least 1s (JWT timestamps have second precision)"))
		}
	}
	// Preserve net/http and database/sql zero-value timeout semantics.
	for _, key := range []string{
		"HTTP_READ_HEADER_TIMEOUT", "HTTP_READ_TIMEOUT", "HTTP_WRITE_TIMEOUT",
		"HTTP_IDLE_TIMEOUT", "DB_CONN_MAX_LIFETIME", "DB_CONN_MAX_IDLE_TIME",
	} {
		if d, err := time.ParseDuration(viper.GetString(key)); err != nil || d < 0 {
			problems = append(problems, fmt.Errorf("%s must be a non-negative duration", key))
		}
	}
	for _, key := range []string{"DB_MAX_OPEN_CONNS", "HTTP_MAX_BODY_BYTES", "LOGIN_RATE_LIMIT_CAPACITY"} {
		if viper.GetInt64(key) <= 0 {
			problems = append(problems, fmt.Errorf("%s must be positive", key))
		}
	}
	if viper.GetInt("DB_MAX_IDLE_CONNS") < 0 || viper.GetInt("DB_MAX_IDLE_CONNS") > viper.GetInt("DB_MAX_OPEN_CONNS") {
		problems = append(problems, errors.New("DB_MAX_IDLE_CONNS must be between 0 and DB_MAX_OPEN_CONNS"))
	}
	for _, proxy := range GetTrustedProxies() {
		if net.ParseIP(proxy) == nil {
			if _, _, err := net.ParseCIDR(proxy); err != nil {
				problems = append(problems, errors.New("TRUSTED_PROXIES must contain IP addresses or CIDR ranges"))
			}
		}
	}
	for _, origin := range GetCORSAllowedOrigins() {
		u, err := url.Parse(origin)
		if origin != "*" && (err != nil || u == nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "") {
			problems = append(problems, errors.New("CORS_ALLOWED_ORIGINS must contain origins such as https://example.com (without a path)"))
		}
	}
	problems = append(problems, validateOptionalFeatures()...)
	return errors.Join(problems...)
}

func validateOptionalFeatures() []error {
	var problems []error
	for _, key := range []string{"DOCS_ENABLED", "EXAMPLE_NOTES_ENABLED", "FILES_ENABLED", "SESSION_ENABLED", "METRICS_ENABLED"} {
		if _, err := strconv.ParseBool(viper.GetString(key)); err != nil {
			problems = append(problems, fmt.Errorf("%s must be true or false", key))
		}
	}
	for _, key := range []string{"CACHE_DRIVER", "SESSION_STORE"} {
		value := GetString(key)
		if value != "memory" && value != "redis" && (key != "CACHE_DRIVER" || value != "none") {
			problems = append(problems, fmt.Errorf("%s must be memory or redis (CACHE_DRIVER also accepts none)", key))
		}
	}
	redisNeeded := GetString("CACHE_DRIVER") == "redis" || (GetBool("SESSION_ENABLED") && GetString("SESSION_STORE") == "redis")
	if redisNeeded {
		u, err := url.Parse(GetString("REDIS_URL"))
		if err != nil || u == nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Hostname() == "" {
			problems = append(problems, errors.New("REDIS_URL must be a redis:// or rediss:// URL when Redis is enabled"))
		}
		if strings.TrimSpace(GetString("REDIS_PREFIX")) == "" {
			problems = append(problems, errors.New("REDIS_PREFIX must not be empty"))
		}
	}
	if d, err := time.ParseDuration(GetString("REDIS_TIMEOUT")); err != nil || d <= 0 {
		problems = append(problems, errors.New("REDIS_TIMEOUT must be a positive duration"))
	}
	if GetBool("SESSION_ENABLED") {
		access, accessErr := time.ParseDuration(GetString("SESSION_ACCESS_TTL"))
		refresh, refreshErr := time.ParseDuration(GetString("SESSION_REFRESH_TTL"))
		if accessErr != nil || access < time.Second {
			problems = append(problems, errors.New("SESSION_ACCESS_TTL must be at least 1s"))
		}
		if refreshErr != nil || refresh <= access {
			problems = append(problems, errors.New("SESSION_REFRESH_TTL must exceed SESSION_ACCESS_TTL"))
		}
		if GetInt("SESSION_MEMORY_CAPACITY") <= 0 {
			problems = append(problems, errors.New("SESSION_MEMORY_CAPACITY must be positive"))
		}
	}
	if GetString("CACHE_DRIVER") == "memory" && (GetInt("CACHE_MEMORY_ENTRIES") <= 0 || viper.GetInt64("CACHE_MEMORY_BYTES") <= 0) {
		problems = append(problems, errors.New("CACHE_MEMORY_ENTRIES and CACHE_MEMORY_BYTES must be positive"))
	}
	if GetBool("FILES_ENABLED") {
		if strings.TrimSpace(GetString("FILES_LOCAL_DIR")) == "" {
			problems = append(problems, errors.New("FILES_LOCAL_DIR must not be empty"))
		}
		if limit := viper.GetInt64("FILES_MAX_BYTES"); limit <= 0 || limit > GetMaxBodyBytes()-(64<<10) {
			problems = append(problems, errors.New("FILES_MAX_BYTES must be positive and leave at least 64KiB within HTTP_MAX_BODY_BYTES for multipart headers"))
		}
		if len(stringList("FILES_ALLOWED_TYPES")) == 0 {
			problems = append(problems, errors.New("FILES_ALLOWED_TYPES must not be empty"))
		}
	}
	if GetBool("METRICS_ENABLED") && IsProdEnv() && len(GetString("METRICS_TOKEN")) < 16 {
		problems = append(problems, errors.New("METRICS_TOKEN must contain at least 16 bytes when metrics are enabled in production"))
	}
	return problems
}

func stringList(key string) []string {
	values := viper.GetStringSlice(key)
	if value, ok := viper.Get(key).(string); ok {
		values = strings.Split(value, ",")
	}
	result := make([]string, 0, len(values))
	for _, value := range values {
		if value = strings.TrimSpace(value); value != "" {
			result = append(result, value)
		}
	}
	return result
}

func GetPort() string                   { return viper.GetString("PORT") }
func GetBool(key string) bool           { return viper.GetBool(key) }
func GetString(key string) string       { return viper.GetString(key) }
func GetInt(key string) int             { return viper.GetInt(key) }
func GetInt64(key string) int64         { return viper.GetInt64(key) }
func GetStringList(key string) []string { return stringList(key) }
func GetDBDsn() string                  { return viper.GetString("DB_DSN") }
func GetLogLevel() string               { return viper.GetString("LOG_LEVEL") }
func GetJWTSecret() string              { return viper.GetString("JWT_SECRET") }
func GetJWTExpireDuration() time.Duration {
	if d, err := time.ParseDuration(viper.GetString("JWT_EXPIRE_DURATION")); err == nil {
		return d
	}
	return time.Hour
}
func GetEnv() string                       { return viper.GetString("ENV") }
func IsDevEnv() bool                       { return GetEnv() == "dev" }
func IsProdEnv() bool                      { return GetEnv() == "prod" }
func GetDuration(key string) time.Duration { return viper.GetDuration(key) }
func GetMaxBodyBytes() int64               { return viper.GetInt64("HTTP_MAX_BODY_BYTES") }
func GetDBMaxOpenConns() int               { return viper.GetInt("DB_MAX_OPEN_CONNS") }
func GetDBMaxIdleConns() int               { return viper.GetInt("DB_MAX_IDLE_CONNS") }
func GetCORSAllowedOrigins() []string      { return stringList("CORS_ALLOWED_ORIGINS") }
func GetTrustedProxies() []string          { return stringList("TRUSTED_PROXIES") }
func GetLoginRateLimitCapacity() int       { return viper.GetInt("LOGIN_RATE_LIMIT_CAPACITY") }
func GetOSSEndpoint() string               { return viper.GetString("OSS_ENDPOINT") }
func GetOSSAccessKeyID() string            { return viper.GetString("OSS_ACCESS_KEY_ID") }
func GetOSSAccessKeySecret() string        { return viper.GetString("OSS_ACCESS_KEY_SECRET") }
func GetOSSBucketName() string             { return viper.GetString("OSS_BUCKET_NAME") }
func GetOSSRegion() string                 { return viper.GetString("OSS_REGION") }
func GetOSSTokenExpireSeconds() int        { return viper.GetInt("OSS_TOKEN_EXPIRE_SECONDS") }
