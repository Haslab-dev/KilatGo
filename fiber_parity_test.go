package kilatgo_test

import (
	"bufio"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Haslab-dev/kilatgo"
	"github.com/Haslab-dev/kilatgo/middleware"
)

func TestFiberV3BindAndAppHelpers(t *testing.T) {
	app := kilatgo.New()

	type ReqInput struct {
		ID      int    `uri:"id"`
		Page    int    `query:"page"`
		Active  bool   `query:"active"`
		Token   string `header:"X-Token"`
		Session string `cookie:"sid"`
		Name    string `json:"name"`
	}

	app.Route("/api", func(r *kilatgo.Group) {
		r.POST("/users/:id", func(c *kilatgo.Ctx) error {
			var in ReqInput
			if err := c.Bind().All(&in); err != nil {
				return kilatgo.NewError(http.StatusBadRequest, err.Error())
			}
			return c.JSON(http.StatusOK, in)
		})
	})

	app.Add([]string{"GET", "POST"}, "/multi", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"method": c.Method()})
	})

	app.GET("/err", func(c *kilatgo.Ctx) error {
		return kilatgo.NewError(http.StatusTeapot, "short and stout")
	})

	app.GET("/stream", func(c *kilatgo.Ctx) error {
		c.Header("Content-Type", "text/event-stream")
		return c.SendStreamWriter(func(w *bufio.Writer) {
			_, _ = w.WriteString("data: hello\n\n")
		})
	})

	// Test unified c.Bind().All via app.Test()
	req := httptest.NewRequest("POST", "/api/users/42?page=3&active=true", strings.NewReader(`{"name":"kilat"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Token", "tok-123")
	req.AddCookie(&http.Cookie{Name: "sid", Value: "sess-99"})
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test failed: %v", err)
	}
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var got ReqInput
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got.ID != 42 || got.Page != 3 || !got.Active || got.Token != "tok-123" || got.Session != "sess-99" || got.Name != "kilat" {
		t.Fatalf("unexpected bound struct: %+v", got)
	}

	// Test NewError -> 418
	errResp, _ := app.Test(httptest.NewRequest("GET", "/err", nil))
	if errResp.StatusCode != http.StatusTeapot {
		t.Fatalf("expected 418, got %d", errResp.StatusCode)
	}

	// Test Add multi-method
	for _, m := range []string{"GET", "POST"} {
		r, _ := app.Test(httptest.NewRequest(m, "/multi", nil))
		if r.StatusCode != 200 {
			t.Fatalf("expected 200 for %s /multi, got %d", m, r.StatusCode)
		}
	}

	// Test SendStreamWriter
	sResp, _ := app.Test(httptest.NewRequest("GET", "/stream", nil))
	b, _ := io.ReadAll(sResp.Body)
	if !strings.Contains(string(b), "data: hello") {
		t.Fatalf("unexpected stream body: %s", string(b))
	}

	if app.HandlersCount() < 4 || len(app.Stack()) == 0 {
		t.Fatalf("expected HandlersCount >= 4 and non-empty Stack")
	}
}

func TestFiberCompatMiddlewares(t *testing.T) {
	var logs []string
	app := kilatgo.New()
	app.Use(middleware.LoggerWithConfig(middleware.LoggerConfig{Output: func(line string) { logs = append(logs, line) }}))
	app.Use(middleware.Helmet(middleware.HelmetConfig{HSTSMaxAge: 31536000}))
	app.Use(middleware.Healthcheck())
	app.Use(middleware.Favicon())

	hits := 0
	app.GET("/cached", func(c *kilatgo.Ctx) error {
		hits++
		return c.JSON(http.StatusOK, kilatgo.Map{"hits": hits})
	}, middleware.Cache(middleware.CacheConfig{Expiration: 5 * time.Second}))

	app.GET("/etag", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, "etag-payload")
	}, middleware.ETag(true))

	app.GET("/basic", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"user": c.Locals("username")})
	}, middleware.BasicAuth(middleware.BasicAuthConfig{Users: map[string]string{"admin": "secret"}}))

	app.GET("/key", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"token": c.Locals("token")})
	}, middleware.KeyAuth(middleware.KeyAuthConfig{
		Validator: func(c *kilatgo.Ctx, key string) (bool, error) { return key == "k-123", nil },
	}))

	app.GET("/std", middleware.HTTPHandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusAccepted)
		_, _ = w.Write([]byte("from-stdlib"))
	}))

	// Healthcheck & Favicon
	rLive, _ := app.Test(httptest.NewRequest("GET", "/livez", nil))
	if rLive.StatusCode != 200 {
		t.Fatalf("expected /livez 200, got %d", rLive.StatusCode)
	}
	if rLive.Header.Get("X-Frame-Options") != "SAMEORIGIN" || !strings.Contains(rLive.Header.Get("Strict-Transport-Security"), "max-age=31536000") {
		t.Fatalf("missing Helmet headers: %v", rLive.Header)
	}
	rFav, _ := app.Test(httptest.NewRequest("GET", "/favicon.ico", nil))
	if rFav.StatusCode != 204 {
		t.Fatalf("expected /favicon.ico 204, got %d", rFav.StatusCode)
	}

	// Cache HIT on second request
	rC1, _ := app.Test(httptest.NewRequest("GET", "/cached", nil))
	rC2, _ := app.Test(httptest.NewRequest("GET", "/cached", nil))
	if rC1.Header.Get("X-Cache") != "MISS" || rC2.Header.Get("X-Cache") != "HIT" || hits != 1 {
		t.Fatalf("cache failed: h1=%s h2=%s hits=%d", rC1.Header.Get("X-Cache"), rC2.Header.Get("X-Cache"), hits)
	}

	// ETag 200 then 304
	rE1, _ := app.Test(httptest.NewRequest("GET", "/etag", nil))
	tag := rE1.Header.Get("ETag")
	if tag == "" || !strings.HasPrefix(tag, "W/") {
		t.Fatalf("expected weak ETag, got %q", tag)
	}
	reqE2 := httptest.NewRequest("GET", "/etag", nil)
	reqE2.Header.Set("If-None-Match", tag)
	rE2, _ := app.Test(reqE2)
	if rE2.StatusCode != http.StatusNotModified {
		t.Fatalf("expected 304, got %d", rE2.StatusCode)
	}

	// BasicAuth 401 -> 200
	rB1, _ := app.Test(httptest.NewRequest("GET", "/basic", nil))
	if rB1.StatusCode != 401 {
		t.Fatalf("expected 401, got %d", rB1.StatusCode)
	}
	reqB2 := httptest.NewRequest("GET", "/basic", nil)
	reqB2.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte("admin:secret")))
	rB2, _ := app.Test(reqB2)
	if rB2.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", rB2.StatusCode)
	}

	// KeyAuth
	reqK := httptest.NewRequest("GET", "/key", nil)
	reqK.Header.Set("Authorization", "Bearer k-123")
	rK, _ := app.Test(reqK)
	if rK.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", rK.StatusCode)
	}

	// Adaptor
	rStd, _ := app.Test(httptest.NewRequest("GET", "/std", nil))
	if rStd.StatusCode != http.StatusAccepted {
		t.Fatalf("expected 202, got %d", rStd.StatusCode)
	}
	if len(logs) == 0 {
		t.Fatalf("expected logger output")
	}
}
