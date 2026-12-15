package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"strings"
	"sync"

	"github.com/Haslab-dev/KilatGo"
)

type gzipResponseWriter struct {
	http.ResponseWriter
	gw *gzip.Writer
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	return g.gw.Write(b)
}

var gzipPool = sync.Pool{
	New: func() any {
		return gzip.NewWriter(io.Discard)
	},
}

// Compress gzips responses when the client sends Accept-Encoding: gzip.
func Compress() kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		if !strings.Contains(c.GetHeader("Accept-Encoding"), "gzip") {
			return c.Next()
		}
		c.Header("Content-Encoding", "gzip")
		c.Append("Vary", "Accept-Encoding")

		gw := gzipPool.Get().(*gzip.Writer)
		origWriter := c.Writer
		gw.Reset(origWriter)

		c.Writer = &gzipResponseWriter{
			ResponseWriter: origWriter,
			gw:             gw,
		}
		defer func() {
			_ = gw.Close()
			gzipPool.Put(gw)
			c.Writer = origWriter
		}()

		return c.Next()
	}
}
