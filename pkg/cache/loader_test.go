package cache

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func waitForLoaderWaiters(t *testing.T, loader *Loader, key string, want int) {
	t.Helper()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(time.Millisecond)
	defer tick.Stop()
	for {
		loader.mu.Lock()
		flight := loader.flights[key]
		ready := flight != nil && flight.waiters == want
		loader.mu.Unlock()
		if ready {
			return
		}
		select {
		case <-deadline.C:
			t.Fatalf("key %q did not reach %d waiters", key, want)
		case <-tick.C:
		}
	}
}

func TestLoaderWaiterAndActiveKeyCapacityRecoverAfterCancellation(t *testing.T) {
	memory, err := NewMemory(MemoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	loader, err := NewLoader(memory, LoaderOptions{Timeout: 3 * time.Second, MaxConcurrentLoads: 1, MaxWaitersPerKey: 1})
	if err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	releaseLoad := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseLoad()
	var calls atomic.Int32
	load := func(ctx context.Context) ([]byte, error) {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-release:
			return []byte("value"), nil
		}
	}
	callerCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	first := make(chan error, 1)
	go func() { _, err := loader.Get(callerCtx, "same", time.Minute, load); first <- err }()
	<-started
	if _, err := loader.Get(context.Background(), "same", time.Minute, load); !errors.Is(err, ErrBusy) {
		t.Fatalf("waiter capacity: %v", err)
	}
	if _, err := loader.Get(context.Background(), "other", time.Minute, load); !errors.Is(err, ErrBusy) {
		t.Fatalf("active-key capacity: %v", err)
	}
	cancel()
	if err := <-first; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled caller: %v", err)
	}
	second := make(chan error, 1)
	go func() {
		value, err := loader.Get(context.Background(), "same", time.Minute, load)
		if err == nil && string(value) != "value" {
			err = errors.New("incorrect shared value")
		}
		second <- err
	}()
	waitForLoaderWaiters(t, loader, "same", 1)
	releaseLoad()
	if err := <-second; err != nil {
		t.Fatalf("cancellation did not release waiter capacity: %v", err)
	}
	if calls.Load() != 1 {
		t.Fatalf("caller cancellation restarted source: calls=%d", calls.Load())
	}
	value, err := loader.Get(context.Background(), "other", time.Minute, func(context.Context) ([]byte, error) { return []byte("new"), nil })
	if err != nil || string(value) != "new" {
		t.Fatalf("finished source retained active-key capacity: %s %v", value, err)
	}
}

func TestLoaderSharedResultsAndSourceBuffersAreIndependent(t *testing.T) {
	memory, err := NewMemory(MemoryOptions{})
	if err != nil {
		t.Fatal(err)
	}
	loader, err := NewLoader(memory, LoaderOptions{Timeout: 3 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseLoad := func() { releaseOnce.Do(func() { close(release) }) }
	defer releaseLoad()
	source := []byte("value")
	var calls atomic.Int32
	load := func(ctx context.Context) ([]byte, error) {
		calls.Add(1)
		select {
		case <-release:
			return source, nil
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	const callers = 16
	values := make(chan []byte, callers)
	for i := 0; i < callers; i++ {
		go func() {
			value, err := loader.Get(context.Background(), "shared", time.Hour, load)
			if err != nil {
				t.Error(err)
			}
			values <- value
		}()
	}
	waitForLoaderWaiters(t, loader, "shared", callers)
	releaseLoad()
	results := make([][]byte, callers)
	for i := range results {
		results[i] = <-values
	}
	source[0] = 's'
	for _, value := range results {
		if string(value) != "value" {
			t.Fatalf("shared source/caller buffer escaped: %q", value)
		}
		value[0] = 'c'
	}
	if calls.Load() != 1 {
		t.Fatalf("same key loaded %d times", calls.Load())
	}
	if value, err := memory.Get(context.Background(), "shared"); err != nil || string(value) != "value" {
		t.Fatalf("caller changed cached value: %s %v", value, err)
	}
}

type loaderTestCache struct {
	get func(context.Context, string) ([]byte, error)
	set func(context.Context, string, []byte, time.Duration) error
}

func (s loaderTestCache) Get(ctx context.Context, key string) ([]byte, error) { return s.get(ctx, key) }
func (s loaderTestCache) Set(ctx context.Context, key string, value []byte, ttl time.Duration) error {
	return s.set(ctx, key, value, ttl)
}
func (loaderTestCache) Delete(context.Context, string) error { return nil }

func TestLoaderDoubleChecksCacheAndPropagatesErrorsAndSizeLimits(t *testing.T) {
	cacheErr := errors.New("cache unavailable")
	for _, test := range []struct {
		name      string
		firstHit  bool
		secondHit bool
		getErr    error
		setErr    error
		value     []byte
		want      error
		loads     int32
	}{
		{name: "second read hits", secondHit: true, value: []byte("hit")},
		{name: "first read error", firstHit: true, getErr: cacheErr, want: cacheErr},
		{name: "second read error", getErr: cacheErr, want: cacheErr},
		{name: "write error", value: []byte("load"), setErr: cacheErr, want: cacheErr, loads: 1},
		{name: "oversized hit", firstHit: true, value: []byte("123456789"), want: ErrValueTooLarge},
		{name: "oversized second hit", secondHit: true, value: []byte("123456789"), want: ErrValueTooLarge},
		{name: "oversized source", value: []byte("123456789"), want: ErrValueTooLarge, loads: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			var gets, loads, sets atomic.Int32
			store := loaderTestCache{
				get: func(context.Context, string) ([]byte, error) {
					read := gets.Add(1)
					if read == 1 && !test.firstHit {
						return nil, ErrMiss
					}
					if test.getErr != nil {
						return nil, test.getErr
					}
					if test.firstHit || test.secondHit {
						return test.value, nil
					}
					return nil, ErrMiss
				},
				set: func(context.Context, string, []byte, time.Duration) error { sets.Add(1); return test.setErr },
			}
			loader, err := NewLoader(store, LoaderOptions{MaxValueBytes: 8})
			if err != nil {
				t.Fatal(err)
			}
			value, err := loader.Get(context.Background(), "key", time.Minute, func(context.Context) ([]byte, error) {
				loads.Add(1)
				return test.value, nil
			})
			if !errors.Is(err, test.want) || loads.Load() != test.loads {
				t.Fatalf("value=%q error=%v want=%v loads=%d want=%d", value, err, test.want, loads.Load(), test.loads)
			}
			if test.want == nil && string(value) != string(test.value) {
				t.Fatalf("second read lost cached value: %q", value)
			}
			if errors.Is(test.want, ErrValueTooLarge) && sets.Load() != 0 {
				t.Fatal("oversized value written to cache")
			}
		})
	}
}
