package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"minigo/internal/application/service"
	"minigo/internal/domain/entity"
	"minigo/internal/infrastructure/auth"

	"github.com/gin-gonic/gin"
)

type sessionValidatorFunc func(context.Context, string, int64) error

func (f sessionValidatorFunc) ValidateSession(ctx context.Context, id string, userID int64) error {
	return f(ctx, id, userID)
}

func sessionMiddlewareToken(t *testing.T, sessionID string) string {
	t.Helper()
	middlewareAuthToken(t) // Configure the test signing key and register cleanup.
	token, err := auth.GenerateSessionToken(42, entity.RoleUser, sessionID, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestSessionAuthMiddlewareRequiresStatefulTokenAndValidatesSession(t *testing.T) {
	legacyToken := middlewareAuthToken(t)
	sessionID := strings.Repeat("a", 64)
	sessionToken := sessionMiddlewareToken(t, sessionID)
	for _, tt := range []struct {
		name       string
		token      string
		validator  SessionValidator
		wantStatus int
		wantCalled bool
	}{
		{name: "legacy stateless token", token: legacyToken, validator: sessionValidatorFunc(func(context.Context, string, int64) error { return nil }), wantStatus: http.StatusUnauthorized},
		{name: "missing validator", token: sessionToken, wantStatus: http.StatusServiceUnavailable},
		{name: "invalid session", token: sessionToken, validator: sessionValidatorFunc(func(context.Context, string, int64) error { return service.ErrInvalidSession }), wantStatus: http.StatusUnauthorized},
		{name: "storage outage", token: sessionToken, validator: sessionValidatorFunc(func(context.Context, string, int64) error { return service.ErrSessionUnavailable }), wantStatus: http.StatusServiceUnavailable},
		{name: "valid session", token: sessionToken, validator: sessionValidatorFunc(func(_ context.Context, gotID string, gotUserID int64) error {
			if gotID != sessionID || gotUserID != 42 {
				t.Fatalf("validator received id=%q userID=%d", gotID, gotUserID)
			}
			return nil
		}), wantStatus: http.StatusNoContent, wantCalled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			called := false
			router.GET("/private", SessionAuthMiddleware(tt.validator), func(c *gin.Context) {
				called = true
				if GetUserIDFromContext(c) != 42 || c.GetString(ContextUserRoleKey) != entity.RoleUser || GetSessionIDFromContext(c) != sessionID {
					t.Error("session identity was not fully injected into context")
				}
				c.Status(http.StatusNoContent)
			})
			req := httptest.NewRequest(http.MethodGet, "/private", nil)
			req.Header.Set("Authorization", "Bearer "+tt.token)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			if recorder.Code != tt.wantStatus || called != tt.wantCalled {
				t.Fatalf("status=%d called=%v body=%s", recorder.Code, called, recorder.Body.String())
			}
			if tt.wantStatus == http.StatusUnauthorized && recorder.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatal("unauthorized response missing Bearer challenge")
			}
			if tt.wantStatus == http.StatusServiceUnavailable && strings.Contains(recorder.Body.String(), "session service is temporarily unavailable") {
				t.Fatal("storage failure leaked an internal error")
			}
		})
	}
}

func TestSessionAuthMiddlewareMapsUnknownValidatorErrorsToUnavailable(t *testing.T) {
	token := sessionMiddlewareToken(t, strings.Repeat("b", 64))
	router := gin.New()
	router.GET("/private", SessionAuthMiddleware(sessionValidatorFunc(func(context.Context, string, int64) error {
		return errors.New("private redis endpoint")
	})), func(c *gin.Context) { c.Status(http.StatusNoContent) })
	req := httptest.NewRequest(http.MethodGet, "/private", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusServiceUnavailable || strings.Contains(recorder.Body.String(), "private redis endpoint") {
		t.Fatalf("unexpected validator failure response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}
