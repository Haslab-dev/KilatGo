package middleware

import (
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/Haslab-dev/kilatgo"
)

// CORSConfig configures the CORS middleware.
type CORSConfig struct {
	AllowOrigins string
	AllowMethods string
	AllowHeaders string
}

// CORS returns a middleware that sets Cross-Origin Resource Sharing headers.
func CORS(cfg ...CORSConfig) kilatgo.Middleware {
	c := CORSConfig{
		AllowOrigins: "*",
		AllowMethods: "GET, POST, PUT, DELETE, PATCH, OPTIONS",
		AllowHeaders: "Content-Type, Authorization",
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
	}

	return func(ctx *kilatgo.Ctx) error {
		ctx.Header("Access-Control-Allow-Origin", c.AllowOrigins)
		ctx.Header("Access-Control-Allow-Methods", c.AllowMethods)
		ctx.Header("Access-Control-Allow-Headers", c.AllowHeaders)

		if strings.EqualFold(ctx.Request.Method, http.MethodOptions) {
			ctx.Status(http.StatusNoContent)
			return nil
		}
		return ctx.Next()
	}
}

// Logger logs incoming HTTP requests and their duration.
func Logger() kilatgo.Middleware {
	return func(ctx *kilatgo.Ctx) error {
		start := time.Now()
		err := ctx.Next()
		log.Printf("%s %s (%s)", ctx.Request.Method, ctx.Request.URL.Path, time.Since(start))
		return err
	}
}
