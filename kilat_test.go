package kilatgo_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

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

	// 4. POST JSON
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

	// 5. 404 Not Found
	req = httptest.NewRequest(http.MethodGet, "/missing", nil)
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Fatalf("GET /missing got %d, want 404", rec.Code)
	}
}

func TestMiddlewareChain(t *testing.T) {
	app := kilatgo.New()
	app.Use(middleware.CORS())
	app.Use(func(c *kilatgo.Ctx) error {
		c.Set("role", "admin")
		return c.Next()
	})

	app.GET("/html", func(c *kilatgo.Ctx) error {
		role, _ := c.Get("role")
		return c.HTML(http.StatusOK, "<h1>"+role.(string)+"</h1>")
	})

	req := httptest.NewRequest(http.MethodGet, "/html", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK || rec.Body.String() != "<h1>admin</h1>" {
		t.Fatalf("unexpected response: %d %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("missing CORS header")
	}
}
