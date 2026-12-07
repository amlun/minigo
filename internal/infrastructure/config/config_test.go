package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/spf13/viper"
)

func setupConfig(t *testing.T) {
	t.Helper()
	viper.Reset()
	previous, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chdir(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chdir(previous); viper.Reset() })
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	viper.Set("ENV", "prod")
	viper.Set("DB_DSN", "postgres://postgres:private-password@localhost:5432/minigo?sslmode=disable")
	viper.Set("JWT_SECRET", strings.Repeat("a", 32))
}

func TestValidateConfiguration(t *testing.T) {
	cases := []struct {
		name, key string
		value     interface{}
	}{
		{"environment", "ENV", "production"},
		{"port", "PORT", "65536"},
		{"dsn", "DB_DSN", ""},
		{"dsn user", "DB_DSN", "postgres://:private-password@localhost/minigo"},
		{"unix dsn path", "DB_DSN", "unix://minigo"},
		{"short secret", "JWT_SECRET", "short"},
		{"example secret", "JWT_SECRET", "a_long_example_secret_change_me_12345678"},
		{"invalid duration", "JWT_EXPIRE_DURATION", "tomorrow"},
		{"subsecond JWT duration", "JWT_EXPIRE_DURATION", "1ns"},
		{"negative duration", "HTTP_READ_TIMEOUT", "-1s"},
		{"open connections", "DB_MAX_OPEN_CONNS", 0},
		{"idle connections", "DB_MAX_IDLE_CONNS", 26},
		{"body limit", "HTTP_MAX_BODY_BYTES", 0},
		{"login capacity", "LOGIN_RATE_LIMIT_CAPACITY", 0},
		{"trusted proxies", "TRUSTED_PROXIES", "bad-proxy"},
		{"origin with path", "CORS_ALLOWED_ORIGINS", "https://example.com/path"},
		{"invalid optional flag", "FILES_ENABLED", "maybe"},
		{"unknown cache", "CACHE_DRIVER", "invalid"},
		{"unknown session store", "SESSION_STORE", "invalid"},
		{"redis timeout", "REDIS_TIMEOUT", "0s"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			setupConfig(t)
			viper.Set(tc.key, tc.value)
			err := Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) {
				t.Fatalf("Validate() = %v, want error for %s", err, tc.key)
			}
			if strings.Contains(err.Error(), "private-password") {
				t.Fatal("configuration error exposed password")
			}
		})
	}
	t.Run("valid defaults with credentials", func(t *testing.T) {
		setupConfig(t)
		if err := Validate(); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("all errors reported", func(t *testing.T) {
		setupConfig(t)
		viper.Set("PORT", "bad")
		viper.Set("JWT_SECRET", "short")
		err := Validate()
		if err == nil || !strings.Contains(err.Error(), "PORT") || !strings.Contains(err.Error(), "JWT_SECRET") {
			t.Fatalf("incomplete error: %v", err)
		}
	})
}

func TestValidatePreservesDriverAndLibraryConfiguration(t *testing.T) {
	for _, dsn := range []string{
		"postgres:///minigo?sslmode=disable",
		"postgresql://localhost/minigo",
		"unix://minigo/var/run/postgresql/.s.PGSQL.5432?sslmode=disable",
		"postgres:///minigo?host=/var/run/postgresql/.s.PGSQL.5432&sslmode=disable",
	} {
		t.Run(dsn, func(t *testing.T) {
			setupConfig(t)
			viper.Set("DB_DSN", dsn)
			for _, key := range []string{"HTTP_READ_HEADER_TIMEOUT", "HTTP_READ_TIMEOUT", "HTTP_WRITE_TIMEOUT", "HTTP_IDLE_TIMEOUT", "DB_CONN_MAX_LIFETIME", "DB_CONN_MAX_IDLE_TIME"} {
				viper.Set(key, "0s")
			}
			if err := Validate(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestEmptyEnvironmentListsOverrideFileConfiguration(t *testing.T) {
	setupConfig(t)
	if err := os.WriteFile("config.yaml", []byte("TRUSTED_PROXIES: [127.0.0.1]\nCORS_ALLOWED_ORIGINS: [https://example.com]\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TRUSTED_PROXIES", "")
	t.Setenv("CORS_ALLOWED_ORIGINS", "")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if len(GetTrustedProxies()) != 0 || len(GetCORSAllowedOrigins()) != 0 {
		t.Fatalf("explicit empty environment did not override file: proxies=%v origins=%v", GetTrustedProxies(), GetCORSAllowedOrigins())
	}
}

func TestLoadConfigurationPrecedenceAndLists(t *testing.T) {
	setupConfig(t)
	viper.Reset()
	if err := os.WriteFile(filepath.Join(".", ".env"), []byte("PORT=8809\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile("config.yaml", []byte("PORT: 8810\nTRUSTED_PROXIES:\n  - 127.0.0.1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PORT", "8811")
	t.Setenv("CORS_ALLOWED_ORIGINS", "https://one.example, https://two.example")
	if err := Load(); err != nil {
		t.Fatal(err)
	}
	if GetPort() != "8811" {
		t.Fatalf("PORT = %q, want environment override", GetPort())
	}
	if got := GetCORSAllowedOrigins(); len(got) != 2 || got[1] != "https://two.example" {
		t.Fatalf("origins = %#v", got)
	}
	if got := GetTrustedProxies(); len(got) != 1 || got[0] != "127.0.0.1" {
		t.Fatalf("proxies = %#v", got)
	}
}

func TestOptionalFeaturesValidateOnlyEnabledResources(t *testing.T) {
	setupConfig(t)
	viper.Set("REDIS_URL", "invalid-disabled-url")
	if err := Validate(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		settings map[string]interface{}
		key      string
	}{
		{"redis URL", map[string]interface{}{"CACHE_DRIVER": "redis", "REDIS_URL": "redis://private-secret@"}, "REDIS_URL"},
		{"session ttl", map[string]interface{}{"SESSION_ENABLED": true, "SESSION_ACCESS_TTL": "1h", "SESSION_REFRESH_TTL": "30m"}, "SESSION_REFRESH_TTL"},
		{"multipart headroom", map[string]interface{}{"FILES_ENABLED": true}, "FILES_MAX_BYTES"},
		{"metrics token", map[string]interface{}{"METRICS_ENABLED": true}, "METRICS_TOKEN"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setupConfig(t)
			for key, value := range tc.settings {
				viper.Set(key, value)
			}
			err := Validate()
			if err == nil || !strings.Contains(err.Error(), tc.key) || strings.Contains(err.Error(), "private-secret") {
				t.Fatalf("Validate: %v", err)
			}
		})
	}
	t.Run("all local features", func(t *testing.T) {
		setupConfig(t)
		viper.Set("ENV", "dev")
		viper.Set("FILES_ENABLED", true)
		viper.Set("HTTP_MAX_BODY_BYTES", 10<<20)
		viper.Set("SESSION_ENABLED", true)
		viper.Set("CACHE_DRIVER", "memory")
		viper.Set("METRICS_ENABLED", true)
		if err := Validate(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestLoadRejectsMalformedOptionalFile(t *testing.T) {
	for _, tc := range []struct{ path, text string }{
		{"config.yaml", "JWT_SECRET: [private-password"},
		{".env", "JWT_SECRET=\"private-password"},
	} {
		t.Run(tc.path, func(t *testing.T) {
			setupConfig(t)
			if err := os.WriteFile(tc.path, []byte(tc.text), 0600); err != nil {
				t.Fatal(err)
			}
			err := Load()
			if err == nil {
				t.Fatal("malformed config was silently ignored")
			}
			if strings.Contains(err.Error(), "private-password") {
				t.Fatal("configuration parse error exposed secret")
			}
		})
	}
}
