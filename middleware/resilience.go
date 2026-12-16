package middleware

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// ==================== 1. W3C Trace Context (traceparent / tracestate) ====================

func randomHex(nBytes int) string {
	b := make([]byte, nBytes)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func isValidHex(s string, expectedLen int) bool {
	if len(s) != expectedLen {
		return false
	}
	allZero := true
	for i := 0; i < len(s); i++ {
		c := s[i]
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')
		if !isHex {
			return false
		}
		if c != '0' {
			allZero = false
		}
	}
	return !allZero
}

// TraceContext propagates or initiates W3C Trace Context (`traceparent` / `tracestate`)
// across polyglot microservices (KilatJS -> KilatGo -> KilatRS -> KilatPy).
func TraceContext() kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		incoming := strings.TrimSpace(c.GetHeader("traceparent"))
		var traceID, parentID, flags string
		flags = "01"

		if parts := strings.Split(incoming, "-"); len(parts) == 4 &&
			parts[0] == "00" &&
			isValidHex(parts[1], 32) &&
			isValidHex(parts[2], 16) &&
			len(parts[3]) == 2 {
			traceID = parts[1]
			parentID = parts[2]
			flags = parts[3]
		} else {
			traceID = randomHex(16)
		}

		spanID := randomHex(8)
		outTraceparent := fmt.Sprintf("00-%s-%s-%s", traceID, spanID, flags)

		c.Locals("trace_id", traceID)
		c.Locals("span_id", spanID)
		c.Locals("parent_span_id", parentID)
		c.Locals("traceparent", outTraceparent)

		c.Header("traceparent", outTraceparent)
		if ts := c.GetHeader("tracestate"); ts != "" {
			c.Locals("tracestate", ts)
			c.Header("tracestate", ts)
		}
		return c.Next()
	}
}

// ==================== 2. Structured JSON Logger + Auto PII Redaction ====================

var defaultSensitiveKeys = map[string]bool{
	"authorization": true,
	"cookie":        true,
	"set-cookie":    true,
	"x-api-key":     true,
	"password":      true,
	"token":         true,
	"secret":        true,
}

type StructuredLoggerConfig struct {
	Output        func(jsonLine string)
	SensitiveKeys []string
}

// RedactPII returns a copy of m with sensitive keys replaced by "[REDACTED]".
func RedactPII(m map[string]string, extraSensitive ...string) map[string]string {
	extra := make(map[string]bool, len(extraSensitive))
	for _, k := range extraSensitive {
		extra[strings.ToLower(k)] = true
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		lk := strings.ToLower(k)
		if defaultSensitiveKeys[lk] || extra[lk] {
			out[k] = "[REDACTED]"
		} else {
			out[k] = v
		}
	}
	return out
}

// StructuredLogger emits single-line JSON logs with trace_id, span_id, request_id, and auto PII redaction.
func StructuredLogger(cfg ...StructuredLoggerConfig) kilatgo.Middleware {
	var c StructuredLoggerConfig
	if len(cfg) > 0 {
		c = cfg[0]
	}
	sink := c.Output
	if sink == nil {
		sink = func(line string) { fmt.Println(line) }
	}
	return func(ctx *kilatgo.Ctx) error {
		start := time.Now()
		err := ctx.Next()
		durMs := float64(time.Since(start).Microseconds()) / 1000.0

		hdrs := map[string]string{}
		for _, k := range []string{"User-Agent", "Authorization", "Cookie", "X-Api-Key", "X-Request-ID"} {
			if v := ctx.GetHeader(k); v != "" {
				hdrs[strings.ToLower(k)] = v
			}
		}

		entry := map[string]any{
			"ts":          time.Now().UTC().Format(time.RFC3339Nano),
			"level":       "info",
			"method":      ctx.Method(),
			"path":        ctx.Path(),
			"status":      ctx.ResponseStatus(),
			"duration_ms": durMs,
			"headers":     RedactPII(hdrs, c.SensitiveKeys...),
		}
		if tid, ok := ctx.Locals("trace_id").(string); ok && tid != "" {
			entry["trace_id"] = tid
		}
		if sid, ok := ctx.Locals("span_id").(string); ok && sid != "" {
			entry["span_id"] = sid
		}
		if rid, ok := ctx.Locals("requestid").(string); ok && rid != "" {
			entry["request_id"] = rid
		}
		if err != nil {
			entry["level"] = "error"
			entry["error"] = err.Error()
		}
		if b, merr := json.Marshal(entry); merr == nil {
			sink(string(b))
		}
		return err
	}
}

