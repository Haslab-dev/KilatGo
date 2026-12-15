package kilatgo_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/middleware"
)

func TestKilatGoV020PolyglotResilienceAndRange(t *testing.T) {
	var logs []string
	cb := middleware.NewCircuitBreaker(2, 50*time.Millisecond)
	app := kilatgo.New()
	app.Use(
		middleware.TraceContext(),
		middleware.StructuredLogger(middleware.StructuredLoggerConfig{
			Output: func(line string) { logs = append(logs, line) },
		}),
		middleware.ConcurrencyLimiter(middleware.ConcurrencyLimiterConfig{MaxInFlight: 10, RetryAfter: 2}),
	)

	orderHits := 0
	app.POST("/orders", func(c *kilatgo.Ctx) error {
		orderHits++
		return c.JSON(http.StatusCreated, kilatgo.Map{"order_num": orderHits})
	}, middleware.Idempotency())

	app.GET("/v1/legacy", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"ok": true})
	}, middleware.Deprecation(middleware.DeprecationConfig{
		Sunset:        time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC),
		SuccessorLink: "/v2/modern",
	}))

	failUpstream := true
	app.GET("/upstream", func(c *kilatgo.Ctx) error {
		if failUpstream {
			return kilatgo.NewProblem(http.StatusBadGateway, "Bad Gateway", "down")
		}
		return c.Text(http.StatusOK, "up")
	}, cb.Middleware())

	// 1. W3C Trace Context propagation + Structured JSON PII-redacted logging
	req := httptest.NewRequest("GET", "/v1/legacy", nil)
	req.Header.Set("traceparent", "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01")
	req.Header.Set("Authorization", "Bearer super-secret-token")
	res, _ := app.Test(req)
	tp := res.Header.Get("traceparent")
	if !strings.HasPrefix(tp, "00-4bf92f3577b34da6a3ce929d0e0e4736-") {
		t.Fatalf("expected trace_id propagation, got %q", tp)
	}
	if res.Header.Get("Deprecation") != "true" || !strings.Contains(res.Header.Get("Sunset"), "2027") || !strings.Contains(res.Header.Get("Link"), `rel="successor-version"`) {
		t.Fatalf("missing RFC 8594 headers: %v", res.Header)
	}
	if len(logs) == 0 || strings.Contains(logs[0], "super-secret-token") || !strings.Contains(logs[0], "[REDACTED]") {
		t.Fatalf("expected PII-redacted JSON log, got %v", logs)
	}

	// 2. Idempotency-Key replay
	r1 := httptest.NewRequest("POST", "/orders", strings.NewReader(`{}`))
	r1.Header.Set("Idempotency-Key", "ord-123")
	res1, _ := app.Test(r1)
	if res1.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", res1.StatusCode)
	}
	r2 := httptest.NewRequest("POST", "/orders", strings.NewReader(`{}`))
	r2.Header.Set("Idempotency-Key", "ord-123")
	res2, _ := app.Test(r2)
	if res2.Header.Get("Idempotency-Replayed") != "true" || orderHits != 1 {
		t.Fatalf("expected idempotent replay, replayed=%q hits=%d", res2.Header.Get("Idempotency-Replayed"), orderHits)
	}
	var body2 map[string]float64
	_ = json.NewDecoder(res2.Body).Decode(&body2)
	if body2["order_num"] != 1 {
		t.Fatalf("unexpected replayed body: %v", body2)
	}

	// 3. Circuit Breaker opens after 2 failures -> 503 fast-fail, then half-open recovery
	_, _ = app.Test(httptest.NewRequest("GET", "/upstream", nil))
	_, _ = app.Test(httptest.NewRequest("GET", "/upstream", nil))
	rOpen, _ := app.Test(httptest.NewRequest("GET", "/upstream", nil))
	if rOpen.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when circuit open, got %d", rOpen.StatusCode)
	}
	time.Sleep(60 * time.Millisecond)
	failUpstream = false
	rRec, _ := app.Test(httptest.NewRequest("GET", "/upstream", nil))
	if rRec.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 after half-open recovery, got %d", rRec.StatusCode)
	}

	// 4. Byte-Range 206 Partial Content via Static
	tmpDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmpDir, "sample.txt"), []byte("0123456789abcdef"), 0o644)
	app.Static("/files", tmpDir)
	rRange := httptest.NewRequest("GET", "/files/sample.txt", nil)
	rRange.Header.Set("Range", "bytes=0-3")
	resRange, _ := app.Test(rRange)
	bRange, _ := io.ReadAll(resRange.Body)
	if resRange.StatusCode != http.StatusPartialContent || string(bRange) != "0123" {
		t.Fatalf("expected 206 '0123', got %d %q", resRange.StatusCode, string(bRange))
	}
}
