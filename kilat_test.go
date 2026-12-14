package kilatgo_test

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Haslab-dev/kilatgo"
	"github.com/Haslab-dev/kilatgo/middleware"
)

func TestStaticAndDynamicRoutes(t *testing.T) {
	app := kilatgo.New()

	app.GET("/", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, "Hi")
	})

	app.GET("/json", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, map[string]string{"message": "Hello, World!"})
	})

	app.GET("/id/:id", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, c.Param("id")+" "+c.Query("name"))
	})

	app.GET("/users/[slug]", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, "user:"+c.Param("slug"))
	})

	app.GET("/files/*filepath", func(c *kilatgo.Ctx) error {
		return c.SendString("file:" + c.Params("filepath"))
	})

	app.POST("/json", func(c *kilatgo.Ctx) error {
		var payload map[string]any
		if err := c.BindJSON(&payload); err != nil {
			return err
		}
		return c.JSON(http.StatusOK, payload)
	})

	// 1. Static text
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "Hi" {
		t.Fatalf("GET / got %d %q", rec.Code, rec.Body.String())
	}

	// 2. Dynamic :id + query
	req = httptest.NewRequest(http.MethodGet, "/id/123?name=kilat", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "123 kilat" {
		t.Fatalf("GET /id/123?name=kilat got %d %q", rec.Code, rec.Body.String())
	}

	// 3. Bracket syntax [slug]
	req = httptest.NewRequest(http.MethodGet, "/users/hasdev", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "user:hasdev" {
		t.Fatalf("GET /users/hasdev got %d %q", rec.Code, rec.Body.String())
	}

	// 4. Wildcard *filepath
	req = httptest.NewRequest(http.MethodGet, "/files/docs/intro.md", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "file:docs/intro.md" {
		t.Fatalf("GET /files/docs/intro.md got %d %q", rec.Code, rec.Body.String())
	}

	// 5. POST JSON
	body := bytes.NewBufferString(`{"hello":"world"}`)
	req = httptest.NewRequest(http.MethodPost, "/json", body)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /json got %d", rec.Code)
	}
	var got map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil || got["hello"] != "world" {
		t.Fatalf("POST /json unexpected body: %s", rec.Body.String())
	}

	// 6. 404 Not Found
	req = httptest.NewRequest(http.MethodGet, "/missing", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /missing got %d, want 404", rec.Code)
	}
}

func TestGroupsAndFiberParityCtx(t *testing.T) {
	app := kilatgo.New(kilatgo.Config{
		ServerHeader: "KilatGo/1.0",
		BodyLimit:    1024,
	})

	api := app.Group("/api", func(c *kilatgo.Ctx) error {
		c.Locals("api", "true")
		return c.Next()
	})
	v1 := api.Group("/v1")

	v1.GET("/items/:id", func(c *kilatgo.Ctx) error {
		id, err := c.ParamsInt("id")
		if err != nil {
			return c.Status(http.StatusBadRequest).SendString("bad id")
		}
		limit := c.QueryInt("limit", 10)
		active := c.QueryBool("active", false)
		return c.JSON(http.StatusOK, map[string]any{
			"id":     id,
			"limit":  limit,
			"active": active,
			"api":    c.Locals("api"),
		})
	})

	v1.POST("/form", func(c *kilatgo.Ctx) error {
		var form map[string]string
		if err := c.BodyParser(&form); err != nil {
			return err
		}
		c.SetCookie(&http.Cookie{Name: "session", Value: form["user"], Path: "/"})
		return c.Status(http.StatusCreated).SendString("ok:" + form["user"])
	})

	// Test nested group + ParamsInt + QueryInt + QueryBool + ServerHeader
	req := httptest.NewRequest(http.MethodGet, "/api/v1/items/42?limit=25&active=true", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Server") != "KilatGo/1.0" {
		t.Fatalf("unexpected status/server: %d %q", rec.Code, rec.Header().Get("Server"))
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["id"] != float64(42) || resp["limit"] != float64(25) || resp["active"] != true || resp["api"] != "true" {
		t.Fatalf("unexpected response: %+v", resp)
	}

	// Test form BodyParser + Cookie
	req = httptest.NewRequest(http.MethodPost, "/api/v1/form", strings.NewReader("user=budi"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusCreated || rec.Body.String() != "ok:budi" {
		t.Fatalf("form got %d %q", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Header().Get("Set-Cookie"), "session=budi") {
		t.Fatalf("expected Set-Cookie header, got %q", rec.Header().Get("Set-Cookie"))
	}
}

func TestStaticServingAndProductionMiddlewares(t *testing.T) {
	tmpDir := t.TempDir()
	_ = os.WriteFile(filepath.Join(tmpDir, "hello.txt"), []byte("hello static kilatgo"), 0644)

	app := kilatgo.New()
	app.Use(
		middleware.Recover(),
		middleware.RequestID(),
		middleware.CORS(),
		middleware.RateLimiter(middleware.RateLimitConfig{Max: 2, Expiration: time.Minute}),
		middleware.Compress(),
	)

	app.Static("/public", tmpDir)

	app.GET("/panic", func(c *kilatgo.Ctx) error {
		panic("boom")
	})

	app.GET("/ok", func(c *kilatgo.Ctx) error {
		return c.SendString("compressed-hello")
	})

	// 1. Recover middleware
	req := httptest.NewRequest(http.MethodGet, "/panic", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 from Recover, got %d", rec.Code)
	}
	if rec.Header().Get("X-Request-ID") == "" {
		t.Fatalf("expected X-Request-ID header")
	}

	// 2. Compress + RateLimiter (2nd request from same IP succeeds)
	req = httptest.NewRequest(http.MethodGet, "/ok", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	req.Header.Set("Accept-Encoding", "gzip")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip 200, got %d %q", rec.Code, rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatal(err)
	}
	uncompressed, _ := io.ReadAll(gr)
	if string(uncompressed) != "compressed-hello" {
		t.Fatalf("unexpected gzip body: %q", string(uncompressed))
	}

	// 3. RateLimiter blocks 3rd request from same IP
	req = httptest.NewRequest(http.MethodGet, "/ok", nil)
	req.RemoteAddr = "10.0.0.1:1234"
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected 429 Too Many Requests, got %d", rec.Code)
	}

	// 4. Static file serving from different IP
	req = httptest.NewRequest(http.MethodGet, "/public/hello.txt", nil)
	req.RemoteAddr = "10.0.0.2:1234"
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || rec.Body.String() != "hello static kilatgo" {
		t.Fatalf("static file got %d %q", rec.Code, rec.Body.String())
	}
}
