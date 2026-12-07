package cache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestRedisTTLNamespaceAndBoundedValues(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	store, err := NewRedis(client, RedisOptions{Prefix: "test:", MaxValueBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	if got := ttlMilliseconds(time.Duration(1<<63 - 1)); got != 9223372036855 {
		t.Fatalf("maximum duration overflowed: %d", got)
	}
	ctx := context.Background()
	for _, ttl := range []time.Duration{time.Nanosecond, 1500 * time.Microsecond} {
		if err := store.Set(ctx, "key", []byte("value"), ttl); err != nil {
			t.Fatal(err)
		}
		want := ttl / time.Millisecond
		if ttl%time.Millisecond != 0 {
			want++
		}
		if got := server.TTL("test:key"); got != time.Duration(want)*time.Millisecond && ttl < time.Hour {
			t.Fatalf("ttl %v => %v", ttl, got)
		}
		got, err := store.Get(ctx, "key")
		if err != nil || string(got) != "value" {
			t.Fatalf("get=%s,%v", got, err)
		}
	}
	if err := store.Set(ctx, "key", []byte("value"), time.Second); err != nil {
		t.Fatal(err)
	}
	server.FastForward(time.Second)
	if _, err := store.Get(ctx, "key"); !errors.Is(err, ErrMiss) {
		t.Fatalf("expired: %v", err)
	}
	if err := server.Set("test:external", "oversized"); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ctx, "external"); !errors.Is(err, ErrValueTooLarge) {
		t.Fatalf("external size: %v", err)
	}
	if err := store.Delete(ctx, "external"); err != nil {
		t.Fatal(err)
	}
	if server.Exists("test:external") {
		t.Fatal("delete failed")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Get(ctx, "key"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestRedisCopiesNamespacesAndInvalidWritesPreserveValues(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	first, err := NewRedis(client, RedisOptions{Prefix: "first:", MaxValueBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewRedis(client, RedisOptions{Prefix: "second:", MaxValueBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	value := []byte("value")
	if err := first.Set(ctx, "key", value, time.Minute); err != nil {
		t.Fatal(err)
	}
	value[0] = 'x'
	got, err := first.Get(ctx, "key")
	if err != nil || string(got) != "value" {
		t.Fatalf("Set retained caller buffer: %s %v", got, err)
	}
	got[0] = 'y'
	if got, err := first.Get(ctx, "key"); err != nil || string(got) != "value" {
		t.Fatalf("Get reused caller buffer: %s %v", got, err)
	}
	if _, err := second.Get(ctx, "key"); !errors.Is(err, ErrMiss) {
		t.Fatalf("namespace leaked: %v", err)
	}
	for _, ttl := range []time.Duration{0, -time.Second} {
		if err := first.Set(ctx, "key", []byte("new"), ttl); !errors.Is(err, ErrInvalidTTL) {
			t.Fatalf("invalid TTL: %v", err)
		}
	}
	if err := first.Set(ctx, "key", []byte("123456789"), time.Minute); !errors.Is(err, ErrValueTooLarge) {
		t.Fatalf("invalid value: %v", err)
	}
	if got, err := first.Get(ctx, "key"); err != nil || string(got) != "value" {
		t.Fatalf("invalid write changed prior value: %s %v", got, err)
	}
	for _, key := range []string{"", strings.Repeat("x", MaxKeyBytes+1)} {
		if _, err := first.Get(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid Get key: %v", err)
		}
		if err := first.Set(ctx, key, nil, time.Minute); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid Set key: %v", err)
		}
		if err := first.Delete(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("invalid Delete key: %v", err)
		}
	}
	if err := first.Set(ctx, "empty", nil, time.Minute); err != nil {
		t.Fatal(err)
	}
	if got, err := first.Get(ctx, "empty"); err != nil || len(got) != 0 {
		t.Fatalf("empty value confused with miss: %v %v", got, err)
	}
	for i := 0; i < 2; i++ {
		if err := first.Delete(ctx, "key"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.Get(ctx, "key"); !errors.Is(err, ErrMiss) {
		t.Fatalf("Delete retained value: %v", err)
	}
}

func TestRedisConcurrentRoundTrips(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	store, err := NewRedis(client, RedisOptions{Prefix: "concurrent:"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for i := 0; i < 12; i++ {
				key := fmt.Sprintf("%d:%d", worker, i)
				value := []byte(key)
				if err := store.Set(context.Background(), key, value, time.Minute); err != nil {
					t.Error(err)
					return
				}
				value[0] = 'x'
				got, err := store.Get(context.Background(), key)
				if err != nil || string(got) != key {
					t.Errorf("round trip: %q %v", got, err)
					return
				}
				got[0] = 'y'
				if err := store.Delete(context.Background(), key); err != nil {
					t.Error(err)
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	if keys := server.Keys(); len(keys) != 0 {
		t.Fatalf("concurrent deletes retained keys: %v", keys)
	}
}
