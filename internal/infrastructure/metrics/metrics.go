package metrics

import (
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"minigo/internal/interfaces/response"
)

// Metrics owns a registry per application. Dynamic URLs and user data never
// become labels, and constructing multiple routers does not register globally.
type Metrics struct {
	registry *prometheus.Registry
	requests *prometheus.CounterVec
	latency  *prometheus.HistogramVec
	limited  *prometheus.CounterVec
}

func New(db *sql.DB) *Metrics {
	m := &Metrics{
		registry: prometheus.NewRegistry(),
		requests: prometheus.NewCounterVec(prometheus.CounterOpts{Name: "minigo_http_requests_total", Help: "HTTP requests by route, method and status."}, []string{"route", "method", "status"}),
		latency:  prometheus.NewHistogramVec(prometheus.HistogramOpts{Name: "minigo_http_request_duration_seconds", Help: "HTTP request latency in seconds.", Buckets: prometheus.DefBuckets}, []string{"route", "method"}),
		limited:  prometheus.NewCounterVec(prometheus.CounterOpts{Name: "minigo_http_rate_limited_total", Help: "Requests rejected with HTTP 429."}, []string{"route"}),
	}
	m.registry.MustRegister(m.requests, m.latency, m.limited, collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if db != nil {
		m.registry.MustRegister(collectors.NewDBStatsCollector(db, "primary"))
	}
	return m
}

func (m *Metrics) Middleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c.FullPath() == "/metrics" {
			c.Next()
			return
		}
		start := time.Now()
		c.Next()
		path := c.FullPath()
		if path == "" {
			path = "unmatched"
		}
		method := c.Request.Method
		switch method {
		case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS", "CONNECT", "TRACE":
		default:
			method = "OTHER"
		}
		m.requests.WithLabelValues(path, method, strconv.Itoa(c.Writer.Status())).Inc()
		m.latency.WithLabelValues(path, method).Observe(time.Since(start).Seconds())
		if c.Writer.Status() == http.StatusTooManyRequests {
			m.limited.WithLabelValues(path).Inc()
		}
	}
}

// Handler optionally requires a separate scrape token. It does not reuse user
// JWTs, so monitoring can operate independently of application sessions.
func (m *Metrics) Handler(token string) gin.HandlerFunc {
	handler := promhttp.HandlerFor(m.registry, promhttp.HandlerOpts{Timeout: 5 * time.Second})
	want := sha256.Sum256([]byte("Bearer " + token))
	return func(c *gin.Context) {
		if token != "" {
			got := sha256.Sum256([]byte(c.GetHeader("Authorization")))
			if len(c.Request.Header.Values("Authorization")) != 1 || subtle.ConstantTimeCompare(got[:], want[:]) != 1 {
				c.Header("WWW-Authenticate", "Bearer")
				response.Error(c, http.StatusUnauthorized, "指标访问令牌无效")
				return
			}
		}
		c.Header("Cache-Control", "no-store")
		handler.ServeHTTP(c.Writer, c.Request)
	}
}
