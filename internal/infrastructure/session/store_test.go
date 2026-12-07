package session

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
)

func TestStoresAtomicRotationReplayAndExpiration(t *testing.T) {
	for _, kind := range []string{"memory", "redis"} {
		t.Run(kind, func(t *testing.T) {
			var store Store
			if kind == "memory" {
				store = NewMemoryStore(2)
			} else {
				srv := miniredis.RunT(t)
				client := redis.NewClient(&redis.Options{Addr: srv.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
				t.Cleanup(func() { _ = client.Close() })
				store = NewRedisStore(client, "test:sessions:")
			}
			ctx := context.Background()
			s := Session{ID: strings.Repeat("a", 64), UserID: 9223372036854770000, Role: "editor", FamilyHash: "family", RefreshHash: "initial", PasswordVersion: "digest", ExpiresAt: time.Now().Add(time.Hour).UTC()}
			if err := store.Create(ctx, s); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Rotate(ctx, s.ID, "wrong-family", "initial", "next", time.Now()); !errors.Is(err, ErrInvalid) {
				t.Fatal(err)
			}
			if _, err := store.Get(ctx, s.ID); err != nil {
				t.Fatal("wrong family revoked session")
			}
			got, err := store.Rotate(ctx, s.ID, "family", "initial", "next", time.Now())
			if err != nil || got.UserID != s.UserID || !got.ExpiresAt.Equal(s.ExpiresAt) {
				t.Fatalf("rotate: %+v %v", got, err)
			}
			if _, err := store.Rotate(ctx, s.ID, "family", "initial", "another", time.Now()); !errors.Is(err, ErrReplay) {
				t.Fatalf("replay: %v", err)
			}
			if _, err := store.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) {
				t.Fatalf("replay didn't revoke: %v", err)
			}
			if err := store.Create(ctx, s); err != nil {
				t.Fatal(err)
			}
			var success atomic.Int32
			var wg sync.WaitGroup
			for i := 0; i < 8; i++ {
				wg.Add(1)
				go func() {
					defer wg.Done()
					if _, err := store.Rotate(ctx, s.ID, "family", "initial", "next", time.Now()); err == nil {
						success.Add(1)
					}
				}()
			}
			wg.Wait()
			if success.Load() != 1 {
				t.Fatalf("successful concurrent rotates=%d", success.Load())
			}
			if _, err := store.Get(ctx, s.ID); !errors.Is(err, ErrNotFound) {
				t.Fatal("parallel replay did not revoke")
			}
			if err := store.Create(ctx, s); err != nil {
				t.Fatal(err)
			}
			if _, err := store.Rotate(ctx, s.ID, "family", "initial", "next", s.ExpiresAt); !errors.Is(err, ErrNotFound) {
				t.Fatalf("expiry: %v", err)
			}
			if err := store.Revoke(ctx, s.ID); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestMemoryCapacityAndCanceledOperations(t *testing.T) {
	store := NewMemoryStore(1)
	ctx := context.Background()
	s := Session{ID: "a", UserID: 1, FamilyHash: "f", RefreshHash: "r", ExpiresAt: time.Now().Add(time.Hour)}
	if err := store.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	s.ID = "b"
	if err := store.Create(ctx, s); !errors.Is(err, ErrCapacity) {
		t.Fatal(err)
	}
	if err := store.Revoke(ctx, "a"); err != nil {
		t.Fatal(err)
	}
	if err := store.Create(ctx, s); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Get(ctx, "b"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func eachSessionStore(t *testing.T, test func(*testing.T, Store)) {
	t.Helper()
	for _, kind := range []string{"memory", "redis"} {
		t.Run(kind, func(t *testing.T) {
			if kind == "memory" {
				test(t, NewMemoryStore(16))
				return
			}
			srv := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: srv.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
			t.Cleanup(func() { _ = client.Close() })
			test(t, NewRedisStore(client, "test:sessions:"))
		})
	}
}

func testSessionRecord() Session {
	return Session{
		ID: strings.Repeat("a", 64), UserID: 9223372036854770000, Role: "editor",
		FamilyHash: "family", RefreshHash: "initial", PasswordVersion: "digest",
		ExpiresAt: time.Now().Add(time.Hour).UTC(),
	}
}

func TestStoresDuplicateInvalidRotationAndIdempotentRevoke(t *testing.T) {
	eachSessionStore(t, func(t *testing.T, store Store) {
		ctx := context.Background()
		original := testSessionRecord()
		if err := store.Create(ctx, original); err != nil {
			t.Fatal(err)
		}
		replacement := original
		replacement.UserID = 1
		if err := store.Create(ctx, replacement); !errors.Is(err, ErrExists) {
			t.Fatalf("duplicate create: %v", err)
		}
		for _, next := range []string{"", original.RefreshHash} {
			if _, err := store.Rotate(ctx, original.ID, original.FamilyHash, original.RefreshHash, next, time.Now()); !errors.Is(err, ErrInvalid) {
				t.Fatalf("invalid next hash %q: %v", next, err)
			}
		}
		got, err := store.Get(ctx, original.ID)
		if err != nil || got.UserID != original.UserID || got.RefreshHash != original.RefreshHash || !got.ExpiresAt.Equal(original.ExpiresAt) {
			t.Fatalf("invalid requests changed session: %+v %v", got, err)
		}
		for i := 0; i < 2; i++ {
			if err := store.Revoke(ctx, original.ID); err != nil {
				t.Fatalf("revoke #%d: %v", i, err)
			}
		}
		if _, err := store.Get(ctx, original.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("revoked session returned: %v", err)
		}
		if _, err := store.Rotate(ctx, original.ID, original.FamilyHash, original.RefreshHash, "next", time.Now()); !errors.Is(err, ErrNotFound) {
			t.Fatalf("revoked session rotated: %v", err)
		}
	})
}

func TestStoresCanceledOperationsDoNotMutateSessions(t *testing.T) {
	eachSessionStore(t, func(t *testing.T, store Store) {
		ctx := context.Background()
		original := testSessionRecord()
		if err := store.Create(ctx, original); err != nil {
			t.Fatal(err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		another := original
		another.ID = strings.Repeat("b", 64)
		if err := store.Create(canceled, another); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled create: %v", err)
		}
		if _, err := store.Get(canceled, original.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled get: %v", err)
		}
		if _, err := store.Rotate(canceled, original.ID, original.FamilyHash, original.RefreshHash, "next", time.Now()); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled rotate: %v", err)
		}
		if err := store.Revoke(canceled, original.ID); !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled revoke: %v", err)
		}
		got, err := store.Get(ctx, original.ID)
		if err != nil || got.RefreshHash != original.RefreshHash {
			t.Fatalf("canceled operation mutated existing session: %+v %v", got, err)
		}
		if _, err := store.Get(ctx, another.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("canceled create persisted: %v", err)
		}
	})
}

func TestRedisRotationPreservesAbsoluteKeyExpiry(t *testing.T) {
	srv := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: srv.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
	t.Cleanup(func() { _ = client.Close() })
	store := NewRedisStore(client, "test:sessions:")
	ctx := context.Background()
	value := testSessionRecord()
	now := value.ExpiresAt.Add(-time.Hour)
	srv.SetTime(now)
	if err := store.Create(ctx, value); err != nil {
		t.Fatal(err)
	}
	key := "test:sessions:" + value.ID
	originalTTL := srv.TTL(key)
	srv.FastForward(10 * time.Minute)
	srv.SetTime(now.Add(10 * time.Minute))
	if _, err := store.Rotate(ctx, value.ID, value.FamilyHash, value.RefreshHash, "next", now.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if ttl := srv.TTL(key); ttl <= 0 || ttl > originalTTL-10*time.Minute {
		t.Fatalf("rotation extended Redis expiry: original=%s now=%s", originalTTL, ttl)
	}
	srv.FastForward(time.Hour)
	if _, err := store.Get(ctx, value.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Redis expiry did not remove session: %v", err)
	}
}

func TestRedisMissingOrClosedClientReturnsErrors(t *testing.T) {
	ctx := context.Background()
	value := testSessionRecord()
	srv := miniredis.RunT(t)
	closed := redis.NewClient(&redis.Options{Addr: srv.Addr(), ContextTimeoutEnabled: true, MaxRetries: -1})
	if err := closed.Close(); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name  string
		store *RedisStore
	}{
		{name: "nil store"},
		{name: "missing client", store: NewRedisStore(nil, "test:sessions:")},
		{name: "typed nil client", store: NewRedisStore((*redis.Client)(nil), "test:sessions:")},
		{name: "closed client", store: NewRedisStore(closed, "test:sessions:")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.store.Create(ctx, value); err == nil {
				t.Fatal("create succeeded without Redis")
			}
			if _, err := tt.store.Get(ctx, value.ID); err == nil || errors.Is(err, ErrNotFound) {
				t.Fatalf("get hid Redis failure: %v", err)
			}
			if _, err := tt.store.Rotate(ctx, value.ID, value.FamilyHash, value.RefreshHash, "next", time.Now()); err == nil || errors.Is(err, ErrNotFound) {
				t.Fatalf("rotate hid Redis failure: %v", err)
			}
			if err := tt.store.Revoke(ctx, value.ID); err == nil {
				t.Fatal("revoke succeeded without Redis")
			}
		})
	}
}
