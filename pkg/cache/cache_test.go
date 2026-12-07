package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestMemoryTTLBoundsLRUAndCopies(t *testing.T) {
	m, err := NewMemory(MemoryOptions{MaxEntries: 2, MaxBytes: 16, MaxValueBytes: 8})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	now := time.Now()
	m.now = func() time.Time { return now }
	value := []byte("one")
	if err := m.Set(ctx, "a", value, time.Second); err != nil {
		t.Fatal(err)
	}
	value[0] = 'x'
	got, _ := m.Get(ctx, "a")
	if string(got) != "one" {
		t.Fatal("set did not copy")
	}
	got[0] = 'x'
	got, _ = m.Get(ctx, "a")
	if string(got) != "one" {
		t.Fatal("get did not copy")
	}
	_ = m.Set(ctx, "b", []byte("two"), time.Hour)
	_, _ = m.Get(ctx, "a")
	_ = m.Set(ctx, "c", []byte("three"), time.Hour)
	if _, err := m.Get(ctx, "b"); !errors.Is(err, ErrMiss) {
		t.Fatalf("LRU: %v", err)
	}
	now = now.Add(time.Second)
	if _, err := m.Get(ctx, "a"); !errors.Is(err, ErrMiss) {
		t.Fatalf("TTL: %v", err)
	}
	if err := m.Set(ctx, "x", nil, 0); !errors.Is(err, ErrInvalidTTL) {
		t.Fatal(err)
	}
	if err := m.Set(ctx, "x", make([]byte, 9), time.Second); !errors.Is(err, ErrValueTooLarge) {
		t.Fatal(err)
	}
	if m.bytes > 16 || len(m.entries) > 2 {
		t.Fatal("cache exceeded bounds")
	}
	ctx, cancel := context.WithCancel(ctx)
	cancel()
	if value, err := m.Get(ctx, "c"); value != nil || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v %v", value, err)
	}
}

func TestLoaderSharesLoadAndCallerCancellation(t *testing.T) {
	m, _ := NewMemory(MemoryOptions{})
	loader, _ := NewLoader(m, LoaderOptions{Timeout: time.Second})
	var calls atomic.Int32
	started, release := make(chan struct{}), make(chan struct{})
	load := func(ctx context.Context) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-release:
			return []byte("value"), nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	first := make(chan error, 1)
	go func() { _, err := loader.Get(ctx, "a", time.Minute, load); first <- err }()
	<-started
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := loader.Get(context.Background(), "a", time.Minute, load)
			if err != nil || string(got) != "value" {
				t.Errorf("Get: %s %v", got, err)
			}
		}()
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	close(release)
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("loads=%d", calls.Load())
	}
	got, _ := loader.Get(context.Background(), "a", time.Minute, load)
	got[0] = 'x'
	got, _ = loader.Get(context.Background(), "a", time.Minute, load)
	if string(got) != "value" {
		t.Fatal("shared value mutated")
	}
}

func TestLoaderDeadlineBoundsIgnoringCallbackAndDoesNotCacheErrors(t *testing.T) {
	m, _ := NewMemory(MemoryOptions{})
	loader, _ := NewLoader(m, LoaderOptions{Timeout: 20 * time.Millisecond, MaxConcurrentLoads: 1})
	release := make(chan struct{})
	defer close(release)
	_, err := loader.Get(context.Background(), "stuck", time.Minute, func(context.Context) ([]byte, error) { <-release; return []byte("late"), nil })
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("deadline: %v", err)
	}
	if _, err := loader.Get(context.Background(), "other", time.Minute, func(context.Context) ([]byte, error) { return nil, nil }); !errors.Is(err, ErrBusy) {
		t.Fatalf("capacity: %v", err)
	}
	second, _ := NewLoader(m, LoaderOptions{})
	sourceErr := errors.New("source failed")
	for i := 0; i < 2; i++ {
		_, err := second.Get(context.Background(), "failure", time.Second, func(context.Context) ([]byte, error) { return nil, sourceErr })
		if !errors.Is(err, sourceErr) {
			t.Fatal(err)
		}
	}
	if _, err := m.Get(context.Background(), "failure"); !errors.Is(err, ErrMiss) {
		t.Fatal("error cached")
	}
}
