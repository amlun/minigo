package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"minigo/internal/domain/entity"
	"minigo/internal/infrastructure/auth"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
)

func middlewareAuthToken(t *testing.T) string {
	t.Helper()
	previous := viper.Get("JWT_SECRET")
	viper.Set("JWT_SECRET", "test-only-signing-key-with-at-least-32-bytes")
	t.Cleanup(func() { viper.Set("JWT_SECRET", previous) })
	token, err := auth.GenerateToken(42, entity.RoleUser, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestAuthMiddlewareRequiresBearerSchemeAndValidToken(t *testing.T) {
	token := middlewareAuthToken(t)
	for _, tt := range []struct {
		name    string
		headers []string
		want    int
	}{
		{name: "missing", want: http.StatusUnauthorized},
		{name: "raw token", headers: []string{token}, want: http.StatusUnauthorized},
		{name: "wrong scheme", headers: []string{"Basic " + token}, want: http.StatusUnauthorized},
		{name: "empty bearer", headers: []string{"Bearer "}, want: http.StatusUnauthorized},
		{name: "extra fields", headers: []string{"Bearer " + token + " extra"}, want: http.StatusUnauthorized},
		{name: "duplicate headers", headers: []string{"Bearer " + token, "Bearer " + token}, want: http.StatusUnauthorized},
		{name: "invalid signature", headers: []string{"Bearer not-a-token"}, want: http.StatusUnauthorized},
		{name: "valid", headers: []string{"Bearer " + token}, want: http.StatusNoContent},
		{name: "case insensitive scheme", headers: []string{"bEaReR " + token}, want: http.StatusNoContent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			router.Use(AuthMiddleware())
			called := false
			router.GET("/private", func(c *gin.Context) {
				called = true
				if GetUserIDFromContext(c) != 42 || c.GetString(ContextUserRoleKey) != entity.RoleUser {
					t.Fatal("verified identity was not injected into request context")
				}
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodGet, "/private", nil)
			for _, value := range tt.headers {
				req.Header.Add("Authorization", value)
			}
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			if recorder.Code != tt.want || called != (tt.want == http.StatusNoContent) {
				t.Fatalf("unexpected authentication result: status=%d called=%v body=%s", recorder.Code, called, recorder.Body.String())
			}
			if tt.want == http.StatusUnauthorized && recorder.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatal("unauthorized response missing Bearer challenge")
			}
			if strings.Contains(recorder.Body.String(), token) {
				t.Fatal("response exposed the submitted token")
			}
		})
	}
}

func TestAuthAndRoleMiddlewareSupportApplicationRoles(t *testing.T) {
	middlewareAuthToken(t) // Configure and restore the signing key.
	token, err := auth.GenerateToken(42, "editor", time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	for _, allowedRole := range []string{"editor", entity.RoleAdmin} {
		t.Run(allowedRole, func(t *testing.T) {
			router := gin.New()
			router.GET("/private", AuthMiddleware(), RequireRoleMiddleware(allowedRole), func(c *gin.Context) {
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodGet, "/private", nil)
			req.Header.Set("Authorization", "Bearer "+token)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			want := http.StatusForbidden
			if allowedRole == "editor" {
				want = http.StatusNoContent
			}
			if recorder.Code != want {
				t.Fatalf("role %q: status=%d body=%s", allowedRole, recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestRequireRoleChecksAuthenticatedIdentityAndAllowedRole(t *testing.T) {
	for _, tt := range []struct {
		name string
		id   interface{}
		role interface{}
		want int
	}{
		{name: "missing identity", role: entity.RoleAdmin, want: http.StatusUnauthorized},
		{name: "zero identity", id: int64(0), role: entity.RoleAdmin, want: http.StatusUnauthorized},
		{name: "wrong ID type", id: "42", role: entity.RoleAdmin, want: http.StatusUnauthorized},
		{name: "missing role", id: int64(42), want: http.StatusUnauthorized},
		{name: "wrong role type", id: int64(42), role: 1, want: http.StatusUnauthorized},
		{name: "empty role", id: int64(42), role: "", want: http.StatusUnauthorized},
		{name: "blank role", id: int64(42), role: " \t", want: http.StatusUnauthorized},
		{name: "unlisted role", id: int64(42), role: "superuser", want: http.StatusForbidden},
		{name: "user denied", id: int64(42), role: entity.RoleUser, want: http.StatusForbidden},
		{name: "admin allowed", id: int64(42), role: entity.RoleAdmin, want: http.StatusNoContent},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			router.Use(func(c *gin.Context) {
				if tt.id != nil {
					c.Set(ContextUserIDKey, tt.id)
				}
				if tt.role != nil {
					c.Set(ContextUserRoleKey, tt.role)
				}
			})
			router.Use(RequireRoleMiddleware(entity.RoleAdmin))
			called := false
			router.GET("/admin", func(c *gin.Context) { called = true; c.Status(http.StatusNoContent) })
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/admin", nil))
			if recorder.Code != tt.want || called != (tt.want == http.StatusNoContent) {
				t.Fatalf("unexpected authorization result: status=%d called=%v body=%s", recorder.Code, called, recorder.Body.String())
			}
		})
	}
}
