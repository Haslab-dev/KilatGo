package kilatgo

import (
	"fmt"
	"log"
	"net/http"
	"regexp"
	"strings"
	"sync"
)

// Handler is the route handler signature.
type Handler func(c *Ctx) error

// Middleware is the middleware signature.
type Middleware func(c *Ctx) error

// RouteInfo holds metadata about a registered route.
type RouteInfo struct {
	Method string
	Path   string
}

type compiledRoute struct {
	method      string
	path        string
	handler     Handler
	middlewares []Middleware
}

type trieNode struct {
	staticChildren map[string]*trieNode
	paramChild     *trieNode
	paramName      string
	route          *compiledRoute
}

func newTrieNode() *trieNode {
	return &trieNode{}
}

// App is the core KilatGo web framework instance.
type App struct {
	routes            []RouteInfo
	globalMiddlewares []Middleware

	// Per-method O(1) static route maps
	staticGet    map[string]*compiledRoute
	staticPost   map[string]*compiledRoute
	staticPut    map[string]*compiledRoute
	staticDelete map[string]*compiledRoute
	staticPatch  map[string]*compiledRoute
	staticAll    map[string]*compiledRoute
	staticOther  map[string]map[string]*compiledRoute

	// Per-method segment trie for dynamic routes
	dynamicGet    *trieNode
	dynamicPost   *trieNode
	dynamicPut    *trieNode
	dynamicDelete *trieNode
	dynamicPatch  *trieNode
	dynamicAll    *trieNode
	hasDynamic    bool

	ctxPool  sync.Pool
	notFound Handler
	onError  func(c *Ctx, err error)
}

var bracketParamRe = regexp.MustCompile(`\[([^\]]+)\]`)

// New creates a new KilatGo App instance.
func New() *App {
	app := &App{
		staticGet:    make(map[string]*compiledRoute),
		staticPost:   make(map[string]*compiledRoute),
		staticPut:    make(map[string]*compiledRoute),
		staticDelete: make(map[string]*compiledRoute),
		staticPatch:  make(map[string]*compiledRoute),
		staticAll:    make(map[string]*compiledRoute),
		staticOther:  make(map[string]map[string]*compiledRoute),
		dynamicGet:   newTrieNode(),
		dynamicPost:  newTrieNode(),
		dynamicPut:   newTrieNode(),
		dynamicDelete: newTrieNode(),
		dynamicPatch: newTrieNode(),
		dynamicAll:   newTrieNode(),
		notFound: func(c *Ctx) error {
			return c.RawJSON(http.StatusNotFound, []byte(`{"error":"Not Found"}`))
		},
		onError: func(c *Ctx, err error) {
			_ = c.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		},
	}
	app.ctxPool = sync.Pool{
		New: func() any {
			return &Ctx{
				params: make([]Param, 0, 8),
			}
		},
	}
	return app
}

// Use registers global middlewares applied to every request.
func (a *App) Use(mw ...Middleware) *App {
	a.globalMiddlewares = append(a.globalMiddlewares, mw...)
	return a
}

// NotFound sets a custom 404 handler.
func (a *App) NotFound(h Handler) *App {
	a.notFound = h
	return a
}

// OnError sets a custom error handler.
func (a *App) OnError(fn func(c *Ctx, err error)) *App {
	a.onError = fn
	return a
}

// Routes returns all registered routes.
func (a *App) Routes() []RouteInfo {
	out := make([]RouteInfo, len(a.routes))
	copy(out, a.routes)
	return out
}

func (a *App) getStaticMap(method string) map[string]*compiledRoute {
	switch method {
	case http.MethodGet:
		return a.staticGet
	case http.MethodPost:
		return a.staticPost
	case http.MethodPut:
		return a.staticPut
	case http.MethodDelete:
		return a.staticDelete
	case http.MethodPatch:
		return a.staticPatch
	case "ALL":
		return a.staticAll
	default:
		m, ok := a.staticOther[method]
		if !ok {
			m = make(map[string]*compiledRoute)
			a.staticOther[method] = m
		}
		return m
	}
}

func (a *App) getDynamicTrie(method string) *trieNode {
	switch method {
	case http.MethodGet:
		return a.dynamicGet
	case http.MethodPost:
		return a.dynamicPost
	case http.MethodPut:
		return a.dynamicPut
	case http.MethodDelete:
		return a.dynamicDelete
	case http.MethodPatch:
		return a.dynamicPatch
	case "ALL":
		return a.dynamicAll
	default:
		return nil
	}
}

func insertTrie(root *trieNode, normalizedPath string, route *compiledRoute) {
	cur := root
	start := 1 // skip leading '/'
	n := len(normalizedPath)

	for start <= n {
		if start == n && n == 1 {
			break
		}
		slash := strings.IndexByte(normalizedPath[start:], '/')
		var end int
		if slash == -1 {
			end = n
		} else {
			end = start + slash
		}
		seg := normalizedPath[start:end]

		if len(seg) > 0 && seg[0] == ':' {
			paramName := seg[1:]
			if cur.paramChild == nil {
				cur.paramChild = newTrieNode()
				cur.paramChild.paramName = paramName
			}
			cur = cur.paramChild
		} else {
			if cur.staticChildren == nil {
				cur.staticChildren = make(map[string]*trieNode)
			}
			next, ok := cur.staticChildren[seg]
			if !ok {
				next = newTrieNode()
				cur.staticChildren[seg] = next
			}
			cur = next
		}

		if slash == -1 {
			break
		}
		start = end + 1
	}

	cur.route = route
}

