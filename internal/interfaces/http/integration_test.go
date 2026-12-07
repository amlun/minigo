package http

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/viper"
	"github.com/uptrace/bun"
	"github.com/uptrace/bun/dialect/pgdialect"
	"github.com/uptrace/bun/driver/pgdriver"

	appsvc "minigo/internal/application/service"
	"minigo/internal/domain/entity"
	domainstorage "minigo/internal/domain/storage"
	"minigo/pkg/cache"
)

// These tests create and remove only a random schema. They never initialize or
// drop application tables in the database's public schema.
func integrationDatabase(t *testing.T) *bun.DB {
	t.Helper()
	if os.Getenv("MINIGO_INTEGRATION") != "1" {
		t.Skip("set MINIGO_INTEGRATION=1 and MINIGO_TEST_DB_DSN to run PostgreSQL integration tests")
	}
	dsn := os.Getenv("MINIGO_TEST_DB_DSN")
	if dsn == "" {
		t.Fatal("MINIGO_TEST_DB_DSN is required when MINIGO_INTEGRATION=1")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	admin := bun.NewDB(sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn))), pgdialect.New())
	t.Cleanup(func() { _ = admin.Close() })
	if err := admin.PingContext(ctx); err != nil {
		t.Fatal("cannot connect to integration PostgreSQL")
	}
	schema := "minigo_http_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA ?", bun.Ident(schema)); err != nil {
		t.Fatalf("create isolated integration schema: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanupCtx, "DROP SCHEMA ? CASCADE", bun.Ident(schema)); err != nil {
			t.Errorf("remove integration schema: %v", err)
		}
	})
	db := bun.NewDB(sql.OpenDB(pgdriver.NewConnector(pgdriver.WithDSN(dsn), pgdriver.WithConnParams(map[string]interface{}{"search_path": schema}))), pgdialect.New())
	db.SetMaxOpenConns(4)
	db.SetMaxIdleConns(2)
	t.Cleanup(func() { _ = db.Close() })
	for _, path := range []string{"migrations/001_init.sql", "examples/notes/schema.sql"} {
		text, err := os.ReadFile(filepath.Join("..", "..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := db.ExecContext(ctx, string(text)); err != nil {
			t.Fatalf("initialize isolated integration schema from %s: %v", path, err)
		}
	}
	for id, phone := range map[int64]string{1: "13800138000", 2: "13800138001"} {
		user := &entity.User{ID: id, Name: fmt.Sprintf("demo%d", id), Phone: phone}
		if err := user.SetPassword("password123"); err != nil {
			t.Fatal(err)
		}
		if _, err := db.NewInsert().Model(user).Exec(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return db
}

func integrationRequest(t *testing.T, handler http.Handler, method, path, token string, body []byte, contentType string, want int) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, req)
	if w.Code != want {
		t.Fatalf("%s %s: status=%d want=%d body=%s", method, path, w.Code, want, w.Body.String())
	}
	if w.Header().Get("X-Request-ID") == "" {
		t.Fatal("missing request ID")
	}
	return w
}

