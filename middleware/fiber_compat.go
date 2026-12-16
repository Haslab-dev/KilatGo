package middleware

import (
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// ==================== BasicAuth ====================

type BasicAuthConfig struct {
	Users      map[string]string
	Realm      string
	Authorizer func(user, pass string) bool
}

// BasicAuth provides HTTP Basic Authentication with constant-time password comparison (Fiber parity).
func BasicAuth(cfg BasicAuthConfig) kilatgo.Middleware {
	realm := cfg.Realm
	if realm == "" {
		realm = "Restricted"
	}
	return func(c *kilatgo.Ctx) error {
		auth := c.GetHeader("Authorization")
		if len(auth) > 6 && strings.EqualFold(auth[:6], "Basic ") {
			decoded, err := base64.StdEncoding.DecodeString(auth[6:])
			if err == nil {
				if idx := bytes.IndexByte(decoded, ':'); idx > 0 {
					user := string(decoded[:idx])
					pass := string(decoded[idx+1:])
					ok := false
					if cfg.Authorizer != nil {
						ok = cfg.Authorizer(user, pass)
					} else if expected, exists := cfg.Users[user]; exists {
						ok = subtle.ConstantTimeCompare([]byte(pass), []byte(expected)) == 1
					}
					if ok {
						c.Locals("username", user)
						return c.Next()
					}
				}
			}
		}
		c.Header("WWW-Authenticate", `Basic realm="`+realm+`"`)
		return c.JSON(http.StatusUnauthorized, kilatgo.Map{"error": "Unauthorized"})
	}
}

// ==================== KeyAuth ====================

type KeyAuthConfig struct {
	KeyLookup  string // "header:Authorization", "header:X-API-Key", "query:api_key"
	AuthScheme string // e.g. "Bearer"
	Validator  func(c *kilatgo.Ctx, key string) (bool, error)
}

// KeyAuth provides API-key / Bearer-token authentication (Fiber parity).
func KeyAuth(cfg KeyAuthConfig) kilatgo.Middleware {
	lookup := cfg.KeyLookup
	if lookup == "" {
		lookup = "header:Authorization"
	}
	parts := strings.SplitN(lookup, ":", 2)
	source, keyName := parts[0], parts[1]
	scheme := cfg.AuthScheme
	if scheme == "" && strings.EqualFold(keyName, "Authorization") {
		scheme = "Bearer"
	}

	return func(c *kilatgo.Ctx) error {
		var token string
		switch source {
		case "query":
			token = c.Query(keyName)
		case "cookie":
			token = c.Cookie(keyName)
		default:
			raw := c.GetHeader(keyName)
			if scheme != "" {
				prefix := scheme + " "
				if len(raw) > len(prefix) && strings.EqualFold(raw[:len(prefix)], prefix) {
					token = raw[len(prefix):]
				}
			} else {
				token = raw
			}
		}

		if token == "" {
			return c.JSON(http.StatusUnauthorized, kilatgo.Map{"error": "Missing or malformed API key"})
		}
		if cfg.Validator != nil {
			ok, err := cfg.Validator(c, token)
			if err != nil || !ok {
				return c.JSON(http.StatusUnauthorized, kilatgo.Map{"error": "Invalid API key"})
			}
		}
		c.Locals("token", token)
		return c.Next()
	}
}

// ==================== Helmet (Secure Headers) ====================

type HelmetConfig struct {
	XSSProtection         string
	ContentTypeNosniff    string
	XFrameOptions         string
	ReferrerPolicy        string
	ContentSecurityPolicy string
	HSTSMaxAge            int
}

// Helmet sets standard security HTTP headers (Fiber Helmet / Hono SecureHeaders parity).
func Helmet(cfg ...HelmetConfig) kilatgo.Middleware {
	c := HelmetConfig{
		XSSProtection:      "0",
		ContentTypeNosniff: "nosniff",
		XFrameOptions:      "SAMEORIGIN",
		ReferrerPolicy:     "no-referrer",
	}
	if len(cfg) > 0 {
		in := cfg[0]
		if in.XSSProtection != "" {
			c.XSSProtection = in.XSSProtection
		}
		if in.ContentTypeNosniff != "" {
			c.ContentTypeNosniff = in.ContentTypeNosniff
		}
		if in.XFrameOptions != "" {
			c.XFrameOptions = in.XFrameOptions
		}
		if in.ReferrerPolicy != "" {
			c.ReferrerPolicy = in.ReferrerPolicy
		}
		c.ContentSecurityPolicy = in.ContentSecurityPolicy
		c.HSTSMaxAge = in.HSTSMaxAge
	}

	return func(ctx *kilatgo.Ctx) error {
		if c.XSSProtection != "" {
			ctx.Header("X-XSS-Protection", c.XSSProtection)
		}
		if c.ContentTypeNosniff != "" {
			ctx.Header("X-Content-Type-Options", c.ContentTypeNosniff)
		}
		if c.XFrameOptions != "" {
			ctx.Header("X-Frame-Options", c.XFrameOptions)
		}
		if c.ReferrerPolicy != "" {
			ctx.Header("Referrer-Policy", c.ReferrerPolicy)
		}
		if c.ContentSecurityPolicy != "" {
			ctx.Header("Content-Security-Policy", c.ContentSecurityPolicy)
		}
		if c.HSTSMaxAge > 0 {
			ctx.Header("Strict-Transport-Security", fmt.Sprintf("max-age=%d; includeSubDomains", c.HSTSMaxAge))
		}
		return ctx.Next()
	}
}

// ==================== CSRF ====================

type CSRFConfig struct {
	CookieName string
	HeaderName string
}

// CSRF implements double-submit cookie CSRF protection (Fiber parity).
func CSRF(cfg ...CSRFConfig) kilatgo.Middleware {
	cookieName := "csrf_"
	headerName := "X-Csrf-Token"
	if len(cfg) > 0 {
		if cfg[0].CookieName != "" {
			cookieName = cfg[0].CookieName
		}
		if cfg[0].HeaderName != "" {
			headerName = cfg[0].HeaderName
		}
	}

	genToken := func() string {
		b := make([]byte, 16)
		_, _ = rand.Read(b)
		return hex.EncodeToString(b)
	}

	return func(c *kilatgo.Ctx) error {
		method := c.Method()
		cookieToken := c.Cookie(cookieName)

		if method == http.MethodGet || method == http.MethodHead || method == http.MethodOptions {
			if cookieToken == "" {
				cookieToken = genToken()
				c.SetCookie(&http.Cookie{
					Name:     cookieName,
					Value:    cookieToken,
					Path:     "/",
					HttpOnly: false,
					SameSite: http.SameSiteLaxMode,
				})
			}
			c.Locals("csrf", cookieToken)
			return c.Next()
		}

		reqToken := c.GetHeader(headerName)
		if cookieToken == "" || reqToken == "" || subtle.ConstantTimeCompare([]byte(cookieToken), []byte(reqToken)) != 1 {
			return c.JSON(http.StatusForbidden, kilatgo.Map{"error": "Invalid CSRF token"})
		}
		c.Locals("csrf", cookieToken)
		return c.Next()
	}
}

// ==================== ETag ====================

type bufferedResponseWriter struct {
	http.ResponseWriter
	buf        bytes.Buffer
	statusCode int
}

func (w *bufferedResponseWriter) WriteHeader(code int) {
	w.statusCode = code
}

func (w *bufferedResponseWriter) Write(p []byte) (int, error) {
	if w.statusCode == 0 {
		w.statusCode = http.StatusOK
	}
	return w.buf.Write(p)
}

// ETag computes a SHA-256 ETag header and responds with 304 Not Modified when matched (Fiber parity).
func ETag(weak ...bool) kilatgo.Middleware {
	isWeak := len(weak) > 0 && weak[0]
	return func(c *kilatgo.Ctx) error {
		if c.Method() != http.MethodGet && c.Method() != http.MethodHead {
			return c.Next()
		}
		orig := c.Writer
		bw := &bufferedResponseWriter{ResponseWriter: orig, statusCode: http.StatusOK}
		c.Writer = bw
		err := c.Next()
		c.Writer = orig
		if err != nil {
			return err
		}

		body := bw.buf.Bytes()
		sum := sha256.Sum256(body)
		tag := `"` + hex.EncodeToString(sum[:8]) + `"`
		if isWeak {
			tag = "W/" + tag
		}
		orig.Header().Set("ETag", tag)

		if match := c.GetHeader("If-None-Match"); match == tag {
			orig.WriteHeader(http.StatusNotModified)
			return nil
		}
		orig.WriteHeader(bw.statusCode)
		_, writeErr := orig.Write(body)
		return writeErr
	}
}

// ==================== Cache ====================

type CacheConfig struct {
	Expiration time.Duration
	Store      kilatgo.Store // optional external/shared store
}

type cachedEntry struct {
	status      int
	contentType string
	body        []byte
	expiresAt   time.Time
}

// Cache caches GET responses in memory (or a provided kilatgo.Store) for Expiration duration (Fiber parity).
func Cache(cfg ...CacheConfig) kilatgo.Middleware {
	exp := 1 * time.Minute
	var extStore kilatgo.Store
	if len(cfg) > 0 {
		if cfg[0].Expiration > 0 {
			exp = cfg[0].Expiration
		}
		extStore = cfg[0].Store
	}
	var mu sync.RWMutex
	store := make(map[string]cachedEntry)

	return func(c *kilatgo.Ctx) error {
		if c.Method() != http.MethodGet {
			return c.Next()
		}
		key := c.Path() + "?" + c.Request.URL.RawQuery
		if extStore != nil {
			if raw, found, err := extStore.Get(c.Context(), "cache:"+key); err == nil && found {
				if status, ct, body, ok := decodeStoredResponse(raw); ok {
					if ct != "" {
						c.Header("Content-Type", ct)
					}
					c.Header("X-Cache", "HIT")
					c.Writer.WriteHeader(status)
					_, werr := c.Writer.Write(body)
					return werr
				}
			}
		} else {
			mu.RLock()
			entry, ok := store[key]
			mu.RUnlock()
			if ok && time.Now().Before(entry.expiresAt) {
				if entry.contentType != "" {
					c.Header("Content-Type", entry.contentType)
				}
				c.Header("X-Cache", "HIT")
				c.Writer.WriteHeader(entry.status)
				_, err := c.Writer.Write(entry.body)
				return err
			}
		}

		orig := c.Writer
		bw := &bufferedResponseWriter{ResponseWriter: orig, statusCode: http.StatusOK}
		c.Writer = bw
		err := c.Next()
		c.Writer = orig
		if err != nil {
			return err
		}

		bodyCopy := append([]byte(nil), bw.buf.Bytes()...)
		if bw.statusCode == http.StatusOK {
			ct := orig.Header().Get("Content-Type")
			if extStore != nil {
				_ = extStore.Set(c.Context(), "cache:"+key, encodeStoredResponse(bw.statusCode, ct, bodyCopy), exp)
			} else {
				mu.Lock()
				store[key] = cachedEntry{
					status:      bw.statusCode,
					contentType: ct,
					body:        bodyCopy,
					expiresAt:   time.Now().Add(exp),
				}
				mu.Unlock()
			}
		}
		orig.Header().Set("X-Cache", "MISS")
		orig.WriteHeader(bw.statusCode)
		_, writeErr := orig.Write(bodyCopy)
		return writeErr
	}
}

// ==================== Healthcheck & Favicon ====================

type HealthcheckConfig struct {
	LivenessEndpoint  string
	ReadinessEndpoint string
	LivenessProbe     func(c *kilatgo.Ctx) bool
	ReadinessProbe    func(c *kilatgo.Ctx) bool
}

// Healthcheck serves Kubernetes-style liveness (/livez) and readiness (/readyz) probes (Fiber v3 parity).
func Healthcheck(cfg ...HealthcheckConfig) kilatgo.Middleware {
	c := HealthcheckConfig{
		LivenessEndpoint:  "/livez",
		ReadinessEndpoint: "/readyz",
	}
	if len(cfg) > 0 {
		if cfg[0].LivenessEndpoint != "" {
			c.LivenessEndpoint = cfg[0].LivenessEndpoint
		}
		if cfg[0].ReadinessEndpoint != "" {
			c.ReadinessEndpoint = cfg[0].ReadinessEndpoint
		}
		c.LivenessProbe = cfg[0].LivenessProbe
		c.ReadinessProbe = cfg[0].ReadinessProbe
	}

	return func(ctx *kilatgo.Ctx) error {
		if ctx.Method() == http.MethodGet {
			if ctx.Path() == c.LivenessEndpoint {
				if c.LivenessProbe == nil || c.LivenessProbe(ctx) {
					return ctx.SendStatus(http.StatusOK)
				}
				return ctx.SendStatus(http.StatusServiceUnavailable)
			}
			if ctx.Path() == c.ReadinessEndpoint {
				if c.ReadinessProbe == nil || c.ReadinessProbe(ctx) {
					return ctx.SendStatus(http.StatusOK)
				}
				return ctx.SendStatus(http.StatusServiceUnavailable)
			}
		}
		return ctx.Next()
	}
}

// Favicon short-circuits /favicon.ico with 204 No Content (or custom bytes) (Fiber parity).
func Favicon(data ...[]byte) kilatgo.Middleware {
	var icon []byte
	if len(data) > 0 {
		icon = data[0]
	}
	return func(c *kilatgo.Ctx) error {
		if c.Path() != "/favicon.ico" {
			return c.Next()
		}
		if len(icon) == 0 {
			return c.SendStatus(http.StatusNoContent)
		}
		c.Header("Content-Type", "image/x-icon")
		c.Header("Cache-Control", "public, max-age=31536000")
		return c.SendBytes(icon)
	}
}

// ==================== Logger ====================

type LoggerConfig struct {
	Output func(line string)
}

// LoggerWithConfig logs HTTP method, path, status, and duration with custom output sink (Fiber parity).
func LoggerWithConfig(cfg ...LoggerConfig) kilatgo.Middleware {
	out := func(line string) { log.Println(line) }
	if len(cfg) > 0 && cfg[0].Output != nil {
		out = cfg[0].Output
	}
	return func(c *kilatgo.Ctx) error {
		start := time.Now()
		err := c.Next()
		out(fmt.Sprintf("[KilatGo] %d | %10s | %s %s", c.ResponseStatus(), time.Since(start), c.Method(), c.Path()))
		return err
	}
}

// ==================== Adaptor (net/http interop) ====================

// HTTPHandler converts a standard net/http.Handler into a KilatGo Handler (Fiber adaptor parity).
func HTTPHandler(h http.Handler) kilatgo.Handler {
	return func(c *kilatgo.Ctx) error {
		h.ServeHTTP(c.Writer, c.Request)
		return nil
	}
}

// HTTPHandlerFunc converts a standard http.HandlerFunc into a KilatGo Handler.
func HTTPHandlerFunc(h http.HandlerFunc) kilatgo.Handler {
	return func(c *kilatgo.Ctx) error {
		h(c.Writer, c.Request)
		return nil
	}
}
