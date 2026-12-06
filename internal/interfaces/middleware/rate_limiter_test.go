package middleware

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
)

func TestTokenBucketInvalidConfiguration(t *testing.T) {
	for _, tt := range []struct {
		capacity int
		rate     time.Duration
	}{{0, time.Second}, {-1, time.Second}, {1, 0}, {1, -time.Second}} {
		bucket := NewTokenBucket(tt.capacity, tt.rate)
		if bucket.Allow("key") {
			t.Fatalf("invalid configuration %+v allowed a request", tt)
		}
		bucket.Reset("key")
		if bucket.Allow("key") {
			t.Fatalf("invalid configuration %+v allowed a request after Reset", tt)
		}
	}
}

func TestTokenBucketPreservesFractionalRefill(t *testing.T) {
	bucket := NewTokenBucket(2, time.Second)
	start := time.Now()
	bucket.tokens, bucket.lastTime = 0, start
	if !bucket.allowAt(start.Add(1500 * time.Millisecond)) {
		t.Fatal("first complete token should be available")
	}
	if !bucket.allowAt(start.Add(2 * time.Second)) {
		t.Fatal("remaining half-second must contribute to the next token")
	}
	if bucket.allowAt(start.Add(2 * time.Second)) {
		t.Fatal("no extra token should be available")
	}
}

func TestTokenBucketRefillDoesNotOverflow(t *testing.T) {
	maxInt := int(^uint(0) >> 1)
	bucket := NewTokenBucket(maxInt, time.Nanosecond)
	start := bucket.lastTime
	if !bucket.allowAt(start.Add(time.Nanosecond)) {
		t.Fatal("refilling a full bucket must not overflow its token count")
	}
	if bucket.tokens != maxInt-1 {
		t.Fatalf("tokens = %d, want %d", bucket.tokens, maxInt-1)
	}
}

func TestRateLimiterConcurrentAllowance(t *testing.T) {
	manager := NewRateLimiterManager(32, time.Hour)
	var allowed atomic.Int64
	var wg sync.WaitGroup
	for range 256 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if manager.Allow("shared") {
				allowed.Add(1)
			}
		}()
	}
	wg.Wait()
	if got := allowed.Load(); got != 32 {
		t.Fatalf("concurrent requests allowed %d, want 32", got)
	}
	manager.Reset("shared")
	if !manager.Allow("shared") {
		t.Fatal("Reset should restore the existing bucket")
	}
}

func TestRateLimiterStateBoundAndOverflow(t *testing.T) {
	manager := NewRateLimiterManager(1, time.Hour)
	original := manager.GetLimiter("known")
	if !original.Allow("known") {
		t.Fatal("initial request rejected")
	}
	for i := 1; i < maxRateLimiterKeys; i++ {
		manager.GetLimiter(fmt.Sprintf("ip-%d", i))
	}
	if !manager.Allow("overflow-a") || manager.Allow("overflow-b") {
		t.Fatal("new keys beyond the bound must share one finite budget")
	}
	if len(manager.limiters) != maxRateLimiterKeys || manager.order.Len() != maxRateLimiterKeys {
		t.Fatalf("unbounded state: map=%d queue=%d", len(manager.limiters), manager.order.Len())
	}
	if got := manager.GetLimiter("known"); got != original || got.Allow("known") {
		t.Fatal("key churn must not evict and reset an existing key's quota")
	}
}

func TestRateLimiterIncrementalCleanup(t *testing.T) {
	manager := NewRateLimiterManager(1, time.Millisecond)
	for i := range 10 {
		manager.GetLimiter(fmt.Sprint(i))
	}
	for _, entry := range manager.limiters {
		entry.limiter.lastSeen = time.Now().Add(-2 * time.Hour)
	}
	manager.GetLimiter("fresh")
	if got := len(manager.limiters); got != 10 {
		t.Fatalf("one request should inspect only one expired item: state = %d, want 10", got)
	}
	manager.CleanupExpired()
	if len(manager.limiters) != 1 || manager.limiters["fresh"] == nil || manager.order.Len() != 1 {
		t.Fatal("explicit cleanup should remove all remaining expired states")
	}
}

func TestRateLimiterCleanupUsesActivityAndRefillHorizon(t *testing.T) {
	manager := NewRateLimiterManager(1, time.Second)
	bucket := manager.GetLimiter("active")
	bucket.lastTime = time.Now().Add(-2 * time.Hour)
	bucket.Allow("active")
	bucket.lastTime = time.Now().Add(-2 * time.Hour)
	manager.CleanupExpired()
	if len(manager.limiters) != 1 {
		t.Fatal("recently active bucket must survive cleanup even with an old refill time")
	}
	manager = NewRateLimiterManager(2, 2*time.Hour)
	bucket = manager.GetLimiter("slow")
	bucket.lastSeen = time.Now().Add(-2 * time.Hour)
	manager.CleanupExpired()
	if len(manager.limiters) != 1 {
		t.Fatal("cleanup must not reset a slow bucket before its full refill horizon")
	}
}

func TestRateLimiterConcurrentCleanupAndReset(t *testing.T) {
	manager := NewRateLimiterManager(5, time.Microsecond)
	var wg sync.WaitGroup
	for worker := range 16 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			key := fmt.Sprintf("ip-%d", worker%4)
			for i := range 200 {
				manager.Allow(key)
				if i%3 == 0 {
					manager.Reset(key)
					manager.CleanupExpired()
				}
			}
		}()
	}
	wg.Wait()
}

