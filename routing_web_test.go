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

	"github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/view"
)

func doReq(t *testing.T, app *kilatgo.App, method, target string, body string, headers map[string]string) *http.Response {
	t.Helper()
	var rBody io.Reader
	if body != "" {
		rBody = strings.NewReader(body)
	}
	req := httptest.NewRequest(method, target, rBody)
	for k, v := range headers {
		if strings.EqualFold(k, "Host") {
			req.Host = v
		} else {
			req.Header.Set(k, v)
		}
	}
	resp, err := app.Test(req)
	if err != nil {
		t.Fatalf("app.Test(%s %s) error: %v", method, target, err)
	}
	return resp
}

func readBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(b)
}

func TestRouteConstraintsAndFluentBuilder(t *testing.T) {
	app := kilatgo.New()

	app.Get("/users/:id", func(c *kilatgo.Ctx) error {
		return c.SendString("num:" + c.Param("id"))
	}).Name("users.show").WhereNumber("id")

	app.Get("/tags/:slug", func(c *kilatgo.Ctx) error {
		return c.SendString("alpha:" + c.Param("slug"))
	}).WhereAlpha("slug")

	app.Get("/items/:uuid", func(c *kilatgo.Ctx) error {
		return c.SendString("uuid:" + c.Param("uuid"))
	}).WhereUuid("uuid")

	app.Get("/status/:state", func(c *kilatgo.Ctx) error {
		return c.SendString("in:" + c.Param("state"))
	}).WhereIn("state", []string{"open", "closed"})

	app.Get("/orders/:code", func(c *kilatgo.Ctx) error {
		return c.SendString("re:" + c.Param("code"))
	}).Where("code", `[A-Z]{2}-\d{4}`)

	// Valid cases
	if r := doReq(t, app, "GET", "/users/42", "", nil); r.StatusCode != 200 || readBody(t, r) != "num:42" {
		t.Fatalf("expected 200 num:42, got %d", r.StatusCode)
	}
	if r := doReq(t, app, "GET", "/tags/golang", "", nil); r.StatusCode != 200 || readBody(t, r) != "alpha:golang" {
		t.Fatalf("expected 200 alpha:golang, got %d", r.StatusCode)
	}
	if r := doReq(t, app, "GET", "/items/550e8400-e29b-41d4-a716-446655440000", "", nil); r.StatusCode != 200 {
		t.Fatalf("expected 200 for valid uuid, got %d", r.StatusCode)
	}
	if r := doReq(t, app, "GET", "/status/open", "", nil); r.StatusCode != 200 {
		t.Fatalf("expected 200 for WhereIn open, got %d", r.StatusCode)
	}
	if r := doReq(t, app, "GET", "/orders/AB-1234", "", nil); r.StatusCode != 200 {
		t.Fatalf("expected 200 for Where regex AB-1234, got %d", r.StatusCode)
	}

	// Invalid cases -> 404
	invalidPaths := []string{
		"/users/abc",
		"/tags/go123",
		"/items/not-a-uuid",
		"/status/pending",
		"/orders/ab-1234",
	}
	for _, p := range invalidPaths {
		if r := doReq(t, app, "GET", p, "", nil); r.StatusCode != 404 {
			t.Fatalf("expected 404 for invalid constraint path %s, got %d", p, r.StatusCode)
		}
	}
}

