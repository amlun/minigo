package http

import (
	"context"
	"net/http"

	appsvc "minigo/internal/application/service"
	configx "minigo/internal/infrastructure/config"
	infrarepo "minigo/internal/infrastructure/repository"
	"minigo/internal/infrastructure/tx"
	"minigo/internal/interfaces/http/handlers"
	"minigo/internal/interfaces/middleware"
	"minigo/internal/interfaces/response"

	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"
)

// BuildRouter wires the API and common request handling.
func BuildRouter(db *bun.DB) *gin.Engine {
	if configx.IsDevEnv() {
		gin.SetMode(gin.DebugMode)
	} else {
		gin.SetMode(gin.ReleaseMode)
	}
	engine := gin.New()
	// Ignore forwarded client addresses unless the operator trusts the proxy.
	if err := engine.SetTrustedProxies(configx.GetTrustedProxies()); err != nil {
		panic("invalid TRUSTED_PROXIES configuration")
	}
	origins := configx.GetCORSAllowedOrigins()
	if configx.IsDevEnv() && len(origins) == 0 {
		origins = []string{"*"}
	}
	engine.Use(middleware.RequestIDMiddleware())
	engine.Use(middleware.RequestLoggerMiddleware())
	engine.Use(middleware.ErrorHandlerMiddleware())
	engine.Use(middleware.CORSMiddlewareWithConfig(origins, true))
	engine.Use(middleware.BodyLimitMiddleware(configx.GetMaxBodyBytes()))

	userRepo := infrarepo.NewBunUserRepository(db)
	txManager := tx.NewManager(db)
	authHandler := handlers.NewAuthHandler(appsvc.NewAuthService(userRepo), appsvc.NewUserService(userRepo, txManager))

	// Liveness is independent of the DB so an outage does not trigger restart loops.
	engine.GET("/api/health", func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"status": "ok"}) })
	engine.GET("/api/ready", func(c *gin.Context) {
		ctx, cancel := context.WithTimeout(c.Request.Context(), configx.GetDuration("DB_HEALTH_TIMEOUT"))
		defer cancel()
		if db == nil || db.PingContext(ctx) != nil {
			response.Error(c, http.StatusServiceUnavailable, "数据库暂不可用")
			return
		}
		c.JSON(http.StatusOK, gin.H{"status": "ready"})
	})
	engine.NoRoute(func(c *gin.Context) { response.Error(c, http.StatusNotFound, "接口不存在") })
	engine.HandleMethodNotAllowed = true
	engine.NoMethod(func(c *gin.Context) { response.Error(c, http.StatusMethodNotAllowed, "请求方法不支持") })

	loginLimit := middleware.CustomRateLimitMiddleware(
		configx.GetLoginRateLimitCapacity(), configx.GetDuration("LOGIN_RATE_LIMIT_INTERVAL"),
		func(c *gin.Context) string { return c.ClientIP() },
	)
	engine.POST("/api/auth/login", loginLimit, authHandler.Login)
	return engine
}