func TestCustomRateLimitMiddleware(t *testing.T) {
	router := gin.New()
	router.Use(CustomRateLimitMiddleware(1, time.Hour, func(c *gin.Context) string {
		return c.GetHeader("X-Test-Key")
	}))
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	for _, tt := range []struct {
		key  string
		want int
	}{{"a", http.StatusNoContent}, {"a", http.StatusTooManyRequests}, {"b", http.StatusNoContent}} {
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		request.Header.Set("X-Test-Key", tt.key)
		router.ServeHTTP(recorder, request)
		if recorder.Code != tt.want {
			t.Fatalf("key %q status = %d, want %d", tt.key, recorder.Code, tt.want)
		}
		wantRetryAfter := ""
		if tt.want == http.StatusTooManyRequests {
			wantRetryAfter = "3600"
		}
		if got := recorder.Header().Get("Retry-After"); got != wantRetryAfter {
			t.Fatalf("Retry-After = %q, want %q", got, wantRetryAfter)
		}
	}
}

func TestRateLimiterLongKeysAreBoundedAndResettable(t *testing.T) {
	manager := NewRateLimiterManager(1, time.Hour)
	longKey := strings.Repeat("a", 1<<20)
	otherKey := longKey + "b"
	first, other := manager.GetLimiter(longKey), manager.GetLimiter(otherKey)
	if first == other || manager.GetLimiter(longKey) != first {
		t.Fatal("long keys must map consistently to distinct buckets")
	}
	if manager.GetLimiter(normalizeRateLimiterKey(longKey)) == first {
		t.Fatal("a raw key must not impersonate a hashed key")
	}
	shortKey := strings.Repeat("s", 256)
	manager.GetLimiter(shortKey)
	if manager.limiters[shortKey] == nil {
		t.Fatal("keys at the length boundary should remain unchanged")
	}
	for key, entry := range manager.limiters {
		if len(key) > 256 || len(entry.key) > 256 {
			t.Fatalf("stored key length is unbounded: map=%d entry=%d", len(key), len(entry.key))
		}
	}
	if !manager.Allow(longKey) || manager.Allow(longKey) {
		t.Fatal("long key must retain its quota")
	}
	manager.Reset(longKey)
	if !manager.Allow(longKey) || manager.Allow(longKey) {
		t.Fatal("Reset must normalize long keys the same way as Allow")
	}
}

func TestCustomRateLimitRetryAfterBoundaries(t *testing.T) {
	for _, tt := range []struct {
		name string
		rate time.Duration
		want string
	}{
		{"invalid", 0, "1"},
		{"subsecond", time.Nanosecond, "1"},
		{"second", time.Second, "1"},
		{"fractional", 1500 * time.Millisecond, "2"},
		{"maximum", time.Duration(1<<63 - 1), "9223372037"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			router := gin.New()
			router.Use(CustomRateLimitMiddleware(0, tt.rate, func(*gin.Context) string { return "key" }))
			router.GET("/", func(c *gin.Context) { c.Status(http.StatusNoContent) })
			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
			if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != tt.want {
				t.Fatalf("status=%d Retry-After=%q; want 429 and %q", recorder.Code, recorder.Header().Get("Retry-After"), tt.want)
			}
		})
	}
}

func TestGlobalRateLimitMiddlewareRetryAfter(t *testing.T) {
	key := t.Name()
	bucket := GetGlobalRateLimiter().GetLimiter(key)
	bucket.mutex.Lock()
	bucket.tokens = 0
	bucket.lastTime = time.Now().Add(time.Hour)
	bucket.mutex.Unlock()
	t.Cleanup(func() { bucket.Reset(key) })
	router := gin.New()
	router.Use(RateLimitMiddleware(func(*gin.Context) string { return key }))
	router.GET("/", func(c *gin.Context) { c.Status(http.StatusNoContent) })
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/", nil))
	if recorder.Code != http.StatusTooManyRequests || recorder.Header().Get("Retry-After") != "1" {
		t.Fatalf("status=%d Retry-After=%q; want 429 and 1", recorder.Code, recorder.Header().Get("Retry-After"))
	}
}

// legacyTokenBucketAllow mirrors the previous refill path for a direct benchmark comparison.
func legacyTokenBucketAllow(bucket *TokenBucket) bool {
	bucket.mutex.Lock()
	defer bucket.mutex.Unlock()
	now := time.Now()
	tokensToAdd := int(now.Sub(bucket.lastTime) / bucket.rate)
	if tokensToAdd > 0 {
		bucket.tokens += tokensToAdd
		if bucket.tokens > bucket.capacity {
			bucket.tokens = bucket.capacity
		}
		bucket.lastTime = now
	}
	if bucket.tokens > 0 {
		bucket.tokens--
		return true
	}
	return false
}

func BenchmarkTokenBucketAllow(b *testing.B) {
	b.Run("legacy", func(b *testing.B) {
		bucket := NewTokenBucket(200, 10*time.Millisecond)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			legacyTokenBucketAllow(bucket)
		}
	})
	b.Run("current", func(b *testing.B) {
		bucket := NewTokenBucket(200, 10*time.Millisecond)
		b.ReportAllocs()
		for i := 0; i < b.N; i++ {
			bucket.Allow("key")
		}
	})
}

func BenchmarkRateLimiterManagerAllow(b *testing.B) {
	for _, count := range []int{1, 1000, maxRateLimiterKeys} {
		b.Run(fmt.Sprintf("keys-%d", count), func(b *testing.B) {
			manager := NewRateLimiterManager(200, 10*time.Millisecond)
			keys := make([]string, count)
			for i := range keys {
				keys[i] = fmt.Sprintf("ip-%d", i)
				manager.GetLimiter(keys[i])
			}
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				manager.Allow(keys[i%count])
			}
		})
	}
}
