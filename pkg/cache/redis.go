package cache

import (
	"bytes"
	"context"
	"errors"
	"time"

	"github.com/redis/go-redis/v9"
)

// RedisOptions configures a namespace, operation deadline and value limit. The
// default timeout is 2s and value limit is 1 MiB. Prefix must be at most 1024
// bytes. The injected client must enable ContextTimeoutEnabled and have bounded
// dial, pool, read and write timeouts. The application owns its Close lifecycle.
type RedisOptions struct {
	Prefix        string
	Timeout       time.Duration
	MaxValueBytes int
}

type Redis struct {
	client  redis.UniversalClient
	options RedisOptions
}

var _ Cache = (*Redis)(nil)

// Read length and value atomically, so values written outside this adapter
// cannot force an unbounded payload read or race between STRLEN and GET.
var redisGetBounded = redis.NewScript(`
if redis.call('STRLEN', KEYS[1]) > tonumber(ARGV[1]) then return {2} end
local value = redis.call('GET', KEYS[1])
if value == false then return {0} end
return {1, value}
`)

func NewRedis(client redis.UniversalClient, options RedisOptions) (*Redis, error) {
	if client == nil {
		return nil, errors.New("cache: Redis client is required")
	}
	if options.Timeout < 0 || options.MaxValueBytes < 0 || len(options.Prefix) > MaxKeyBytes {
		return nil, errors.New("cache: invalid Redis options")
	}
	if options.Timeout == 0 {
		options.Timeout = 2 * time.Second
	}
	if options.MaxValueBytes == 0 {
		options.MaxValueBytes = DefaultMaxValueBytes
	}
	return &Redis{client: client, options: options}, nil
}

func (r *Redis) Get(ctx context.Context, key string) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateKey(key); err != nil {
		return nil, err
	}
	operationCtx, cancel := context.WithTimeout(ctx, r.options.Timeout)
	defer cancel()
	result, err := redisGetBounded.Run(operationCtx, r.client, []string{r.options.Prefix + key}, r.options.MaxValueBytes).Slice()
	if ctxErr := operationCtx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if errors.Is(err, redis.Nil) {
		return nil, ErrMiss
	}
	if err != nil {
		return nil, err
	}
	if len(result) == 0 {
		return nil, errors.New("cache: invalid Redis script result")
	}
	status, ok := result[0].(int64)
	if !ok {
		return nil, errors.New("cache: invalid Redis script status")
	}
	switch status {
	case 0:
		return nil, ErrMiss
	case 2:
		return nil, ErrValueTooLarge
	case 1:
		if len(result) != 2 {
			break
		}
		value, ok := result[1].(string)
		if !ok {
			break
		}
		return []byte(value), nil
	}
	return nil, errors.New("cache: invalid Redis script value")
}

func (r *Redis) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateWrite(key, value, ttl, r.options.MaxValueBytes); err != nil {
		return err
	}
	// Use raw PX milliseconds: rounding a duration up in nanoseconds would
	// overflow for values close to time.Duration's maximum.
	milliseconds := ttlMilliseconds(ttl)
	operationCtx, cancel := context.WithTimeout(ctx, r.options.Timeout)
	defer cancel()
	err := r.client.Do(operationCtx, "SET", r.options.Prefix+key, bytes.Clone(value), "PX", milliseconds).Err()
	if ctxErr := operationCtx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}

func ttlMilliseconds(ttl time.Duration) int64 {
	milliseconds := int64(ttl / time.Millisecond)
	if ttl%time.Millisecond != 0 {
		milliseconds++
	}
	return milliseconds
}

func (r *Redis) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := validateKey(key); err != nil {
		return err
	}
	operationCtx, cancel := context.WithTimeout(ctx, r.options.Timeout)
	defer cancel()
	err := r.client.Del(operationCtx, r.options.Prefix+key).Err()
	if ctxErr := operationCtx.Err(); ctxErr != nil {
		return ctxErr
	}
	return err
}
