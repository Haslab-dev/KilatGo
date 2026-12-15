package middleware

import (
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// CORSConfig configures the CORS middleware.
type CORSConfig struct {
	AllowOrigins     string
	AllowMethods     string
	AllowHeaders     string
	ExposeHeaders    string
	AllowCredentials bool
	MaxAge           int
}

// CORS returns a middleware that sets Cross-Origin Resource Sharing headers.
func CORS(cfg ...CORSConfig) kilatgo.Middleware {
	c := CORSConfig{
		AllowOrigins: "*",
		AllowMethods: "GET, POST, PUT, DELETE, PATCH, OPTIONS, HEAD",
		AllowHeaders: "Content-Type, Authorization, X-Request-ID",
	}
	if len(cfg) > 0 {
		if cfg[0].AllowOrigins != "" {
			c.AllowOrigins = cfg[0].AllowOrigins
		}
		if cfg[0].AllowMethods != "" {
			c.AllowMethods = cfg[0].AllowMethods
		}
		if cfg[0].AllowHeaders != "" {
			c.AllowHeaders = cfg[0].AllowHeaders
		}
		c.ExposeHeaders = cfg[0].ExposeHeaders
		c.AllowCredentials = cfg[0].AllowCredentials
		c.MaxAge = cfg[0].MaxAge
	}

	maxAgeStr := ""
	if c.MaxAge > 0 {
		maxAgeStr = fmt.Sprintf("%d", c.MaxAge)
	}

	return func(ctx *kilatgo.Ctx) error {
		ctx.Header("Access-Control-Allow-Origin", c.AllowOrigins)
		ctx.Header("Access-Control-Allow-Methods", c.AllowMethods)
		ctx.Header("Access-Control-Allow-Headers", c.AllowHeaders)
		if c.ExposeHeaders != "" {
			ctx.Header("Access-Control-Expose-Headers", c.ExposeHeaders)
		}
		if c.AllowCredentials {
			ctx.Header("Access-Control-Allow-Credentials", "true")
		}
		if maxAgeStr != "" {
			ctx.Header("Access-Control-Max-Age", maxAgeStr)
		}

		if strings.EqualFold(ctx.Request.Method, http.MethodOptions) {
			return ctx.SendStatus(http.StatusNoContent)
		}
		return ctx.Next()
	}
}

// Logger logs incoming HTTP requests, response status, and latency.
func Logger() kilatgo.Middleware {
	return func(ctx *kilatgo.Ctx) error {
		start := time.Now()
		err := ctx.Next()
		log.Printf("%d | %s %s (%s)", ctx.ResponseStatus(), ctx.Request.Method, ctx.Request.URL.Path, time.Since(start))
		return err
	}
}
