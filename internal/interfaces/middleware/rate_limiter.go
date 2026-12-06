package middleware

import (
	"container/list"
	"crypto/sha256"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"

	resp "minigo/internal/interfaces/response"
)

// RateLimiter 限流器接口
type RateLimiter interface {
	Allow(key string) bool
	Reset(key string)
}

// TokenBucket 令牌桶限流器。rate 表示生成一个令牌所需的时间。
// capacity 或 rate 非正时拒绝请求。
type TokenBucket struct {
	capacity int
	tokens   int
	rate     time.Duration
	lastTime time.Time // 上次补充令牌的时间，保留不足一个令牌的时间
	lastSeen time.Time // 最近一次请求（包括被拒绝的请求）
	mutex    sync.Mutex
}

// NewTokenBucket 创建令牌桶
func NewTokenBucket(capacity int, rate time.Duration) *TokenBucket {
	now := time.Now()
	return &TokenBucket{
		capacity: capacity,
		tokens:   capacity,
		rate:     rate,
		lastTime: now,
		lastSeen: now,
	}
}

// Allow 检查是否允许请求
func (tb *TokenBucket) Allow(key string) bool {
	return tb.allowAt(time.Now())
}

func (tb *TokenBucket) allowAt(now time.Time) bool {
	tb.mutex.Lock()
	defer tb.mutex.Unlock()

	if now.After(tb.lastSeen) {
		tb.lastSeen = now
	}
	if tb.capacity <= 0 || tb.rate <= 0 {
		return false
	}

	elapsed := now.Sub(tb.lastTime)
	tokensToAdd := elapsed / tb.rate
	if tokensToAdd > 0 {
		// 先比较再转换成 int、相加，避免长时间空闲后的整数溢出。
		if tokensToAdd >= time.Duration(tb.capacity-tb.tokens) {
			tb.tokens = tb.capacity
		} else {
			tb.tokens += int(tokensToAdd)
		}
		tb.lastTime = now.Add(-(elapsed % tb.rate))
	}

	if tb.tokens > 0 {
		tb.tokens--
		return true
	}
	return false
}

// Reset 重置令牌桶
func (tb *TokenBucket) Reset(key string) {
	tb.mutex.Lock()
	defer tb.mutex.Unlock()
	tb.tokens = tb.capacity
	tb.lastTime = time.Now()
	tb.lastSeen = tb.lastTime
}

func (tb *TokenBucket) touch(now time.Time) {
	tb.mutex.Lock()
	if now.After(tb.lastSeen) {
		tb.lastSeen = now
	}
	tb.mutex.Unlock()
}

func (tb *TokenBucket) expired(now time.Time) bool {
	tb.mutex.Lock()
	defer tb.mutex.Unlock()

	idleTimeout := time.Hour
	// 慢速桶必须至少等待完全补满所需的时间，避免清理提前恢复配额。
	const maxDuration = time.Duration(1<<63 - 1)
	if tb.capacity > 0 && tb.rate > 0 {
		if int64(tb.capacity) > int64(maxDuration/tb.rate) {
			idleTimeout = maxDuration
		} else if refillTime := time.Duration(tb.capacity) * tb.rate; refillTime > idleTimeout {
			idleTimeout = refillTime
		}
	}
	return now.Sub(tb.lastSeen) >= idleTimeout
}

const maxRateLimiterKeys = 10000

func normalizeRateLimiterKey(key string) string {
	// NUL 为哈希域标记；同前缀的短 key 也哈希，避免与原始 key 空间重叠。
	if len(key) <= 256 && (len(key) == 0 || key[0] != 0) {
		return key
	}
	digest := sha256.Sum256([]byte(key))
	return "\x00" + string(digest[:])
}

func rateLimitRetryAfter(rate time.Duration) string {
	seconds := rate / time.Second
	if rate%time.Second > 0 {
		seconds++
	}
	if seconds < 1 {
		seconds = 1
	}
	return strconv.FormatInt(int64(seconds), 10)
}

type rateLimiterEntry struct {
	key     string
	limiter *TokenBucket
}

// RateLimiterManager 限流器管理器
// 每次请求只检查一个待清理项，状态上限之外的新 key 共用一个溢出桶。
type RateLimiterManager struct {
	limiters map[string]*rateLimiterEntry
	order    list.List
	mutex    sync.Mutex
	capacity int
	rate     time.Duration
	overflow *TokenBucket
}

// NewRateLimiterManager 创建限流器管理器
func NewRateLimiterManager(capacity int, rate time.Duration) *RateLimiterManager {
	return &RateLimiterManager{
		limiters: make(map[string]*rateLimiterEntry),
		capacity: capacity,
		rate:     rate,
		overflow: NewTokenBucket(capacity, rate),
	}
}

