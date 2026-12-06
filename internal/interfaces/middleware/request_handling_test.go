package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestRequestIDPropagation(t *testing.T) {
	for _, input := range []string{"trace-123_ab:cd", "", "contains spaces", strings.Repeat("a", 129), "换行"} {
		router := gin.New()
		router.Use(RequestIDMiddleware())
		var ginID, contextID string
		router.GET("/", func(c *gin.Context) {
			ginID = GetRequestID(c)
			contextID = GetRequestIDFromContext(c.Request.Context())
			c.Status(http.StatusNoContent)
		})
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set(RequestIDHeader, input)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		id := w.Header().Get(RequestIDHeader)
		if !validRequestID(id) || ginID != id || contextID != id {
			t.Fatalf("input=%q IDs response=%q gin=%q context=%q", input, id, ginID, contextID)
		}
		if validRequestID(input) && id != input {
			t.Fatal("valid caller ID replaced")
		}
		if !validRequestID(input) && id == input {
			t.Fatal("invalid caller ID preserved")
		}
	}
}

func TestCORSOriginIsolation(t *testing.T) {
	for _, origin := range []string{"https://app.example", "https://untrusted.example", ""} {
		router := gin.New()
		router.Use(CORSMiddlewareWithConfig([]string{"https://app.example"}, true))
		router.GET("/", func(c *gin.Context) { c.Status(http.StatusNoContent) })
		req := httptest.NewRequest(http.MethodGet, "/", nil)
		req.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if origin == "https://app.example" {
			if w.Header().Get("Access-Control-Allow-Origin") != origin || w.Header().Get("Access-Control-Allow-Credentials") != "true" {
				t.Fatalf("allowed origin headers: %+v", w.Header())
			}
		} else if w.Header().Get("Access-Control-Allow-Origin") != "" || w.Header().Get("Access-Control-Allow-Credentials") != "" {
			t.Fatalf("untrusted origin headers: %+v", w.Header())
		}
		if w.Header().Get("Vary") != "Origin" {
			t.Fatal("missing cache variance")
		}
	}
}
