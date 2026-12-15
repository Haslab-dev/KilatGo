package middleware

import (
	"net/http"
	"sync"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// RateLimitConfig configures the in-memory sliding-window rate limiter.
type RateLimitConfig struct {
	Max        int
	Expiration time.Duration
}

type bucket struct {
	mu        sync.Mutex
	count     int
	expiresAt time.Time
}

// RateLimiter limits requests per client IP within a time window.
func RateLimiter(cfg ...RateLimitConfig) kilatgo.Middleware {
	maxReqs := 100
	window := time.Minute
	if len(cfg) > 0 {
		if cfg[0].Max > 0 {
			maxReqs = cfg[0].Max
		}
		if cfg[0].Expiration > 0 {
			window = cfg[0].Expiration
		}
	}

	var clients sync.Map

	return func(c *kilatgo.Ctx) error {
		ip := c.IP()
		now := time.Now()

		val, _ := clients.LoadOrStore(ip, &bucket{expiresAt: now.Add(window)})
		b := val.(*bucket)

		b.mu.Lock()
		if now.After(b.expiresAt) {
			b.count = 0
			b.expiresAt = now.Add(window)
		}
		b.count++
		count := b.count
		b.mu.Unlock()

		if count > maxReqs {
			return c.JSON(http.StatusTooManyRequests, map[string]string{
				"error": "Too Many Requests",
			})
		}
		return c.Next()
	}
}
