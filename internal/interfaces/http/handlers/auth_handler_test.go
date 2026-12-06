package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"minigo/internal/application/service"
	"minigo/internal/domain/entity"
	"minigo/internal/domain/repository"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"
)

type handlerAuthRepo struct {
	repository.UserRepository
	user *entity.User
}

func (r handlerAuthRepo) GetByPhone(context.Context, string) (*entity.User, error) {
	return r.user, nil
}
func (r handlerAuthRepo) GetByID(context.Context, int64) (*entity.User, error) {
	return r.user, nil
}

func TestAuthHandlersRejectMissingIdentity(t *testing.T) {
	handler := NewAuthHandler(nil, nil)
	for _, tt := range []struct {
		name string
		fn   gin.HandlerFunc
	}{
		{name: "me", fn: handler.GetMe},
		{name: "password", fn: handler.ChangePassword},
		{name: "profile", fn: handler.UpdateProfile},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			router.GET("/auth", tt.fn)
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/auth", nil))
			if recorder.Code != http.StatusUnauthorized || recorder.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("handler accepted missing identity: status=%d body=%s", recorder.Code, recorder.Body.String())
			}
		})
	}
}

func TestLoginResponsePreventsTokenCaching(t *testing.T) {
	previousSecret, previousTTL := viper.Get("JWT_SECRET"), viper.Get("JWT_EXPIRE_DURATION")
	viper.Set("JWT_SECRET", "test-only-signing-key-with-at-least-32-bytes")
	viper.Set("JWT_EXPIRE_DURATION", "1h")
	t.Cleanup(func() {
		viper.Set("JWT_SECRET", previousSecret)
		viper.Set("JWT_EXPIRE_DURATION", previousTTL)
	})
	user := &entity.User{ID: 42}
	if err := user.SetPassword("private-password"); err != nil {
		t.Fatal(err)
	}
	handler := NewAuthHandler(service.NewAuthService(handlerAuthRepo{user: user}), nil)
	router := gin.New()
	router.POST("/login", handler.Login)
	recorder := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(`{"phone":"13800000000","password":"private-password"}`))
	req.Header.Set("Content-Type", "application/json")
	router.ServeHTTP(recorder, req)
	var result struct {
		Success bool   `json:"success"`
		Data    string `json:"data"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	if recorder.Code != http.StatusOK || !result.Success || result.Data == "" {
		t.Fatalf("valid login failed: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Cache-Control") != "no-store" || recorder.Header().Get("Pragma") != "no-cache" {
		t.Fatal("login response allows caching its bearer token")
	}
	if strings.Contains(recorder.Body.String(), "private-password") || strings.Contains(recorder.Body.String(), user.Password) {
		t.Fatal("login response exposed password material")
	}
}

func TestGetMeDoesNotExposePasswordMaterial(t *testing.T) {
	user := &entity.User{ID: 42, Name: "alice", Phone: "13800000000"}
	if err := user.SetPassword("private-password"); err != nil {
		t.Fatal(err)
	}
	handler := NewAuthHandler(nil, service.NewUserService(handlerAuthRepo{user: user}, nil))
	router := gin.New()
	router.Use(func(c *gin.Context) { c.Set("user_id", int64(42)) })
	router.GET("/me", handler.GetMe)
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/me", nil))
	if recorder.Code != http.StatusOK || recorder.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("unexpected profile response: status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	if strings.Contains(recorder.Body.String(), "password") || strings.Contains(recorder.Body.String(), user.Password) {
		t.Fatal("profile response exposed password material")
	}
}

func TestAuthJSONErrorsDoNotEchoCredentials(t *testing.T) {
	handler := NewAuthHandler(nil, nil)
	for _, body := range []string{
		`{"phone":"13800000000","password":{"private-password":true}}`,
		`{"phone":"13800000000","password":"private-password","extra":`,
	} {
		router := gin.New()
		router.POST("/login", handler.Login)
		recorder := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/login", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		router.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest || strings.Contains(recorder.Body.String(), "private-password") || strings.Contains(recorder.Body.String(), "13800000000") {
			t.Fatalf("unsafe invalid-login response: status=%d body=%s", recorder.Code, recorder.Body.String())
		}
	}
}