func matchTrie(root *trieNode, path string, ctx *Ctx) *compiledRoute {
	cur := root
	start := 1
	n := len(path)

	for start <= n {
		if start == n && n == 1 {
			break
		}
		slash := strings.IndexByte(path[start:], '/')
		var end int
		if slash == -1 {
			end = n
		} else {
			end = start + slash
		}
		seg := path[start:end]

		if cur.staticChildren != nil {
			if next, ok := cur.staticChildren[seg]; ok {
				cur = next
				goto advance
			}
		}
		if cur.paramChild != nil {
			ctx.params = append(ctx.params, Param{
				Key:   cur.paramChild.paramName,
				Value: seg,
			})
			cur = cur.paramChild
		} else {
			return nil
		}

	advance:
		if slash == -1 {
			break
		}
		start = end + 1
	}

	return cur.route
}

func (a *App) register(method, path string, handler Handler, middlewares ...Middleware) *App {
	normalizedPath := bracketParamRe.ReplaceAllString(path, ":$1")
	if !strings.HasPrefix(normalizedPath, "/") {
		normalizedPath = "/" + normalizedPath
	}

	compiled := &compiledRoute{
		method:      method,
		path:        normalizedPath,
		handler:     handler,
		middlewares: middlewares,
	}
	a.routes = append(a.routes, RouteInfo{Method: method, Path: normalizedPath})

	if !strings.ContainsRune(normalizedPath, ':') {
		a.getStaticMap(method)[normalizedPath] = compiled
	} else {
		a.hasDynamic = true
		if trie := a.getDynamicTrie(method); trie != nil {
			insertTrie(trie, normalizedPath, compiled)
		}
	}
	return a
}

// GET registers a GET route.
func (a *App) GET(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodGet, path, handler, mw...)
}

// POST registers a POST route.
func (a *App) POST(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodPost, path, handler, mw...)
}

// PUT registers a PUT route.
func (a *App) PUT(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodPut, path, handler, mw...)
}

// DELETE registers a DELETE route.
func (a *App) DELETE(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodDelete, path, handler, mw...)
}

// PATCH registers a PATCH route.
func (a *App) PATCH(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodPatch, path, handler, mw...)
}

// All registers a route matching any HTTP method.
func (a *App) All(path string, handler Handler, mw ...Middleware) *App {
	return a.register("ALL", path, handler, mw...)
}

func (a *App) matchRoute(method, path string, ctx *Ctx) *compiledRoute {
	var route *compiledRoute
	switch method {
	case http.MethodGet:
		route = a.staticGet[path]
	case http.MethodPost:
		route = a.staticPost[path]
	case http.MethodPut:
		route = a.staticPut[path]
	case http.MethodDelete:
		route = a.staticDelete[path]
	case http.MethodPatch:
		route = a.staticPatch[path]
	default:
		if m, ok := a.staticOther[method]; ok {
			route = m[path]
		}
	}
	if route != nil {
		return route
	}
	if len(a.staticAll) > 0 {
		if route = a.staticAll[path]; route != nil {
			return route
		}
	}

	if a.hasDynamic {
		if trie := a.getDynamicTrie(method); trie != nil {
			if matched := matchTrie(trie, path, ctx); matched != nil {
				return matched
			}
			ctx.params = ctx.params[:0]
		}
		if matched := matchTrie(a.dynamicAll, path, ctx); matched != nil {
			return matched
		}
		ctx.params = ctx.params[:0]
	}

	return nil
}

// ServeHTTP implements http.Handler.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx := a.ctxPool.Get().(*Ctx)
	ctx.reset(w, r, r.URL.RawQuery)

	route := a.matchRoute(r.Method, r.URL.Path, ctx)

	var err error
	if len(a.globalMiddlewares) == 0 {
		if route == nil {
			err = a.notFound(ctx)
		} else if len(route.middlewares) == 0 {
			err = route.handler(ctx)
		} else {
			ctx.handlers = route.middlewares
			ctx.final = route.handler
			err = ctx.Next()
		}
	} else {
		ctx.handlers = a.globalMiddlewares
		ctx.final = func(c *Ctx) error {
			if route == nil {
				return a.notFound(c)
			}
			if len(route.middlewares) == 0 {
				return route.handler(c)
			}
			c.handlers = route.middlewares
			c.final = route.handler
			c.index = -1
			return c.Next()
		}
		err = ctx.Next()
	}

	if err != nil && a.onError != nil {
		a.onError(ctx, err)
	}
	a.ctxPool.Put(ctx)
}

// Listen starts the HTTP server on the given address (e.g., ":3000").
func (a *App) Listen(addr string) error {
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	log.Printf("⚡ KilatGo listening on http://localhost%s", addr)
	return http.ListenAndServe(addr, a)
}

// ListenQuiet starts the HTTP server without startup banner logging (ideal for benchmarks).
func (a *App) ListenQuiet(addr string) error {
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	srv := &http.Server{
		Addr:    addr,
		Handler: a,
	}
	return srv.ListenAndServe()
}

// PrintRoutes logs all registered routes.
func (a *App) PrintRoutes() {
	for _, r := range a.routes {
		fmt.Printf("  %-7s %s\n", r.Method, r.Path)
	}
}
