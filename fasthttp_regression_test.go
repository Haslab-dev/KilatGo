package kilatgo_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/middleware"
)

func TestFastHTTPModeMiddlewaresBodyParserAndTrieBacktracking(t *testing.T) {
	app := kilatgo.New(kilatgo.Config{DisableStartupMessage: true})
	app.Use(middleware.Recover(), middleware.Logger(), middleware.CORS(), middleware.RequestID())

	// Mix static, nested param, root param /:slug, and wildcard /admin/*
	app.GET("/", func(c *kilatgo.Ctx) error {
		return c.Text(http.StatusOK, "home")
	})
	app.GET("/category/:name", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"category": c.Param("name")})
	})
	app.GET("/admin/*", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{"admin": c.Param("*")})
	})
	app.GET("/:slug", func(c *kilatgo.Ctx) error {
		return c.JSON(http.StatusOK, kilatgo.Map{
			"slug":   c.Param("slug"),
			"cookie": c.Cookie("sid"),
		})
	})
	app.POST("/posts", func(c *kilatgo.Ctx) error {
		var body map[string]any
		if err := c.BodyParser(&body); err != nil {
			return kilatgo.NewError(http.StatusBadRequest, err.Error())
		}
		c.SetCookie(&http.Cookie{Name: "created", Value: "yes", Path: "/"})
		return c.JSON(http.StatusCreated, body)
	})
	app.GET("/go-home", func(c *kilatgo.Ctx) error {
		return c.Redirect(http.StatusFound, "/")
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		_ = app.ListenWithShutdown(ctx, "127.0.0.1:18991", time.Second)
	}()

	// Wait for fasthttp server
	base := "http://127.0.0.1:18991"
	for i := 0; i < 30; i++ {
		if r, err := http.Get(base + "/"); err == nil {
			_ = r.Body.Close()
			break
		}
		time.Sleep(25 * time.Millisecond)
	}

	// 1. CORS preflight OPTIONS in fastMode (previously panicked on nil ctx.Request)
	optReq, _ := http.NewRequest("OPTIONS", base+"/posts", nil)
	optRes, err := http.DefaultClient.Do(optReq)
	if err != nil {
		t.Fatalf("OPTIONS failed: %v", err)
	}
	_ = optRes.Body.Close()
	if optRes.StatusCode != http.StatusNoContent || optRes.Header.Get("Access-Control-Allow-Origin") != "*" {
		t.Fatalf("unexpected OPTIONS response: status=%d headers=%v", optRes.StatusCode, optRes.Header)
	}

	// 2. POST BodyParser + SetCookie in fastMode
	postRes, err := http.Post(base+"/posts", "application/json", strings.NewReader(`{"title":"hello-kilatgo"}`))
	if err != nil {
		t.Fatalf("POST /posts failed: %v", err)
	}
	var postBody map[string]any
	_ = json.NewDecoder(postRes.Body).Decode(&postBody)
	_ = postRes.Body.Close()
	if postRes.StatusCode != http.StatusCreated || postBody["title"] != "hello-kilatgo" {
		t.Fatalf("unexpected POST /posts: status=%d body=%v", postRes.StatusCode, postBody)
	}
	if !strings.Contains(postRes.Header.Get("Set-Cookie"), "created=yes") {
		t.Fatalf("expected Set-Cookie header, got %v", postRes.Header)
	}

	// 3. Root param /:slug (e.g. /hello-kilatgo AND backtracking from /category -> /:slug!)
	for _, slug := range []string{"hello-kilatgo", "category"} {
		req, _ := http.NewRequest("GET", base+"/"+slug, nil)
		req.Header.Set("Cookie", "sid=s123")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("GET /%s failed: %v", slug, err)
		}
		var got map[string]string
		_ = json.NewDecoder(res.Body).Decode(&got)
		_ = res.Body.Close()
		if res.StatusCode != 200 || got["slug"] != slug || got["cookie"] != "s123" {
			t.Fatalf("GET /%s failed: status=%d got=%v", slug, res.StatusCode, got)
		}
	}

	// 4. Nested param /category/news & wildcard /admin/posts/edit
	rCat, _ := http.Get(base + "/category/news")
	bCat, _ := io.ReadAll(rCat.Body)
	_ = rCat.Body.Close()
	if rCat.StatusCode != 200 || !strings.Contains(string(bCat), `"news"`) {
		t.Fatalf("GET /category/news failed: %d %s", rCat.StatusCode, string(bCat))
	}

	rAdm, _ := http.Get(base + "/admin/posts/edit")
	bAdm, _ := io.ReadAll(rAdm.Body)
	_ = rAdm.Body.Close()
	if rAdm.StatusCode != 200 || !strings.Contains(string(bAdm), `"posts/edit"`) {
		t.Fatalf("GET /admin/posts/edit failed: %d %s", rAdm.StatusCode, string(bAdm))
	}
}
