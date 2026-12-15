package middleware

import (
	"context"
	"net/http"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// Timeout attaches a deadline context to the request and returns 408 if it expires.
func Timeout(d time.Duration) kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		ctx, cancel := context.WithTimeout(c.Request.Context(), d)
		defer cancel()
		c.Request = c.Request.WithContext(ctx)

		done := make(chan error, 1)
		go func() {
			done <- c.Next()
		}()

		select {
		case err := <-done:
			return err
		case <-ctx.Done():
			return c.JSON(http.StatusRequestTimeout, map[string]string{
				"error": "Request Timeout",
			})
		}
	}
}
