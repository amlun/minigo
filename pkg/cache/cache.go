// Package cache provides optional byte caches and bounded cache-aside loading.
// Neither cache owns goroutines or application resources. Redis clients are
// created and closed by the application.
package cache

import (
	"context"
	"errors"
	"time"
)

var (
	ErrMiss          = errors.New("cache: key not found")
	ErrInvalidTTL    = errors.New("cache: TTL must be positive")
	ErrInvalidKey    = errors.New("cache: key must contain 1 to 1024 bytes")
	ErrValueTooLarge = errors.New("cache: value exceeds configured limit")
	ErrBusy          = errors.New("cache: loader capacity reached")
)

const (
	MaxKeyBytes          = 1024
	DefaultMaxValueBytes = 1 << 20
)

// Cache stores opaque bytes. A successful Get returns an independently owned
// copy, and Set does not retain the caller's buffer. Set requires a positive TTL;
// zero never means an immortal item. Delete is idempotent.
type Cache interface {
	Get(ctx context.Context, key string) ([]byte, error)
	Set(ctx context.Context, key string, value []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
}

func validateKey(key string) error {
	if len(key) == 0 || len(key) > MaxKeyBytes {
		return ErrInvalidKey
	}
	return nil
}

func validateWrite(key string, value []byte, ttl time.Duration, maxValueBytes int) error {
	if err := validateKey(key); err != nil {
		return err
	}
	if ttl <= 0 {
		return ErrInvalidTTL
	}
	if len(value) > maxValueBytes {
		return ErrValueTooLarge
	}
	return nil
}
