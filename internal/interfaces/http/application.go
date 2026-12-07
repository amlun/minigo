package http

import (
	"context"
	"errors"
	"fmt"

	appsvc "minigo/internal/application/service"
	domainstorage "minigo/internal/domain/storage"
	"minigo/internal/infrastructure/config"
	infrarepo "minigo/internal/infrastructure/repository"
	"minigo/internal/infrastructure/session"
	localstorage "minigo/internal/infrastructure/storage"
	"minigo/pkg/cache"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/v9"
	"github.com/uptrace/bun"
)

// Application owns optional resources. Close it after HTTP requests have drained.
// Derived services can receive Cache through their constructors; nil means the
// cache is disabled, so the template does not cache authentication or user data.
type Application struct {
	Router     *gin.Engine
	Cache      cache.Cache
	closeFuncs []func() error
}

func (a *Application) Close() error {
	var errs []error
	for i := len(a.closeFuncs) - 1; i >= 0; i-- {
		errs = append(errs, a.closeFuncs[i]())
	}
	a.closeFuncs = nil
	return errors.Join(errs...)
}

func NewApplication(ctx context.Context, db *bun.DB) (_ *Application, err error) {
	a := &Application{}
	defer func() {
		if err != nil {
			_ = a.Close()
		}
	}()
	var options RouterOptions
	var client *redis.Client
	if config.GetString("CACHE_DRIVER") == "redis" || (config.GetBool("SESSION_ENABLED") && config.GetString("SESSION_STORE") == "redis") {
		opts, parseErr := redis.ParseURL(config.GetString("REDIS_URL"))
		if parseErr != nil {
			return nil, errors.New("invalid REDIS_URL")
		}
		timeout := config.GetDuration("REDIS_TIMEOUT")
		opts.ContextTimeoutEnabled = true
		opts.DialTimeout, opts.ReadTimeout, opts.WriteTimeout, opts.PoolTimeout = timeout, timeout, timeout, timeout
		opts.MaxRetries = -1
		client = redis.NewClient(opts)
		a.closeFuncs = append(a.closeFuncs, client.Close)
		pingCtx, cancel := context.WithTimeout(ctx, timeout)
		pingErr := client.Ping(pingCtx).Err()
		cancel()
		if pingErr != nil {
			return nil, errors.New("Redis connection failed; check REDIS_URL and Redis availability")
		}
		options.Redis = client
	}
	switch config.GetString("CACHE_DRIVER") {
	case "none", "":
	case "memory":
		a.Cache, err = cache.NewMemory(cache.MemoryOptions{MaxEntries: config.GetInt("CACHE_MEMORY_ENTRIES"), MaxBytes: config.GetInt64("CACHE_MEMORY_BYTES")})
	case "redis":
		a.Cache, err = cache.NewRedis(client, cache.RedisOptions{Prefix: config.GetString("REDIS_PREFIX") + "cache:", Timeout: config.GetDuration("REDIS_TIMEOUT")})
	default:
		err = errors.New("unsupported CACHE_DRIVER")
	}
	if err != nil {
		return nil, fmt.Errorf("initialize cache: %w", err)
	}
	if config.GetBool("FILES_ENABLED") {
		local, storageErr := localstorage.NewLocal(config.GetString("FILES_LOCAL_DIR"), config.GetInt64("FILES_MAX_BYTES"), config.GetStringList("FILES_ALLOWED_TYPES"))
		if storageErr != nil {
			return nil, errors.New("initialize file storage failed; check FILES_LOCAL_DIR and file storage settings")
		}
		options.Files = local
		a.closeFuncs = append(a.closeFuncs, local.Close)
	}
	if config.GetBool("SESSION_ENABLED") {
		var store session.Store
		switch config.GetString("SESSION_STORE") {
		case "memory":
			store = session.NewMemoryStore(config.GetInt("SESSION_MEMORY_CAPACITY"))
		case "redis":
			store = session.NewRedisStore(client, config.GetString("REDIS_PREFIX")+"sessions:")
		default:
			return nil, errors.New("unsupported SESSION_STORE")
		}
		options.Sessions, err = appsvc.NewSessionService(infrarepo.NewBunUserRepository(db), store, appsvc.SessionOptions{
			AccessTTL: config.GetDuration("SESSION_ACCESS_TTL"), RefreshTTL: config.GetDuration("SESSION_REFRESH_TTL"),
		})
		if err != nil {
			return nil, fmt.Errorf("initialize sessions: %w", err)
		}
	}
	a.Router = BuildRouterWithOptions(db, options)
	return a, nil
}

// RouterOptions permits applications and tests to replace infrastructure without
// opening sockets or filesystem directories while constructing their router.
type RouterOptions struct {
	Files    domainstorage.Store
	Sessions *appsvc.SessionService
	Redis    interface {
		Ping(context.Context) *redis.StatusCmd
	}
}
