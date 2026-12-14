package kilatgo

import (
	"net/http"
	"strings"
)

// Group represents a route group with a shared path prefix and middlewares (Fiber-compatible).
type Group struct {
	app         *App
	prefix      string
	middlewares []Middleware
}

// Group creates a route group under the given prefix.
func (a *App) Group(prefix string, mw ...Middleware) *Group {
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	if len(prefix) > 1 {
		prefix = strings.TrimRight(prefix, "/")
	}
	return &Group{
		app:         a,
		prefix:      prefix,
		middlewares: append([]Middleware(nil), mw...),
	}
}

// Group creates a nested sub-group.
func (g *Group) Group(prefix string, mw ...Middleware) *Group {
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	joined := g.prefix + prefix
	if len(joined) > 1 {
		joined = strings.TrimRight(joined, "/")
	}
	combined := make([]Middleware, 0, len(g.middlewares)+len(mw))
	combined = append(combined, g.middlewares...)
	combined = append(combined, mw...)
	return &Group{
		app:         g.app,
		prefix:      joined,
		middlewares: combined,
	}
}

// Use appends middlewares to this group.
func (g *Group) Use(mw ...Middleware) *Group {
	g.middlewares = append(g.middlewares, mw...)
	return g
}

func (g *Group) fullPath(path string) string {
	if path == "" || path == "/" {
		return g.prefix
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if g.prefix == "/" {
		return path
	}
	return g.prefix + path
}

func (g *Group) register(method, path string, handler Handler, mw ...Middleware) *Group {
	allMw := make([]Middleware, 0, len(g.middlewares)+len(mw))
	allMw = append(allMw, g.middlewares...)
	allMw = append(allMw, mw...)
	g.app.register(method, g.fullPath(path), handler, allMw...)
	return g
}

func (g *Group) GET(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodGet, path, handler, mw...)
}

func (g *Group) POST(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodPost, path, handler, mw...)
}

func (g *Group) PUT(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodPut, path, handler, mw...)
}

func (g *Group) DELETE(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodDelete, path, handler, mw...)
}

func (g *Group) PATCH(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodPatch, path, handler, mw...)
}

func (g *Group) OPTIONS(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodOptions, path, handler, mw...)
}

func (g *Group) HEAD(path string, handler Handler, mw ...Middleware) *Group {
	return g.register(http.MethodHead, path, handler, mw...)
}

func (g *Group) All(path string, handler Handler, mw ...Middleware) *Group {
	return g.register("ALL", path, handler, mw...)
}

func (g *Group) Static(prefix, root string, cfg ...StaticConfig) *Group {
	g.app.Static(g.fullPath(prefix), root, cfg...)
	return g
}
