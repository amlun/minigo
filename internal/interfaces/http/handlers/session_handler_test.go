package handlers

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"minigo/internal/application/service"
	"minigo/internal/interfaces/middleware"

	"github.com/gin-gonic/gin"
)

type sessionHandlerStub struct {
	loginErr    error
	refreshErr  error
	logoutErr   error
	logoutID    string
	logoutCalls int
}

func (s *sessionHandlerStub) Login(context.Context, string, string) (service.SessionTokens, error) {
	return service.SessionTokens{}, s.loginErr
}
func (s *sessionHandlerStub) Refresh(context.Context, string) (service.SessionTokens, error) {
	return service.SessionTokens{}, s.refreshErr
}
func (s *sessionHandlerStub) Logout(_ context.Context, id string) error {
	s.logoutID = id
	s.logoutCalls++
	return s.logoutErr
}

func TestSessionTokenHandlersReturnUnavailableWithoutCachingOrLeakingStoreErrors(t *testing.T) {
	outage := &service.SessionUnavailableError{Cause: errors.New("private redis endpoint")}
	stub := &sessionHandlerStub{loginErr: outage, refreshErr: outage}
	handler := NewSessionHandler(stub)
	for _, tt := range []struct {
		name string
		body string
		fn   gin.HandlerFunc
	}{
		{name: "login", body: `{"phone":"13800138000","password":"secret"}`, fn: handler.Login},
		{name: "refresh", body: `{"refresh_token":"opaque-refresh-token"}`, fn: handler.Refresh},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			router.POST("/auth", tt.fn)
			req := httptest.NewRequest(http.MethodPost, "/auth", strings.NewReader(tt.body))
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, req)
			if recorder.Code != http.StatusServiceUnavailable {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("Pragma") != "no-cache" {
				t.Fatal("token endpoint allowed caching its response")
			}
			if strings.Contains(recorder.Body.String(), "private redis endpoint") {
				t.Fatal("response exposed the storage error")
			}
		})
	}
}

func TestSessionLogoutUsesAuthenticatedSessionAndRejectsMissingIdentity(t *testing.T) {
	const authenticatedID = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	stub := &sessionHandlerStub{}
	handler := NewSessionHandler(stub)

	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Set(middleware.ContextUserIDKey, int64(42))
		c.Set(middleware.ContextSessionIDKey, authenticatedID)
	})
	router.POST("/auth/logout", handler.Logout)
	req := httptest.NewRequest(http.MethodPost, "/auth/logout?session_id=client-controlled", strings.NewReader(`{"session_id":"client-controlled"}`))
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusOK || stub.logoutCalls != 1 || stub.logoutID != authenticatedID {
		t.Fatalf("logout used unexpected identity: status=%d calls=%d id=%q body=%s", recorder.Code, stub.logoutCalls, stub.logoutID, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("logout response allowed caching")
	}

	unauthenticated := gin.New()
	unauthenticated.POST("/auth/logout", handler.Logout)
	unauthenticatedRecorder := httptest.NewRecorder()
	unauthenticated.ServeHTTP(unauthenticatedRecorder, httptest.NewRequest(http.MethodPost, "/auth/logout", nil))
	if unauthenticatedRecorder.Code != http.StatusUnauthorized || unauthenticatedRecorder.Header().Get("WWW-Authenticate") != "Bearer" || stub.logoutCalls != 1 {
		t.Fatalf("unauthenticated logout was not rejected: status=%d calls=%d", unauthenticatedRecorder.Code, stub.logoutCalls)
	}
}

func TestSessionHandlerUnavailableWhenServiceIsNotConfigured(t *testing.T) {
	handler := NewSessionHandler(nil)
	router := gin.New()
	router.POST("/auth/refresh", handler.Refresh)
	req := httptest.NewRequest(http.MethodPost, "/auth/refresh", strings.NewReader(`{"refresh_token":"token"}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusServiceUnavailable || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected response: status=%d headers=%v body=%s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}

func TestSessionRefreshInvalidTokenReturnsBearerChallenge(t *testing.T) {
	handler := NewSessionHandler(&sessionHandlerStub{refreshErr: service.ErrInvalidSession})
	router := gin.New()
	router.POST("/auth/refresh", handler.Refresh)
	req := httptest.NewRequest(http.MethodPost, "/auth/refresh", strings.NewReader(`{"refresh_token":"invalid-token"}`))
	req.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, req)
	if recorder.Code != http.StatusUnauthorized || recorder.Header().Get("WWW-Authenticate") != "Bearer" || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected unauthorized response: status=%d headers=%v body=%s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
}
