package metrics

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func TestMetricsBoundLabelsAndScrapeAuthentication(t *testing.T) {
	gin.SetMode(gin.TestMode)
	m := New(nil)
	r := gin.New()
	r.Use(m.Middleware())
	r.GET("/items/:id", func(c *gin.Context) { c.Status(429) })
	r.GET("/metrics", m.Handler("scrape-secret"))
	for _, path := range []string{"/items/private-id", "/arbitrary-private-url"} {
		r.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("GET", path, nil))
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	if w.Code != 401 {
		t.Fatalf("unauthorized scrape: %d", w.Code)
	}
	w = httptest.NewRecorder()
	req := httptest.NewRequest("GET", "/metrics", nil)
	req.Header.Set("Authorization", "Bearer scrape-secret")
	r.ServeHTTP(w, req)
	body := w.Body.String()
	if w.Code != 200 || !strings.Contains(body, `route="/items/:id"`) || !strings.Contains(body, `route="unmatched"`) || !strings.Contains(body, "minigo_http_rate_limited_total") {
		t.Fatalf("scrape failed: %d %s", w.Code, body)
	}
	for _, private := range []string{"private-id", "arbitrary-private-url", `route="/metrics"`, "scrape-secret"} {
		if strings.Contains(body, private) {
			t.Fatalf("unexpected metric label: %s", private)
		}
	}
}