// GetLimiter 获取或创建限流器
func (rlm *RateLimiterManager) GetLimiter(key string) *TokenBucket {
	key = normalizeRateLimiterKey(key)
	rlm.mutex.Lock()
	defer rlm.mutex.Unlock()

	now := time.Now()
	// 轮转检查保证自定义管理器也能回收空闲状态，无需后台协程或全表扫描。
	if front := rlm.order.Front(); front != nil {
		entry := front.Value.(*rateLimiterEntry)
		if entry.limiter.expired(now) {
			delete(rlm.limiters, entry.key)
			rlm.order.Remove(front)
		} else {
			rlm.order.MoveToBack(front)
		}
	}

	if entry, exists := rlm.limiters[key]; exists {
		entry.limiter.touch(now)
		return entry.limiter
	}
	if len(rlm.limiters) >= maxRateLimiterKeys {
		return rlm.overflow
	}

	// 新条目复制短 key，避免其引用外部大字符串的底层存储。
	key = strings.Clone(key)
	entry := &rateLimiterEntry{key: key, limiter: NewTokenBucket(rlm.capacity, rlm.rate)}
	rlm.order.PushBack(entry)
	rlm.limiters[key] = entry
	return entry.limiter
}

// Allow 检查是否允许请求
func (rlm *RateLimiterManager) Allow(key string) bool {
	return rlm.GetLimiter(key).Allow(key)
}

// Reset 重置限流器
func (rlm *RateLimiterManager) Reset(key string) {
	key = normalizeRateLimiterKey(key)
	rlm.mutex.Lock()
	defer rlm.mutex.Unlock()
	if entry, exists := rlm.limiters[key]; exists {
		entry.limiter.Reset(key)
	}
}

// CleanupExpired 显式清理所有过期限流器；请求热路径只增量清理一项。
func (rlm *RateLimiterManager) CleanupExpired() {
	rlm.mutex.Lock()
	defer rlm.mutex.Unlock()

	now := time.Now()
	for element := rlm.order.Front(); element != nil; {
		next := element.Next()
		entry := element.Value.(*rateLimiterEntry)
		if entry.limiter.expired(now) {
			delete(rlm.limiters, entry.key)
			rlm.order.Remove(element)
		}
		element = next
	}
}

// 全局限流器管理器
var (
	globalRateLimiter *RateLimiterManager
	once              sync.Once
)

// GetGlobalRateLimiter 获取全局限流器
func GetGlobalRateLimiter() *RateLimiterManager {
	once.Do(func() {
		// 默认配置：每秒100个请求，桶容量200
		globalRateLimiter = NewRateLimiterManager(200, 10*time.Millisecond)
	})
	return globalRateLimiter
}

// RateLimitMiddleware 限流中间件
func RateLimitMiddleware(keyFunc func(*gin.Context) string) gin.HandlerFunc {
	limiter := GetGlobalRateLimiter()
	retryAfter := rateLimitRetryAfter(limiter.rate)

	return func(c *gin.Context) {
		key := keyFunc(c)
		if !limiter.Allow(key) {
			c.Header("Retry-After", retryAfter)
			resp.Error(c, http.StatusTooManyRequests, "请求过于频繁，请稍后再试")
			c.Abort()
			return
		}
		c.Next()
	}
}

// IPBasedRateLimitMiddleware 基于IP的限流中间件
func IPBasedRateLimitMiddleware() gin.HandlerFunc {
	return RateLimitMiddleware(func(c *gin.Context) string {
		return c.ClientIP()
	})
}

// UserBasedRateLimitMiddleware 基于用户的限流中间件
func UserBasedRateLimitMiddleware() gin.HandlerFunc {
	return RateLimitMiddleware(func(c *gin.Context) string {
		userID, exists := c.Get(ContextUserIDKey)
		if !exists {
			return c.ClientIP() // 如果没有用户信息，使用IP
		}
		return fmt.Sprintf("user_%d", userID.(int64))
	})
}

// APIKeyBasedRateLimitMiddleware 基于API Key的限流中间件
func APIKeyBasedRateLimitMiddleware() gin.HandlerFunc {
	return RateLimitMiddleware(func(c *gin.Context) string {
		apiKey := c.GetHeader("X-API-Key")
		if apiKey == "" {
			return c.ClientIP()
		}
		return fmt.Sprintf("api_%s", apiKey)
	})
}

// CustomRateLimitMiddleware 自定义限流中间件
func CustomRateLimitMiddleware(capacity int, rate time.Duration, keyFunc func(*gin.Context) string) gin.HandlerFunc {
	limiter := NewRateLimiterManager(capacity, rate)
	retryAfter := rateLimitRetryAfter(rate)

	return func(c *gin.Context) {
		key := keyFunc(c)
		if !limiter.Allow(key) {
			c.Header("Retry-After", retryAfter)
			resp.Error(c, http.StatusTooManyRequests, "请求过于频繁，请稍后再试")
			c.Abort()
			return
		}
		c.Next()
	}
}
