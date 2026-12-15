package middleware

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// MetricsConfig configures the Prometheus-compatible /metrics middleware.
type MetricsConfig struct {
	Path string // default "/metrics"
}

type metricKey struct {
	method string
	path   string
	status int
}

// Metrics exposes request counts and cumulative durations in Prometheus text exposition format.
func Metrics(cfg ...MetricsConfig) kilatgo.Middleware {
	metricsPath := "/metrics"
	if len(cfg) > 0 && cfg[0].Path != "" {
		metricsPath = cfg[0].Path
	}

	var mu sync.RWMutex
	counts := make(map[metricKey]uint64)
	durSums := make(map[metricKey]float64)

	return func(c *kilatgo.Ctx) error {
		if c.Method() == http.MethodGet && c.Path() == metricsPath {
			var sb strings.Builder
			sb.WriteString("# HELP kilat_http_requests_total Total HTTP requests processed\n")
			sb.WriteString("# TYPE kilat_http_requests_total counter\n")
			mu.RLock()
			for k, v := range counts {
				fmt.Fprintf(&sb, "kilat_http_requests_total{method=%q,path=%q,status=\"%d\"} %d\n", k.method, k.path, k.status, v)
			}
			sb.WriteString("# HELP kilat_http_request_duration_seconds_sum Total HTTP request duration in seconds\n")
			sb.WriteString("# TYPE kilat_http_request_duration_seconds_sum counter\n")
			for k, v := range durSums {
				fmt.Fprintf(&sb, "kilat_http_request_duration_seconds_sum{method=%q,path=%q,status=\"%d\"} %.6f\n", k.method, k.path, k.status, v)
			}
			mu.RUnlock()
			c.Header("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
			return c.SendString(sb.String())
		}

		start := time.Now()
		err := c.Next()
		elapsed := time.Since(start).Seconds()
		k := metricKey{method: c.Method(), path: c.Path(), status: c.ResponseStatus()}
		mu.Lock()
		counts[k]++
		durSums[k] += elapsed
		mu.Unlock()
		return err
	}
}