// ==================== 3. Idempotency-Key Middleware ====================

type IdempotencyConfig struct {
	TTL        time.Duration // default 24h
	HeaderName string        // default "Idempotency-Key"
	Store      kilatgo.Store // optional external/shared store
}

type idempEntry struct {
	status      int
	contentType string
	body        []byte
	expiresAt   time.Time
}

// Idempotency caches POST/PUT/PATCH responses keyed by `Idempotency-Key` to prevent duplicate mutations.
func Idempotency(cfg ...IdempotencyConfig) kilatgo.Middleware {
	ttl := 24 * time.Hour
	hdr := "Idempotency-Key"
	var extStore kilatgo.Store
	if len(cfg) > 0 {
		if cfg[0].TTL > 0 {
			ttl = cfg[0].TTL
		}
		if cfg[0].HeaderName != "" {
			hdr = cfg[0].HeaderName
		}
		extStore = cfg[0].Store
	}

	var mu sync.RWMutex
	store := make(map[string]idempEntry)

	return func(c *kilatgo.Ctx) error {
		m := c.Method()
		if m != http.MethodPost && m != http.MethodPut && m != http.MethodPatch {
			return c.Next()
		}
		key := strings.TrimSpace(c.GetHeader(hdr))
		if key == "" {
			return c.Next()
		}
		cacheKey := m + ":" + c.Path() + ":" + key

		if extStore != nil {
			if raw, found, err := extStore.Get(c.Context(), "idemp:"+cacheKey); err == nil && found {
				if status, ct, body, ok := decodeStoredResponse(raw); ok {
					if ct != "" {
						c.Header("Content-Type", ct)
					}
					c.Header("Idempotency-Replayed", "true")
					return c.Status(status).SendBytes(body)
				}
			}
		} else {
			mu.RLock()
			hit, ok := store[cacheKey]
			mu.RUnlock()
			if ok && time.Now().Before(hit.expiresAt) {
				if hit.contentType != "" {
					c.Header("Content-Type", hit.contentType)
				}
				c.Header("Idempotency-Replayed", "true")
				return c.Status(hit.status).SendBytes(hit.body)
			}
		}

		// Capture response (works in net/http mode via bufferedResponseWriter)
		if c.Writer != nil {
			orig := c.Writer
			bw := &bufferedResponseWriter{ResponseWriter: orig, statusCode: http.StatusOK}
			c.Writer = bw
			err := c.Next()
			c.Writer = orig
			if err != nil {
				return err
			}
			bodyCopy := append([]byte(nil), bw.buf.Bytes()...)
			ct := orig.Header().Get("Content-Type")
			if extStore != nil {
				_ = extStore.Set(c.Context(), "idemp:"+cacheKey, encodeStoredResponse(bw.statusCode, ct, bodyCopy), ttl)
			} else {
				mu.Lock()
				store[cacheKey] = idempEntry{
					status:      bw.statusCode,
					contentType: ct,
					body:        bodyCopy,
					expiresAt:   time.Now().Add(ttl),
				}
				mu.Unlock()
			}
			orig.WriteHeader(bw.statusCode)
			_, werr := orig.Write(bodyCopy)
			return werr
		}

		return c.Next()
	}
}

// ==================== 4. Concurrency Limiter (Load Shedding) ====================

type ConcurrencyLimiterConfig struct {
	MaxInFlight int64
	RetryAfter  int // seconds, default 1
}

