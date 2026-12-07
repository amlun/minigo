package http

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/spf13/viper"

	"minigo/internal/infrastructure/config"
)

func applicationConfig(t *testing.T) {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
	viper.Set("ENV", "dev")
	viper.Set("JWT_SECRET", "application-test-secret")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	viper.Set("FILES_LOCAL_DIR", root)
	viper.Set("HTTP_MAX_BODY_BYTES", 10<<20)
}

func TestApplicationDefaultDoesNotRequireOptionalResources(t *testing.T) {
	applicationConfig(t)
	viper.Set("REDIS_URL", "invalid-and-disabled")
	app, err := NewApplication(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })
	if app.Cache != nil {
		t.Fatal("default application enabled a cache")
	}
	for _, path := range []string{"/docs/", "/openapi.json", "/api/notes", "/api/files/0123456789abcdef0123456789abcdef", "/metrics"} {
		w := httptest.NewRecorder()
		app.Router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != http.StatusNotFound {
			t.Fatalf("disabled %s returned %d", path, w.Code)
		}
	}
	w := httptest.NewRecorder()
	app.Router.ServeHTTP(w, httptest.NewRequest("POST", "/api/auth/refresh", strings.NewReader(`{}`)))
	if w.Code != http.StatusNotFound {
		t.Fatalf("disabled refresh returned %d", w.Code)
	}
}

func TestApplicationOptionalRoutesAgreeWithDocumentation(t *testing.T) {
	for _, redisEnabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "memory", true: "redis"}[redisEnabled], func(t *testing.T) {
			applicationConfig(t)
			for _, key := range []string{"DOCS_ENABLED", "EXAMPLE_NOTES_ENABLED", "FILES_ENABLED", "SESSION_ENABLED", "METRICS_ENABLED"} {
				viper.Set(key, true)
			}
			viper.Set("CACHE_DRIVER", "memory")
			if redisEnabled {
				server := miniredis.RunT(t)
				viper.Set("CACHE_DRIVER", "redis")
				viper.Set("SESSION_STORE", "redis")
				viper.Set("REDIS_URL", "redis://"+server.Addr()+"/0")
			}
			app, err := NewApplication(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = app.Close() })
			if err := app.Cache.Set(context.Background(), "example", []byte("value"), time.Minute); err != nil {
				t.Fatal(err)
			}
			if got, err := app.Cache.Get(context.Background(), "example"); err != nil || string(got) != "value" {
				t.Fatalf("configured cache: %q %v", got, err)
			}
			w := httptest.NewRecorder()
			app.Router.ServeHTTP(w, httptest.NewRequest("GET", "/openapi.json", nil))
			var document struct {
				Paths map[string]map[string]json.RawMessage `json:"paths"`
			}
			if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &document) != nil {
				t.Fatalf("document: %d %s", w.Code, w.Body.String())
			}
			routes := map[string]bool{}
			for _, route := range app.Router.Routes() {
				path := strings.ReplaceAll(strings.ReplaceAll(route.Path, ":id", "{id}"), ":key", "{key}")
				routes[strings.ToLower(route.Method)+" "+path] = true
			}
			for path, methods := range document.Paths {
				for method := range methods {
					if !routes[method+" "+path] {
						t.Fatalf("documented route is unavailable: %s %s", method, path)
					}
				}
			}
			for _, request := range []struct{ method, path string }{
				{"GET", "/api/notes"}, {"POST", "/api/notes"}, {"PATCH", "/api/notes/1"},
				{"POST", "/api/files"}, {"GET", "/api/files/0123456789abcdef0123456789abcdef"},
				{"POST", "/api/auth/logout"}, {"GET", "/api/auth/me"},
			} {
				w := httptest.NewRecorder()
				app.Router.ServeHTTP(w, httptest.NewRequest(request.method, request.path, nil))
				if w.Code != http.StatusUnauthorized {
					t.Fatalf("%s %s must require authentication: %d %s", request.method, request.path, w.Code, w.Body.String())
				}
			}
			if err := app.Close(); err != nil {
				t.Fatal(err)
			}
			if err := app.Close(); err != nil {
				t.Fatal("Close must be idempotent", err)
			}
		})
	}
}

func TestApplicationRejectsUnavailableRedisAndInvalidCache(t *testing.T) {
	applicationConfig(t)
	viper.Set("CACHE_DRIVER", "unsupported")
	if app, err := NewApplication(context.Background(), nil); app != nil || err == nil {
		t.Fatal("unsupported driver was accepted")
	}
	viper.Set("CACHE_DRIVER", "redis")
	viper.Set("REDIS_URL", "redis://:private-credential@127.0.0.1:1/0")
	viper.Set("REDIS_TIMEOUT", "50ms")
	app, err := NewApplication(context.Background(), nil)
	if app != nil || err == nil || strings.Contains(err.Error(), "private-credential") {
		t.Fatalf("unavailable Redis must fail startup without leaking credentials: %v", err)
	}
}
