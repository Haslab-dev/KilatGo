package view_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/view"
)

func writeTpl(t *testing.T, dir, rel, content string) {
	t.Helper()
	full := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestKilatViewCoreConstructs(t *testing.T) {
	dir := t.TempDir()

	writeTpl(t, dir, "layouts/app.html", `<!DOCTYPE html>
<html>
<head><title>@yield("title", "Default")</title></head>
<body>
@include("partials/nav")
<main>@yield("content")</main>
</body>
</html>`)

	writeTpl(t, dir, "partials/nav.html", `<nav>{{ site.name ?? "Kilat" }}</nav>`)

	writeTpl(t, dir, "pages/home.html", `@extends("layouts/app")
@section("title")Home Page@endsection
@section("content")
{{-- This comment should not appear --}}
<p>User: {{ user.name ?? "Guest" }}</p>
<p>Bio: {!! user.bio !!}</p>
@if(user.role == "admin" && (user.active || force))
<span>ADMIN</span>
@elseif(user.role == "editor")
<span>EDITOR</span>
@else
<span>USER</span>
@endif
<ul>
@for(item in items)
<li data-idx="{{ loop.index }}" data-first="{{ loop.first }}" data-last="{{ loop.last }}">{{ item }}</li>
@empty
<li>No items</li>
@endfor
</ul>
<ul>
@for(x in empty_items)
<li>{{ x }}</li>
@empty
<li>Empty list</li>
@endfor
</ul>
@endsection`)

	eng, err := view.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	out, err := eng.Render("pages/home", map[string]any{
		"user": map[string]any{
			"name":   `<script>alert("xss")</script> & 'me'`,
			"bio":    `<strong>Bold</strong>`,
			"role":   "admin",
			"active": true,
		},
		"items":       []string{"alpha", "beta"},
		"empty_items": []string{},
	})
	if err != nil {
		t.Fatalf("Render error: %v", err)
	}

	mustContain := []string{
		"<title>Home Page</title>",
		"<nav>Kilat</nav>",
		"&lt;script&gt;alert(&#34;xss&#34;)&lt;/script&gt; &amp; &#39;me&#39;",
		"<p>Bio: <strong>Bold</strong></p>",
		"<span>ADMIN</span>",
		`<li data-idx="0" data-first="true" data-last="false">alpha</li>`,
		`<li data-idx="1" data-first="false" data-last="true">beta</li>`,
		"<li>Empty list</li>",
	}
	for _, want := range mustContain {
		if !strings.Contains(out, want) {
			t.Fatalf("output missing %q\nGot:\n%s", want, out)
		}
	}
	if strings.Contains(out, "This comment should not appear") {
		t.Fatalf("comment leaked into output:\n%s", out)
	}
}

func TestKilatViewHelpersWithKilatGoApp(t *testing.T) {
	dir := t.TempDir()
	writeTpl(t, dir, "form.html", `<form method="POST" action="{{ route("users.update", id=42) }}">
{!! csrf_field() !!}
{!! method_field("PUT") !!}
<a href="{{ signed_route("verify", id=42, ttl=900) }}">Verify</a>
</form>`)

	eng, err := view.New(dir, view.WithCSRFFunc(func() string { return "tok-123" }))
	if err != nil {
		t.Fatal(err)
	}

	app := kilatgo.New(kilatgo.Config{
		Views:      eng,
		SigningKey: "my-secret",
	})
	app.Put("/users/:id", func(c *kilatgo.Ctx) error { return nil }).Name("users.update")
	app.Get("/verify/:id", func(c *kilatgo.Ctx) error { return nil }).Name("verify")

	out, err := eng.Render("form", nil)
	if err != nil {
		t.Fatal(err)
	}

	if !strings.Contains(out, `action="/users/42"`) {
		t.Fatalf("missing route() output in:\n%s", out)
	}
	if !strings.Contains(out, `<input type="hidden" name="_token" value="tok-123">`) {
		t.Fatalf("missing csrf_field() output in:\n%s", out)
	}
	if !strings.Contains(out, `<input type="hidden" name="_method" value="PUT">`) {
		t.Fatalf("missing method_field() output in:\n%s", out)
	}
	if !strings.Contains(out, `/verify/42?expires=`) || !strings.Contains(out, `signature=`) {
		t.Fatalf("missing signed_route() output in:\n%s", out)
	}
}

func TestKilatViewErrorsAndSecurity(t *testing.T) {
	dir := t.TempDir()

	writeTpl(t, dir, "circ_a.html", `@extends("circ_b")`)
	writeTpl(t, dir, "circ_b.html", `@extends("circ_a")`)
	writeTpl(t, dir, "unclosed_if.html", `@if(true) hello`)
	writeTpl(t, dir, "unclosed_expr.html", `hello {{ name`)
	writeTpl(t, dir, "unclosed_for.html", `@for(x in items) {{ x }}`)
	writeTpl(t, dir, "unclosed_sec.html", `@section("main") body`)

	eng, err := view.New(dir)
	if err != nil {
		t.Fatal(err)
	}

	// Circular @extends
	if _, err := eng.Render("circ_a", nil); err == nil || !strings.Contains(err.Error(), "circular") {
		t.Fatalf("expected circular @extends error, got %v", err)
	}

	// Path traversal
	if _, err := eng.Render("../etc/passwd", nil); err == nil {
		t.Fatal("expected path traversal error for ../etc/passwd")
	}
	if _, err := eng.Render("/etc/passwd", nil); err == nil {
		t.Fatal("expected error for absolute path")
	}

	// Unclosed tags
	for _, tpl := range []string{"unclosed_if", "unclosed_expr", "unclosed_for", "unclosed_sec"} {
		if _, err := eng.Render(tpl, nil); err == nil {
			t.Fatalf("expected compile error for %s", tpl)
		}
	}
}

func TestKilatViewCacheAndReload(t *testing.T) {
	dir := t.TempDir()
	tplPath := filepath.Join(dir, "msg.html")
	if err := os.WriteFile(tplPath, []byte("v1"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Production cache (reload=false)
	prod, err := view.New(dir, view.WithReload(false))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := prod.Render("msg", nil); err != nil || out != "v1" {
		t.Fatalf("expected v1, got %q (%v)", out, err)
	}

	// Dev reload (reload=true)
	dev, err := view.New(dir, view.WithReload(true))
	if err != nil {
		t.Fatal(err)
	}
	if out, err := dev.Render("msg", nil); err != nil || out != "v1" {
		t.Fatalf("expected v1, got %q (%v)", out, err)
	}

	// Update file with future mtime
	if err := os.WriteFile(tplPath, []byte("v2"), 0o644); err != nil {
		t.Fatal(err)
	}
	future := time.Now().Add(2 * time.Second)
	if err := os.Chtimes(tplPath, future, future); err != nil {
		t.Fatal(err)
	}

	// Prod still serves cached v1
	if out, err := prod.Render("msg", nil); err != nil || out != "v1" {
		t.Fatalf("expected cached v1 in prod, got %q (%v)", out, err)
	}
	// Dev reloads v2
	if out, err := dev.Render("msg", nil); err != nil || out != "v2" {
		t.Fatalf("expected reloaded v2 in dev, got %q (%v)", out, err)
	}
}