func integrationData[T any](t *testing.T, w *httptest.ResponseRecorder) T {
	t.Helper()
	var envelope struct {
		Success bool `json:"success"`
		Data    T    `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &envelope); err != nil || !envelope.Success {
		t.Fatalf("invalid successful response: %s", w.Body.String())
	}
	return envelope.Data
}

func TestIntegrationApplication(t *testing.T) {
	for _, mode := range []string{"jwt", "memory", "redis"} {
		t.Run(mode, func(t *testing.T) {
			if mode == "redis" && os.Getenv("MINIGO_TEST_REDIS_URL") == "" {
				t.Skip("set MINIGO_TEST_REDIS_URL for real Redis integration")
			}
			db := integrationDatabase(t)
			applicationConfig(t)
			for _, key := range []string{"DOCS_ENABLED", "EXAMPLE_NOTES_ENABLED", "FILES_ENABLED", "METRICS_ENABLED"} {
				viper.Set(key, true)
			}
			viper.Set("SESSION_ENABLED", mode != "jwt")
			viper.Set("CACHE_DRIVER", "memory")
			viper.Set("METRICS_TOKEN", "integration-metrics-token")
			viper.Set("LOGIN_RATE_LIMIT_CAPACITY", 100)
			if mode == "redis" {
				viper.Set("SESSION_STORE", "redis")
				viper.Set("CACHE_DRIVER", "redis")
				viper.Set("REDIS_URL", os.Getenv("MINIGO_TEST_REDIS_URL"))
				viper.Set("REDIS_PREFIX", "minigo:test:"+uuid.NewString()+":")
			}
			app, err := NewApplication(context.Background(), db)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = app.Close() })
			request := func(method, path, token, body string, want int) *httptest.ResponseRecorder {
				return integrationRequest(t, app.Router, method, path, token, []byte(body), "application/json", want)
			}
			request("GET", "/api/ready", "", "", 200)
			login := func(phone string) (string, string) {
				w := request("POST", "/api/auth/login", "", `{"phone":"`+phone+`","password":"password123"}`, 200)
				if w.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("login response can be cached")
				}
				if mode == "jwt" {
					return integrationData[string](t, w), ""
				}
				tokens := integrationData[appsvc.SessionTokens](t, w)
				return tokens.AccessToken, tokens.RefreshToken
			}
			access, refresh := login("13800138000")
			other, _ := login("13800138001")
			me := request("GET", "/api/auth/me", access, "", 200)
			if strings.Contains(me.Body.String(), "password") {
				t.Fatal("credentials leaked in current user")
			}
			created := integrationData[map[string]interface{}](t, request("POST", "/api/notes", access, `{"title":"first note","content":"hello","completed":true}`, 200))
			id, ok := created["id"].(string)
			if !ok || id == "" || created["ownerId"] != "1" {
				t.Fatalf("note IDs must be strings: %+v", created)
			}
			path := "/api/notes/" + id
			request("POST", "/api/notes", access, `{"title":"first note"}`, 409)
			request("GET", path, other, "", 404)
			request("PATCH", path, other, `{"title":"stolen"}`, 404)
			request("DELETE", path, other, "", 404)
			updated := integrationData[map[string]interface{}](t, request("PATCH", path, access, `{"completed":false,"content":""}`, 200))
			if updated["completed"] != false || updated["content"] != "" || updated["title"] != "first note" {
				t.Fatalf("partial patch lost values: %+v", updated)
			}
			page := integrationData[struct {
				Items []entity.Note `json:"items"`
				Total int           `json:"total"`
			}](t, request("GET", "/api/notes?keyword=first&completed=false&sortBy=createdAt&sortOrder=asc&pageSize=1", access, "", 200))
			if page.Total != 1 || len(page.Items) != 1 || page.Items[0].Title != "first note" {
				t.Fatalf("filtered list: %+v", page)
			}
			request("GET", "/api/notes?sortBy=unknown", access, "", 400)
			request("PATCH", path, access, `{}`, 400)
			request("DELETE", path, access, "", 200)
			request("GET", path, access, "", 404)
			request("POST", "/api/notes", access, `{"title":"first note"}`, 200)

			var upload bytes.Buffer
			writer := multipart.NewWriter(&upload)
			part, err := writer.CreateFormFile("file", "hello.txt")
			if err != nil {
				t.Fatal(err)
			}
			content := "hello from minigo\n"
			if _, err := part.Write([]byte(content)); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			w := integrationRequest(t, app.Router, "POST", "/api/files", access, upload.Bytes(), writer.FormDataContentType(), 200)
			file := integrationData[domainstorage.Object](t, w)
			if file.Size != int64(len(content)) || file.Key == "" || !strings.HasPrefix(file.ContentType, "text/plain") {
				t.Fatalf("uploaded object: %+v", file)
			}
			filePath := "/api/files/" + file.Key
			request("GET", filePath, other, "", 404)
			request("DELETE", filePath, other, "", 404)
			download := request("GET", filePath, access, "", 200)
			if download.Body.String() != content || !strings.HasPrefix(download.Header().Get("Content-Disposition"), "attachment;") {
				t.Fatal("download did not preserve bytes and attachment disposition")
			}
			request("DELETE", filePath, access, "", 200)
			request("GET", filePath, access, "", 404)

			loader, err := cache.NewLoader(app.Cache, cache.LoaderOptions{})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			value, err := loader.Get(ctx, "example:1", time.Minute, func(context.Context) ([]byte, error) { return []byte("first"), nil })
			if err != nil || string(value) != "first" {
				t.Fatalf("initial cache load: %q %v", value, err)
			}
			if err := app.Cache.Delete(ctx, "example:1"); err != nil {
				t.Fatal(err)
			}
			value, err = loader.Get(ctx, "example:1", time.Minute, func(context.Context) ([]byte, error) { return []byte("updated"), nil })
			if err != nil || string(value) != "updated" {
				t.Fatalf("cache invalidation: %q %v", value, err)
			}
			if err := app.Cache.Delete(ctx, "example:1"); err != nil {
				t.Fatal(err)
			}

			if mode != "jwt" {
				w := request("POST", "/api/auth/refresh", "", `{"refresh_token":"`+refresh+`"}`, 200)
				next := integrationData[appsvc.SessionTokens](t, w)
				if next.RefreshToken == refresh || next.AccessToken == "" {
					t.Fatal("refresh token did not rotate")
				}
				request("POST", "/api/auth/refresh", "", `{"refresh_token":"`+refresh+`"}`, 401)
				request("GET", "/api/notes", next.AccessToken, "", 401)
				access, _ = login("13800138000")
				if mode == "redis" {
					// A second application instance must share revocation through Redis.
					second, err := NewApplication(ctx, db)
					if err != nil {
						t.Fatal(err)
					}
					t.Cleanup(func() { _ = second.Close() })
					integrationRequest(t, second.Router, "GET", "/api/auth/me", access, nil, "", 200)
					integrationRequest(t, second.Router, "POST", "/api/auth/logout", access, nil, "", 200)
				} else {
					request("POST", "/api/auth/logout", access, "", 200)
				}
				request("GET", "/api/notes", access, "", 401)
				access, _ = login("13800138000")
				request("PUT", "/api/auth/password", access, `{"old_password":"password123","new_password":"replacement123"}`, 200)
				request("GET", "/api/auth/me", access, "", 401)
				request("POST", "/api/auth/logout", other, "", 200)
			} else {
				request("POST", "/api/auth/refresh", "", `{}`, 404)
			}
			request("GET", "/metrics", "", "", 401)
			metrics := request("GET", "/metrics", "integration-metrics-token", "", 200)
			for _, expected := range []string{"minigo_http_requests_total", "minigo_http_request_duration_seconds", "go_sql_open_connections"} {
				if !strings.Contains(metrics.Body.String(), expected) {
					t.Fatalf("missing metric family %s", expected)
				}
			}
		})
	}
}
