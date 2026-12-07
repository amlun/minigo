package http

import (
	"context"
	"net/http"

	appsvc "minigo/internal/application/service"
	configx "minigo/internal/infrastructure/config"
	metricsx "minigo/internal/infrastructure/metrics"
	infrarepo "minigo/internal/infrastructure/repository"
	"minigo/internal/infrastructure/tx"
	"minigo/internal/interfaces/http/apidocs"
	"minigo/internal/interfaces/http/handlers"
	"minigo/internal/interfaces/middleware"
	"minigo/internal/interfaces/response"

	"github.com/gin-gonic/gin"
	"github.com/uptrace/bun"
)

// BuildRouter wires the API and common request handling.
func BuildRouter(db *bun.DB) *gin.Engine {
	return BuildRouterWithOptions(db, RouterOptions{})
}

// BuildRouterWithOptions wires injected optional services. The executable uses
// NewApplication to construct and close these resources.
func BuildRouterWithOptions(db *bun.DB, options RouterOptions) *gin.Engine {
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
	var metrics *metricsx.Metrics
	if configx.GetBool("METRICS_ENABLED") {
		if db != nil {
			metrics = metricsx.New(db.DB)
		} else {
			metrics = metricsx.New(nil)
		}
		engine.Use(metrics.Middleware())
	}
	engine.Use(middleware.RequestLoggerMiddleware())
	engine.Use(middleware.ErrorHandlerMiddleware())
	engine.Use(middleware.CORSMiddlewareWithConfig(origins, true))
	engine.Use(middleware.BodyLimitMiddleware(configx.GetMaxBodyBytes()))
	if metrics != nil {
		engine.GET("/metrics", metrics.Handler(configx.GetString("METRICS_TOKEN")))
	}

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
		if options.Redis != nil && options.Redis.Ping(ctx).Err() != nil {
			response.Error(c, http.StatusServiceUnavailable, "Redis 暂不可用")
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
	authenticate := middleware.AuthMiddleware()
	if options.Sessions != nil {
		sessions := handlers.NewSessionHandler(options.Sessions)
		engine.POST("/api/auth/login", loginLimit, sessions.Login)
		engine.POST("/api/auth/refresh", loginLimit, sessions.Refresh)
		authenticate = middleware.SessionAuthMiddleware(options.Sessions)
		engine.POST("/api/auth/logout", authenticate, sessions.Logout)
	} else {
		engine.POST("/api/auth/login", loginLimit, authHandler.Login)
	}
	api := engine.Group("/api")
	protected := api.Group("/auth", authenticate)
	protected.GET("/me", authHandler.GetMe)
	protected.PUT("/profile", authHandler.UpdateProfile)
	protected.PUT("/password", authHandler.ChangePassword)
	if configx.GetBool("EXAMPLE_NOTES_ENABLED") {
		notes := handlers.NewNoteHandler(appsvc.NewNoteService(infrarepo.NewBunNoteRepository(db), txManager))
		notes.Register(api, authenticate)
	}
	if options.Files != nil {
		files := handlers.NewFileHandler(options.Files, configx.GetInt64("FILES_MAX_BYTES"))
		group := api.Group("/files", authenticate)
		group.POST("", files.Upload)
		group.GET("/:key", files.Download)
		group.DELETE("/:key", files.Delete)
	}
	if configx.GetBool("DOCS_ENABLED") {
		apidocs.Register(engine, apidocs.Features{
			Notes: configx.GetBool("EXAMPLE_NOTES_ENABLED"), Files: options.Files != nil,
			Sessions: options.Sessions != nil, Metrics: metrics != nil,
		})
	}
	return engine
}
