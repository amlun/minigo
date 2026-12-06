package http

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/spf13/viper"

	"minigo/internal/infrastructure/config"
	"minigo/internal/interfaces/response"
)

func testRouter(t *testing.T) *gin.Engine {
	t.Helper()
	viper.Reset()
	t.Cleanup(viper.Reset)
	if err := config.Load(); err != nil {
		t.Fatal(err)
	}
	viper.Set("ENV", "prod")
	viper.Set("CORS_ALLOWED_ORIGINS", []string{"https://app.example"})
	viper.Set("LOGIN_RATE_LIMIT_CAPACITY", 2)
	viper.Set("LOGIN_RATE_LIMIT_INTERVAL", "1h")
	viper.Set("HTTP_MAX_BODY_BYTES", 128)
	return BuildRouter(nil)
}

func TestOperationalEndpointsAndRecovery(t *testing.T) {
	router := testRouter(t)
	router.GET("/panic", func(c *gin.Context) { panic("private panic details") })
	cases := []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodGet, "/api/health", 200, ""},
		{http.MethodGet, "/api/ready", 503, "SERVICE_UNAVAILABLE"},
		{http.MethodGet, "/missing", 404, "NOT_FOUND"},
		{http.MethodPost, "/api/health", 405, "METHOD_NOT_ALLOWED"},
		{http.MethodGet, "/panic", 500, "INTERNAL_ERROR"},
	}
	for _, tc := range cases {
		t.Run(tc.path+tc.method, func(t *testing.T) {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, nil))
			if w.Code != tc.status {
				t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
			}
			if w.Header().Get("X-Request-ID") == "" {
				t.Fatal("missing request ID")
			}
			if tc.code != "" {
				var body response.Response
				if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
					t.Fatal(err)
				}
				if body.Code != tc.code || body.Success {
					t.Fatalf("response = %+v", body)
				}
			}
			if strings.Contains(w.Body.String(), "private") {
				t.Fatal("internal error leaked")
			}
		})
	}
}

func TestLoginLimitsCannotBeBypassedWithForwardedIP(t *testing.T) {
	router := testRouter(t)
	for i, forwarded := range []string{"1.1.1.1", "2.2.2.2", "3.3.3.3"} {
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Forwarded-For", forwarded)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		want := http.StatusBadRequest
		if i == 2 {
			want = http.StatusTooManyRequests
		}
		if w.Code != want {
			t.Fatalf("request %d status=%d body=%s", i, w.Code, w.Body.String())
		}
		if i == 2 && w.Header().Get("Retry-After") == "" {
			t.Fatal("missing retry guidance")
		}
	}
}

func TestRequestBodyLimitsAndPreflight(t *testing.T) {
	for _, chunked := range []bool{false, true} {
		router := testRouter(t)
		req := httptest.NewRequest(http.MethodPost, "/api/auth/login", strings.NewReader(`{"phone":"13800138000","password":"`+strings.Repeat("a", 256)+`"}`))
		req.Header.Set("Content-Type", "application/json")
		if chunked {
			req.ContentLength = -1
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("chunked=%v status=%d body=%s", chunked, w.Code, w.Body.String())
		}
	}
	router := testRouter(t)
	req := httptest.NewRequest(http.MethodOptions, "/api/auth/login", nil)
	req.Header.Set("Origin", "https://app.example")
	req.Header.Set("Access-Control-Request-Method", "POST")
	req.Header.Set("Access-Control-Request-Headers", "X-Request-ID, Authorization")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	if w.Code != http.StatusNoContent || w.Header().Get("Access-Control-Allow-Origin") != "https://app.example" || w.Header().Get("X-Request-ID") == "" {
		t.Fatalf("preflight: %d %+v", w.Code, w.Header())
	}
	if !strings.Contains(w.Header().Get("Access-Control-Allow-Headers"), "X-Request-ID") {
		t.Fatal("request ID header blocked by CORS")
	}
	if !strings.Contains(w.Header().Get("Access-Control-Expose-Headers"), "X-Request-ID") {
		t.Fatal("browser cannot read request ID")
	}
}
