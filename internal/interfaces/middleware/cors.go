package middleware

import (
	"net/http"

	"github.com/gin-gonic/gin"
)

// CORSMiddleware permits local frontends while developing.
// Production callers should pass their origin list to CORSMiddlewareWithConfig.
func CORSMiddleware() gin.HandlerFunc {
	origins := []string{}
	if gin.Mode() == gin.DebugMode {
		origins = []string{"*"}
	}
	return CORSMiddlewareWithConfig(origins, true)
}

// CORSMiddlewareWithConfig builds its origin lookup once, outside the request path.
// An explicit * reflects the origin when credentials are enabled.
func CORSMiddlewareWithConfig(allowedOrigins []string, allowCredentials bool) gin.HandlerFunc {
	origins := make(map[string]struct{}, len(allowedOrigins))
	for _, origin := range allowedOrigins {
		origins[origin] = struct{}{}
	}
	_, wildcard := origins["*"]
	return func(c *gin.Context) {
		c.Writer.Header().Add("Vary", "Origin")
		origin := c.GetHeader("Origin")
		_, allowed := origins[origin]
		if origin != "" && (allowed || wildcard) {
			c.Header("Access-Control-Allow-Origin", origin)
			c.Header("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS, PATCH")
			c.Header("Access-Control-Allow-Headers", "Origin, Content-Type, Accept, Authorization, Cache-Control, X-Requested-With, X-Request-ID, X-API-Key, X-Shop-Domain, X-CSRF-Token")
			c.Header("Access-Control-Expose-Headers", "X-Request-ID, Retry-After")
			c.Header("Access-Control-Max-Age", "86400")
			if allowCredentials {
				c.Header("Access-Control-Allow-Credentials", "true")
			}
		}
		if c.Request.Method == http.MethodOptions && c.GetHeader("Access-Control-Request-Method") != "" {
			c.Writer.Header().Add("Vary", "Access-Control-Request-Method")
			c.Writer.Header().Add("Vary", "Access-Control-Request-Headers")
			c.AbortWithStatus(http.StatusNoContent)
			return
		}
		c.Next()
	}
}
