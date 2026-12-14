package middleware

import (
	"crypto/rand"
	"encoding/hex"

	"github.com/Haslab-dev/kilatgo"
)

// RequestID attaches an X-Request-ID header if missing and stores it in c.Locals("requestid").
func RequestID() kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		id := c.GetHeader("X-Request-ID")
		if id == "" {
			var b [16]byte
			_, _ = rand.Read(b[:])
			id = hex.EncodeToString(b[:])
		}
		c.Set("requestid", id)
		c.Header("X-Request-ID", id)
		return c.Next()
	}
}