func TestNamedURLAndSignedURL(t *testing.T) {
	const secret = "super-secret-key"
	app := kilatgo.New(kilatgo.Config{SigningKey: secret})

	app.Get("/users/{id}/posts/{post_id}", func(c *kilatgo.Ctx) error {
		return c.SendString(c.Param("id") + ":" + c.Param("post_id"))
	}).Name("user.post")

	app.Get("/verify/:id", func(c *kilatgo.Ctx) error {
		return c.SendString("verified:" + c.Param("id"))
	}, kilatgo.SignedMiddleware(secret)).Name("verify")

	u, err := app.URL("user.post", map[string]any{
		"id":      7,
		"post_id": 99,
		"z":       "last",
		"a":       "first",
	})
	if err != nil {
		t.Fatalf("app.URL error: %v", err)
	}
	if u != "/users/7/posts/99?a=first&z=last" {
		t.Fatalf("unexpected URL: %s", u)
	}

	if _, err := app.URL("missing.route", nil); err == nil {
		t.Fatal("expected error for unknown route name")
	}
	if _, err := app.URL("user.post", map[string]any{"id": 7}); err == nil {
		t.Fatal("expected error for missing required parameter")
	}

	// Valid signed URL (using Config.SigningKey)
	signed, err := app.SignedURL("verify", map[string]any{"id": 42, "ref": "email"}, 5*time.Minute, "")
	if err != nil {
		t.Fatalf("SignedURL error: %v", err)
	}
	if r := doReq(t, app, "GET", signed, "", nil); r.StatusCode != 200 || readBody(t, r) != "verified:42" {
		t.Fatalf("expected 200 verified:42, got %d", r.StatusCode)
	}

	// Missing signature -> RFC 7807 403
	rMissing := doReq(t, app, "GET", "/verify/42", "", nil)
	if rMissing.StatusCode != 403 {
		t.Fatalf("expected 403 for missing signature, got %d", rMissing.StatusCode)
	}
	if ct := rMissing.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected application/problem+json, got %q", ct)
	}
	var pd kilatgo.ProblemDetail
	_ = json.Unmarshal([]byte(readBody(t, rMissing)), &pd)
	if pd.Status != 403 {
		t.Fatalf("expected ProblemDetail status 403, got %d", pd.Status)
	}

	// Tampered signature -> 403
	tampered := strings.Replace(signed, "/verify/42", "/verify/43", 1)
	if r := doReq(t, app, "GET", tampered, "", nil); r.StatusCode != 403 {
		t.Fatalf("expected 403 for tampered URL, got %d", r.StatusCode)
	}

	// Expired signature -> 403
	expired, err := app.SignedURL("verify", map[string]any{"id": 42}, -10*time.Second, secret)
	if err != nil {
		t.Fatalf("SignedURL expired error: %v", err)
	}
	if r := doReq(t, app, "GET", expired, "", nil); r.StatusCode != 403 {
		t.Fatalf("expected 403 for expired signed URL, got %d", r.StatusCode)
	}
}

func TestOptionalParams(t *testing.T) {
	app := kilatgo.New()
	app.Get("/users/{id?}", func(c *kilatgo.Ctx) error {
		id := c.Param("id")
		if id == "" {
			return c.SendString("all-users")
		}
		return c.SendString("user:" + id)
	}).Name("users.opt")

	if r := doReq(t, app, "GET", "/users", "", nil); r.StatusCode != 200 || readBody(t, r) != "all-users" {
		t.Fatalf("expected all-users, got %d", r.StatusCode)
	}
	if r := doReq(t, app, "GET", "/users/15", "", nil); r.StatusCode != 200 || readBody(t, r) != "user:15" {
		t.Fatalf("expected user:15, got %d", r.StatusCode)
	}

	u1, err := app.URL("users.opt", nil)
	if err != nil || u1 != "/users" {
		t.Fatalf("expected /users, got %q (%v)", u1, err)
	}
	u2, err := app.URL("users.opt", map[string]any{"id": 15})
	if err != nil || u2 != "/users/15" {
		t.Fatalf("expected /users/15, got %q (%v)", u2, err)
	}
}

type mockResourceCtrl struct{}

func (mockResourceCtrl) Index(c *kilatgo.Ctx) error   { return c.SendString("index") }
func (mockResourceCtrl) Create(c *kilatgo.Ctx) error  { return c.SendString("create") }
func (mockResourceCtrl) Store(c *kilatgo.Ctx) error   { return c.SendString("store") }
func (mockResourceCtrl) Show(c *kilatgo.Ctx) error    { return c.SendString("show:" + c.Param("id")) }
func (mockResourceCtrl) Edit(c *kilatgo.Ctx) error    { return c.SendString("edit:" + c.Param("id")) }
func (mockResourceCtrl) Update(c *kilatgo.Ctx) error  { return c.SendString("update:" + c.Param("id")) }
func (mockResourceCtrl) Destroy(c *kilatgo.Ctx) error { return c.SendString("destroy:" + c.Param("id")) }

func TestResourceAndAPIResource(t *testing.T) {
	app := kilatgo.New()
	app.Resource("/articles", mockResourceCtrl{})
	app.APIResource("/api/v1/comments", mockResourceCtrl{})

	if got := len(app.Routes()); got != 12 {
		t.Fatalf("expected 12 routes (7 + 5), got %d", got)
	}

	checks := []struct {
		method string
		path   string
		want   string
	}{
		{"GET", "/articles", "index"},
		{"GET", "/articles/create", "create"},
		{"POST", "/articles", "store"},
		{"GET", "/articles/5", "show:5"},
		{"GET", "/articles/5/edit", "edit:5"},
		{"PUT", "/articles/5", "update:5"},
		{"DELETE", "/articles/5", "destroy:5"},
		{"GET", "/api/v1/comments", "index"},
		{"POST", "/api/v1/comments", "store"},
		{"GET", "/api/v1/comments/9", "show:9"},
		{"PUT", "/api/v1/comments/9", "update:9"},
		{"DELETE", "/api/v1/comments/9", "destroy:9"},
	}
	for _, tc := range checks {
		r := doReq(t, app, tc.method, tc.path, "", nil)
		body := readBody(t, r)
		if r.StatusCode != 200 || body != tc.want {
			t.Fatalf("%s %s: expected 200 %q, got %d %q", tc.method, tc.path, tc.want, r.StatusCode, body)
		}
	}

	// Verify auto-named URLs
	if u, err := app.URL("articles.edit", map[string]any{"id": 12}); err != nil || u != "/articles/12/edit" {
		t.Fatalf("expected /articles/12/edit, got %q (%v)", u, err)
	}
	if u, err := app.URL("comments.show", map[string]any{"id": 3}); err != nil || u != "/api/v1/comments/3" {
		t.Fatalf("expected /api/v1/comments/3, got %q (%v)", u, err)
	}
}

