package cache

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

// LoaderOptions bounds shared work. Zero fields use defaults; negatives are
// invalid. Timeout includes the second cache read, source load, and cache write.
type LoaderOptions struct {
	Timeout            time.Duration
	MaxConcurrentLoads int
	MaxWaitersPerKey   int
	MaxValueBytes      int
}

type loadFlight struct {
	done    chan struct{}
	ctx     context.Context
	value   []byte
	err     error
	waiters int
}

// Loader combines cache-aside with singleflight. One shared source load has its
// own deadline: canceling a caller stops that caller's wait, not other callers.
// Loads must honor their context; a blocked callback cannot be forcibly stopped
// by Go. The active-key limit bounds such work even for a faulty callback.
type Loader struct {
	cache   Cache
	options LoaderOptions
	group   singleflight.Group
	mu      sync.Mutex
	flights map[string]*loadFlight
}

func NewLoader(store Cache, options LoaderOptions) (*Loader, error) {
	if store == nil {
		return nil, errors.New("cache: loader requires a cache")
	}
	if options.Timeout < 0 || options.MaxConcurrentLoads < 0 || options.MaxWaitersPerKey < 0 || options.MaxValueBytes < 0 {
		return nil, errors.New("cache: loader limits must not be negative")
	}
	if options.Timeout == 0 {
		options.Timeout = 5 * time.Second
	}
	if options.MaxConcurrentLoads == 0 {
		options.MaxConcurrentLoads = 128
	}
	if options.MaxWaitersPerKey == 0 {
		options.MaxWaitersPerKey = 1024
	}
	if options.MaxValueBytes == 0 {
		options.MaxValueBytes = DefaultMaxValueBytes
	}
	return &Loader{cache: store, options: options, flights: make(map[string]*loadFlight)}, nil
}

// Get returns a hit or loads and caches a value. Only ErrMiss triggers source
// loading; other cache errors are returned. Errors are never cached. Concurrent
// requests for the same key use the first caller's load function, TTL and context
// values, so keys must fully identify the value (including tenant and version).
func (l *Loader) Get(ctx context.Context, key string, ttl time.Duration, load func(context.Context) ([]byte, error)) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := validateKey(key); err != nil {
		return nil, err
	}
	if ttl <= 0 {
		return nil, ErrInvalidTTL
	}
	if load == nil {
		return nil, errors.New("cache: load function is required")
	}
	value, err := l.cache.Get(ctx, key)
	if ctxErr := ctx.Err(); ctxErr != nil {
		return nil, ctxErr
	}
	if err == nil {
		if len(value) > l.options.MaxValueBytes {
			return nil, ErrValueTooLarge
		}
		return bytes.Clone(value), nil
	}
	if !errors.Is(err, ErrMiss) {
		return nil, err
	}

	l.mu.Lock()
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return nil, err
	}
	flight := l.flights[key]
	if flight == nil {
		if len(l.flights) >= l.options.MaxConcurrentLoads {
			l.mu.Unlock()
			return nil, ErrBusy
		}
		key = strings.Clone(key)
		loadCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), l.options.Timeout)
		flight = &loadFlight{done: make(chan struct{}), ctx: loadCtx}
		l.flights[key] = flight
		// Only one DoChan registration per active key is retained. Repeatedly
		// canceled waiters cannot accumulate result channels inside singleflight.
		result := l.group.DoChan(key, func() (interface{}, error) {
			value, err := l.cache.Get(loadCtx, key)
			if ctxErr := loadCtx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if err == nil {
				if len(value) > l.options.MaxValueBytes {
					return nil, ErrValueTooLarge
				}
				return bytes.Clone(value), nil
			} else if !errors.Is(err, ErrMiss) {
				return nil, err
			}
			value, err = load(loadCtx)
			if ctxErr := loadCtx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			if err != nil {
				return nil, err
			}
			if len(value) > l.options.MaxValueBytes {
				return nil, ErrValueTooLarge
			}
			value = bytes.Clone(value)
			if err := l.cache.Set(loadCtx, key, value, ttl); err != nil {
				return nil, err
			}
			if err := loadCtx.Err(); err != nil {
				return nil, err
			}
			return value, nil
		})
		go l.finish(key, flight, result, cancel)
	}
	if flight.waiters >= l.options.MaxWaitersPerKey {
		l.mu.Unlock()
		return nil, ErrBusy
	}
	flight.waiters++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		flight.waiters--
		l.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-flight.ctx.Done():
		// Successful completion also cancels the shared context. Prefer its
		// published result when both signals become ready at the same instant.
		select {
		case <-flight.done:
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			return bytes.Clone(flight.value), flight.err
		default:
			return nil, flight.ctx.Err()
		}
	case <-flight.done:
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return bytes.Clone(flight.value), flight.err
	}
}

func (l *Loader) finish(key string, flight *loadFlight, result <-chan singleflight.Result, cancel context.CancelFunc) {
	defer cancel()
	loaded := <-result
	l.mu.Lock()
	defer l.mu.Unlock()
	flight.err = loaded.Err
	if loaded.Err == nil {
		flight.value = loaded.Val.([]byte)
	}
	delete(l.flights, key)
	close(flight.done)
}
