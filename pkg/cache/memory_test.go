package cache

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMemoryReclaimsExpiredEntriesBeforeLiveLRU(t *testing.T) {
	for name, options := range map[string]MemoryOptions{
		"entry capacity": {MaxEntries: 2, MaxBytes: 100},
		"byte capacity":  {MaxEntries: 10, MaxBytes: 17},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := NewMemory(options)
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			now := time.Now()
			store.now = func() time.Time { return now }
			if err := store.Set(ctx, "live", []byte("1234"), time.Hour); err != nil {
				t.Fatal(err)
			}
			if err := store.Set(ctx, "stale", []byte("1234"), time.Second); err != nil {
				t.Fatal(err)
			}
			now = now.Add(time.Second)
			if err := store.Set(ctx, "new", []byte("1234"), time.Hour); err != nil {
				t.Fatal(err)
			}
			if value, err := store.Get(ctx, "live"); err != nil || string(value) != "1234" {
				t.Fatalf("live LRU evicted while expired MRU occupied capacity: %s %v", value, err)
			}
			if _, err := store.Get(ctx, "stale"); !errors.Is(err, ErrMiss) {
				t.Fatalf("expired value retained: %v", err)
			}
		})
	}
}

func TestMemoryByteBudgetReplacementAndValidationPreserveValues(t *testing.T) {
	store, err := NewMemory(MemoryOptions{MaxEntries: 5, MaxBytes: 8, MaxValueBytes: 6})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	store.now = func() time.Time { return now }
	if err := store.Set(ctx, "a", []byte("123456"), time.Second); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		value []byte
		ttl   time.Duration
		err   error
	}{
		{[]byte("toolong"), time.Hour, ErrValueTooLarge},
		{[]byte("x"), 0, ErrInvalidTTL},
		{[]byte("x"), -time.Second, ErrInvalidTTL},
	} {
		if err := store.Set(ctx, "a", test.value, test.ttl); !errors.Is(err, test.err) {
			t.Fatalf("invalid replacement: %v", err)
		}
		if got, err := store.Get(ctx, "a"); err != nil || string(got) != "123456" {
			t.Fatalf("invalid replacement modified the old value: %s %v", got, err)
		}
	}
	if err := store.Set(ctx, "key", []byte("123456"), time.Hour); !errors.Is(err, ErrValueTooLarge) {
		t.Fatalf("key bytes did not count toward capacity: %v", err)
	}
	if err := store.Set(ctx, "a", []byte("x"), time.Hour); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ctx, "b", []byte("12345"), time.Hour); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if got, err := store.Get(ctx, "a"); err != nil || string(got) != "x" {
		t.Fatalf("replacement did not refresh TTL/accounting: %s %v", got, err)
	}
	for i := 0; i < 2; i++ {
		if err := store.Delete(ctx, "a"); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := store.Get(ctx, "a"); !errors.Is(err, ErrMiss) {
		t.Fatalf("delete retained value: %v", err)
	}
	for _, key := range []string{"", strings.Repeat("x", MaxKeyBytes+1)} {
		if _, err := store.Get(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("get invalid key: %v", err)
		}
		if err := store.Set(ctx, key, nil, time.Second); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("set invalid key: %v", err)
		}
		if err := store.Delete(ctx, key); !errors.Is(err, ErrInvalidKey) {
			t.Fatalf("delete invalid key: %v", err)
		}
	}
}

func TestMemoryConcurrentMutationAndAccounting(t *testing.T) {
	store, err := NewMemory(MemoryOptions{MaxEntries: 8, MaxBytes: 80, MaxValueBytes: 16})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for worker := 0; worker < 16; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for iteration := 0; iteration < 100; iteration++ {
				key := fmt.Sprintf("%d:%d", worker%4, iteration%5)
				value := []byte("value")
				if err := store.Set(context.Background(), key, value, time.Hour); err != nil {
					t.Error(err)
					return
				}
				value[0] = 'x'
				got, err := store.Get(context.Background(), key)
				if err != nil && !errors.Is(err, ErrMiss) {
					t.Error(err)
					return
				}
				if err == nil {
					if string(got) != "value" {
						t.Errorf("caller mutated cached bytes: %q", got)
						return
					}
					got[0] = 'y'
				}
				if iteration%3 == 0 {
					if err := store.Delete(context.Background(), key); err != nil {
						t.Error(err)
						return
					}
				}
			}
		}(worker)
	}
	wg.Wait()
	store.mu.Lock()
	defer store.mu.Unlock()
	var retained int64
	for _, element := range store.entries {
		entry := element.Value.(*memoryEntry)
		retained += int64(len(entry.key) + len(entry.value))
	}
	if retained != store.bytes || retained > 80 || len(store.entries) > 8 || store.lru.Len() != len(store.entries) {
		t.Fatalf("capacity/accounting drift: bytes=%d calculated=%d entries=%d LRU=%d", store.bytes, retained, len(store.entries), store.lru.Len())
	}
}