// ConcurrencyLimiter sheds excess concurrent requests with RFC 7807 503 + Retry-After.
func ConcurrencyLimiter(cfg ConcurrencyLimiterConfig) kilatgo.Middleware {
	maxInFlight := cfg.MaxInFlight
	if maxInFlight <= 0 {
		maxInFlight = 100
	}
	retry := cfg.RetryAfter
	if retry <= 0 {
		retry = 1
	}
	retryStr := strconv.Itoa(retry)
	var inFlight atomic.Int64

	return func(c *kilatgo.Ctx) error {
		cur := inFlight.Add(1)
		defer inFlight.Add(-1)
		if cur > maxInFlight {
			c.Header("Retry-After", retryStr)
			return c.Problem(kilatgo.NewProblem(
				http.StatusServiceUnavailable,
				"Service Unavailable",
				"Server concurrency limit reached; please retry",
			))
		}
		return c.Next()
	}
}

// ==================== 5. Circuit Breaker ====================

type CircuitState int

const (
	CircuitClosed CircuitState = iota
	CircuitOpen
	CircuitHalfOpen
)

type CircuitBreaker struct {
	mu               sync.Mutex
	state            CircuitState
	failures         int
	failureThreshold int
	resetTimeout     time.Duration
	openedAt         time.Time
}

func NewCircuitBreaker(failureThreshold int, resetTimeout time.Duration) *CircuitBreaker {
	if failureThreshold <= 0 {
		failureThreshold = 5
	}
	if resetTimeout <= 0 {
		resetTimeout = 30 * time.Second
	}
	return &CircuitBreaker{
		state:            CircuitClosed,
		failureThreshold: failureThreshold,
		resetTimeout:     resetTimeout,
	}
}

func (cb *CircuitBreaker) State() CircuitState {
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if cb.state == CircuitOpen && time.Since(cb.openedAt) >= cb.resetTimeout {
		return CircuitHalfOpen
	}
	return cb.state
}

// Execute runs fn guarded by the circuit breaker.
func (cb *CircuitBreaker) Execute(fn func() error) error {
	cb.mu.Lock()
	if cb.state == CircuitOpen {
		if time.Since(cb.openedAt) < cb.resetTimeout {
			cb.mu.Unlock()
			return kilatgo.NewProblem(http.StatusServiceUnavailable, "Service Unavailable", "Circuit breaker is open")
		}
		cb.state = CircuitHalfOpen
	}
	cb.mu.Unlock()

	err := fn()
	cb.mu.Lock()
	defer cb.mu.Unlock()
	if err != nil {
		cb.failures++
		if cb.failures >= cb.failureThreshold || cb.state == CircuitHalfOpen {
			cb.state = CircuitOpen
			cb.openedAt = time.Now()
		}
		return err
	}
	cb.failures = 0
	cb.state = CircuitClosed
	return nil
}

// Middleware wraps a route/downstream handler with the CircuitBreaker.
func (cb *CircuitBreaker) Middleware() kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		err := cb.Execute(func() error {
			e := c.Next()
			if e != nil {
				return e
			}
			if c.ResponseStatus() >= 500 {
				return fmt.Errorf("upstream status %d", c.ResponseStatus())
			}
			return nil
		})
		if err != nil {
			return err
		}
		return nil
	}
}

// ==================== 6. RFC 8594 Deprecation & Sunset Headers ====================

type DeprecationConfig struct {
	Sunset        time.Time
	SuccessorLink string
}

// Deprecation adds RFC 8594 Deprecation, Sunset, and optional Link successor-version headers.
func Deprecation(cfg DeprecationConfig) kilatgo.Middleware {
	sunsetStr := ""
	if !cfg.Sunset.IsZero() {
		sunsetStr = cfg.Sunset.UTC().Format(http.TimeFormat)
	}
	linkHeader := ""
	if cfg.SuccessorLink != "" {
		linkHeader = fmt.Sprintf(`<%s>; rel="successor-version"`, cfg.SuccessorLink)
	}
	return func(c *kilatgo.Ctx) error {
		c.Header("Deprecation", "true")
		if sunsetStr != "" {
			c.Header("Sunset", sunsetStr)
		}
		if linkHeader != "" {
			c.Header("Link", linkHeader)
		}
		return c.Next()
	}
}