func TestDomainRoutingAndRoutesInspection(t *testing.T) {
	app := kilatgo.New()
	app.Domain("{tenant}.example.com", func(g *kilatgo.DomainGroup) {
		g.Get("/dashboard", func(c *kilatgo.Ctx) error {
			return c.SendString(c.DomainParam("tenant") + "|" + c.Param("tenant"))
		}).Name("tenant.dash").WhereAlpha("tenant")
	})

	r := doReq(t, app, "GET", "/dashboard", "", map[string]string{"Host": "acme.example.com:8080"})
	if r.StatusCode != 200 || readBody(t, r) != "acme|acme" {
		t.Fatalf("expected 200 acme|acme, got %d", r.StatusCode)
	}

	// Non-matching host -> 404
	if r := doReq(t, app, "GET", "/dashboard", "", map[string]string{"Host": "other.org"}); r.StatusCode != 404 {
		t.Fatalf("expected 404 for non-matching host, got %d", r.StatusCode)
	}

	// Routes() inspection
	routes := app.Routes()
	if len(routes) != 1 {
		t.Fatalf("expected 1 route, got %d", len(routes))
	}
	if routes[0].Name != "tenant.dash" || routes[0].Domain != "{tenant}.example.com" || routes[0].Constraints["tenant"] != "alpha" {
		t.Fatalf("unexpected RouteInfo: %+v", routes[0])
	}
}

func TestMethodOverrideRedirectAndView(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "welcome.html"), []byte("<h1>Hello {{ name }}</h1>"), 0o644); err != nil {
		t.Fatal(err)
	}
	ve, err := view.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	app := kilatgo.New(kilatgo.Config{Views: ve})
	app.Use(kilatgo.MethodOverride())

	app.Put("/posts/:id", func(c *kilatgo.Ctx) error {
		return c.SendString("updated:" + c.Param("id"))
	})
	app.Delete("/posts/:id", func(c *kilatgo.Ctx) error {
		return c.SendString("deleted:" + c.Param("id"))
	})
	app.Redirect("/old", "/new", http.StatusMovedPermanently)
	app.View("/welcome", "welcome", map[string]any{"name": "KilatGo"})

	// Override via form _method
	rPut := doReq(t, app, "POST", "/posts/7", "_method=PUT", map[string]string{
		"Content-Type": "application/x-www-form-urlencoded",
	})
	if rPut.StatusCode != 200 || readBody(t, rPut) != "updated:7" {
		t.Fatalf("expected 200 updated:7, got %d", rPut.StatusCode)
	}

	// Override via X-HTTP-Method-Override header
	rDel := doReq(t, app, "POST", "/posts/7", "", map[string]string{
		"X-HTTP-Method-Override": "DELETE",
	})
	if rDel.StatusCode != 200 || readBody(t, rDel) != "deleted:7" {
		t.Fatalf("expected 200 deleted:7, got %d", rDel.StatusCode)
	}

	// Redirect
	rRedir := doReq(t, app, "GET", "/old", "", nil)
	if rRedir.StatusCode != http.StatusMovedPermanently || rRedir.Header.Get("Location") != "/new" {
		t.Fatalf("expected 301 Location=/new, got %d %q", rRedir.StatusCode, rRedir.Header.Get("Location"))
	}

	// View + c.Render
	rView := doReq(t, app, "GET", "/welcome", "", nil)
	if rView.StatusCode != 200 || readBody(t, rView) != "<h1>Hello KilatGo</h1>" {
		t.Fatalf("expected rendered welcome HTML, got %d", rView.StatusCode)
	}
	if ct := rView.Header.Get("Content-Type"); ct != "text/html; charset=utf-8" {
		t.Fatalf("expected text/html; charset=utf-8, got %q", ct)
	}
}
