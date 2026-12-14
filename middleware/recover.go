package middleware

import (
	"fmt"
	"log"
	"net/http"

	"github.com/Haslab-dev/kilatgo"
)

// Recover recovers from panics in downstream handlers/middlewares and returns HTTP 500.
func Recover() kilatgo.Middleware {
	return func(c *kilatgo.Ctx) (err error) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[KilatGo Recover] panic: %v", r)
				err = fmt.Errorf("internal server error: %v", r)
				_ = c.JSON(http.StatusInternalServerError, map[string]string{
					"error": "Internal Server Error",
				})
				err = nil
			}
		}()
		return c.Next()
	}
}
