package kilatgo

import "time"

// Config configures the KilatGo application and underlying HTTP server.
type Config struct {
	// AppName is used for informational purposes.
	AppName string
	// ServerHeader sets the "Server" response header if non-empty.
	ServerHeader string
	// ReadTimeout is the maximum duration for reading the entire request.
	ReadTimeout time.Duration
	// WriteTimeout is the maximum duration before timing out writes of the response.
	WriteTimeout time.Duration
	// IdleTimeout is the maximum amount of time to wait for the next request when keep-alives are enabled.
	IdleTimeout time.Duration
	// ReadHeaderTimeout is the amount of time allowed to read request headers.
	ReadHeaderTimeout time.Duration
	// BodyLimit sets the maximum allowed size for a request body in bytes (default: 4MB, -1 for unlimited).
	BodyLimit int64
	// Immutable copies all request strings/headers out of pooled buffers (Fiber Immutable parity).
	// Enable when storing c.Param()/c.Query()/c.GetHeader() values across goroutines.
	Immutable bool
	// DisableStartupMessage disables the startup banner log.
	DisableStartupMessage bool
	// ErrorHandler handles errors returned from handlers or middlewares.
	ErrorHandler func(c *Ctx, err error)
	// Views configures the template view engine (e.g. KilatView).
	Views ViewEngine
	// SigningKey is the default HMAC secret used by App.SignedURL.
	SigningKey string
}

// StaticConfig configures static file serving.
type StaticConfig struct {
	// Index is the default file served for directory requests (default: "index.html").
	Index string
	// CacheControl sets the Cache-Control header value (e.g. "public, max-age=3600").
	CacheControl string
	// Browse enables directory listing if index file is not found.
	Browse bool
}

func defaultConfig() Config {
	return Config{
		AppName:           "KilatGo",
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       120 * time.Second,
		ReadHeaderTimeout: 10 * time.Second,
		BodyLimit:         4 * 1024 * 1024, // 4MB
	}
}
