package kilatgo_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/middleware"
)

func TestKilatGoV012FullParity(t *testing.T) {
	secret := "kilatgo-jwt-secret"
	app := kilatgo.New(kilatgo.Config{AppName: "ParityAPI", Immutable: true})
	app.Use(middleware.Metrics())

	app.GET("/users/:id", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"id": c.Param("id")})
	})
	app.GET("/problem", func(c *kilatgo.Ctx) error {
		return kilatgo.NewProblem(http.StatusUnprocessableEntity, "Validation Error", "email is required")
	})
	app.GET("/secure", func(c *kilatgo.Ctx) error {
		claims := c.Locals("user").(map[string]any)
		return c.JSON(http.StatusOK, kilatgo.Map{"sub": claims["sub"]})
	}, middleware.JWT(middleware.JWTConfig{Secret: secret}))
	app.Swagger("ParityAPI", "0.1.2")

	// 1. RFC 7807 ProblemDetail
	rp, _ := app.Test(httptest.NewRequest("GET", "/problem", nil))
	if rp.StatusCode != http.StatusUnprocessableEntity || !strings.Contains(rp.Header.Get("Content-Type"), "application/problem+json") {
		t.Fatalf("expected 422 application/problem+json, got %d %s", rp.StatusCode, rp.Header.Get("Content-Type"))
	}
	var pd kilatgo.ProblemDetail
	_ = json.NewDecoder(rp.Body).Decode(&pd)
	if pd.Status != 422 || pd.Detail != "email is required" || pd.Instance != "/problem" {
		t.Fatalf("unexpected ProblemDetail: %+v", pd)
	}

	// 2. Zero-dep HS256 JWT (401 -> 200)
	rNoJwt, _ := app.Test(httptest.NewRequest("GET", "/secure", nil))
	if rNoJwt.StatusCode != 401 {
		t.Fatalf("expected 401 without JWT, got %d", rNoJwt.StatusCode)
	}
	tok, err := middleware.SignJWT(map[string]any{"sub": "u42"}, secret, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	reqOk := httptest.NewRequest("GET", "/secure", nil)
	reqOk.Header.Set("Authorization", "Bearer "+tok)
	rOk, _ := app.Test(reqOk)
	if rOk.StatusCode != 200 {
		t.Fatalf("expected 200 with valid JWT, got %d", rOk.StatusCode)
	}

	// 3. OpenAPI /openapi.json & /docs
	rOa, _ := app.Test(httptest.NewRequest("GET", "/openapi.json", nil))
	oaBytes, _ := io.ReadAll(rOa.Body)
	if rOa.StatusCode != 200 || !strings.Contains(string(oaBytes), "/users/{id}") {
		t.Fatalf("unexpected /openapi.json: %d %s", rOa.StatusCode, string(oaBytes))
	}
	rDocs, _ := app.Test(httptest.NewRequest("GET", "/docs", nil))
	if rDocs.StatusCode != 200 {
		t.Fatalf("expected 200 on /docs, got %d", rDocs.StatusCode)
	}

	// 4. Prometheus /metrics
	_, _ = app.Test(httptest.NewRequest("GET", "/users/7", nil))
	rMet, _ := app.Test(httptest.NewRequest("GET", "/metrics", nil))
	metBytes, _ := io.ReadAll(rMet.Body)
	if rMet.StatusCode != 200 || !strings.Contains(string(metBytes), "kilat_http_requests_total") {
		t.Fatalf("unexpected /metrics: %d %s", rMet.StatusCode, string(metBytes))
	}
}
