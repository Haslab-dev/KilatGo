package kilatgo

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// ErrBodyTooLarge is returned when the request body exceeds Config.BodyLimit.
var ErrBodyTooLarge = errors.New("request entity too large")

// Handler is the route handler signature.
type Handler func(c *Ctx) error

// Middleware is the middleware signature.
type Middleware func(c *Ctx) error

// ViewEngine defines the template rendering interface used by Config.Views and c.Render.
type ViewEngine interface {
	Render(name string, data map[string]any) (string, error)
}

type routeHelperSetter interface {
	SetRouteHelpers(
		urlFn func(name string, params map[string]any) (string, error),
		signedFn func(name string, params map[string]any, ttl time.Duration, secret ...string) (string, error),
	)
}

// RouteInfo holds metadata about a registered route.
type RouteInfo struct {
	Method      string
	Path        string
	Name        string
	Domain      string
	Constraints map[string]string
}

type compiledRoute struct {
	method      string
	path        string
	handler     Handler
	middlewares []Middleware
	constraints []paramConstraint
}

type trieNode struct {
	staticChildren map[string]*trieNode
	paramChild     *trieNode
	paramName      string
	wildcardChild  *trieNode
	wildcardName   string
	route          *compiledRoute
}

func newTrieNode() *trieNode {
	return &trieNode{}
}

// App is the core KilatGo web framework instance.
type App struct {
	config            Config
	routes            []RouteInfo
	globalMiddlewares []Middleware

	// Per-method O(1) static route maps
	staticGet     map[string]*compiledRoute
	staticPost    map[string]*compiledRoute
	staticPut     map[string]*compiledRoute
	staticDelete  map[string]*compiledRoute
	staticPatch   map[string]*compiledRoute
	staticOptions map[string]*compiledRoute
	staticHead    map[string]*compiledRoute
	staticAll     map[string]*compiledRoute
	staticOther   map[string]map[string]*compiledRoute

	// Per-method segment trie for dynamic & wildcard routes
	dynamicGet     *trieNode
	dynamicPost    *trieNode
	dynamicPut     *trieNode
	dynamicDelete  *trieNode
	dynamicPatch   *trieNode
	dynamicOptions *trieNode
	dynamicHead    *trieNode
	dynamicAll     *trieNode
	hasDynamic     bool

	ctxPool  sync.Pool
	notFound Handler
	onError  func(c *Ctx, err error)

	namedRoutes     map[string]*Route
	hasDomainRoutes bool
	domainRoutes    []*domainRouteEntry

	mu           sync.Mutex
	server       *http.Server
	fastListener net.Listener
}

var bracketParamRe = regexp.MustCompile(`\[([^\]]+)\]`)

// New creates a new KilatGo App instance with optional Config.
func New(cfg ...Config) *App {
	c := defaultConfig()
	if len(cfg) > 0 {
		in := cfg[0]
		if in.AppName != "" {
			c.AppName = in.AppName
		}
		if in.ServerHeader != "" {
			c.ServerHeader = in.ServerHeader
		}
		if in.ReadTimeout != 0 {
			c.ReadTimeout = in.ReadTimeout
		}
		if in.WriteTimeout != 0 {
			c.WriteTimeout = in.WriteTimeout
		}
		if in.IdleTimeout != 0 {
			c.IdleTimeout = in.IdleTimeout
		}
		if in.ReadHeaderTimeout != 0 {
			c.ReadHeaderTimeout = in.ReadHeaderTimeout
		}
		if in.BodyLimit != 0 {
			c.BodyLimit = in.BodyLimit
		}
		c.Immutable = in.Immutable
		c.DisableStartupMessage = in.DisableStartupMessage
		c.ErrorHandler = in.ErrorHandler
		c.Views = in.Views
		c.SigningKey = in.SigningKey
	}

	app := &App{
		config:         c,
		namedRoutes:    make(map[string]*Route),
		staticGet:      make(map[string]*compiledRoute),
		staticPost:     make(map[string]*compiledRoute),
		staticPut:      make(map[string]*compiledRoute),
		staticDelete:   make(map[string]*compiledRoute),
		staticPatch:    make(map[string]*compiledRoute),
		staticOptions:  make(map[string]*compiledRoute),
		staticHead:     make(map[string]*compiledRoute),
		staticAll:      make(map[string]*compiledRoute),
		staticOther:    make(map[string]map[string]*compiledRoute),
		dynamicGet:     newTrieNode(),
		dynamicPost:    newTrieNode(),
		dynamicPut:     newTrieNode(),
		dynamicDelete:  newTrieNode(),
		dynamicPatch:   newTrieNode(),
		dynamicOptions: newTrieNode(),
		dynamicHead:    newTrieNode(),
		dynamicAll:     newTrieNode(),
		notFound: func(ctx *Ctx) error {
			return ctx.RawJSON(http.StatusNotFound, []byte(`{"error":"Not Found"}`))
		},
		onError: c.ErrorHandler,
	}
	if app.onError == nil {
		app.onError = func(ctx *Ctx, err error) {
			var pd *ProblemDetail
			if errors.As(err, &pd) {
				_ = ctx.Problem(pd)
				return
			}
			var kerr *Error
			if errors.As(err, &kerr) {
				_ = ctx.JSON(kerr.Code, map[string]string{"error": kerr.Message})
				return
			}
			if errors.Is(err, ErrBodyTooLarge) {
				_ = ctx.JSON(http.StatusRequestEntityTooLarge, map[string]string{"error": err.Error()})
				return
			}
			_ = ctx.JSON(http.StatusInternalServerError, map[string]string{"error": err.Error()})
		}
	}

	app.ctxPool = sync.Pool{
		New: func() any {
			return &Ctx{
				app:    app,
				params: make([]Param, 0, 8),
				outBuf: make([]byte, 0, 1024),
			}
		},
	}
	if setter, ok := c.Views.(routeHelperSetter); ok {
		setter.SetRouteHelpers(app.URL, app.SignedURL)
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
	case http.MethodOptions:
		return a.staticOptions
	case http.MethodHead:
		return a.staticHead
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
	case http.MethodOptions:
		return a.dynamicOptions
	case http.MethodHead:
		return a.dynamicHead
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

		if len(seg) > 0 && seg[0] == '*' {
			name := seg[1:]
			if name == "" {
				name = "*"
			}
			if cur.wildcardChild == nil {
				cur.wildcardChild = newTrieNode()
				cur.wildcardName = name
			}
			cur.wildcardChild.route = route
			return
		}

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
	if len(path) == 0 || path == "/" {
		if root.route != nil {
			return root.route
		}
		if root.wildcardChild != nil {
			ctx.params = append(ctx.params, Param{Key: root.wildcardName, Value: ""})
			return root.wildcardChild.route
		}
		return nil
	}
	return matchTrieRecursive(root, path, 1, ctx)
}

func matchTrieRecursive(cur *trieNode, path string, start int, ctx *Ctx) *compiledRoute {
	n := len(path)
	if start > n || (start == n && n > 1) {
		if cur.route != nil {
			return cur.route
		}
		if cur.wildcardChild != nil {
			ctx.params = append(ctx.params, Param{Key: cur.wildcardName, Value: ""})
			return cur.wildcardChild.route
		}
		return nil
	}

	slash := strings.IndexByte(path[start:], '/')
	var end int
	var nextStart int
	if slash == -1 {
		end = n
		nextStart = n + 1
	} else {
		end = start + slash
		nextStart = end + 1
	}
	seg := path[start:end]

	// 1. Static child (highest priority, with backtracking)
	if cur.staticChildren != nil {
		if next, ok := cur.staticChildren[seg]; ok {
			saved := len(ctx.params)
			if r := matchTrieRecursive(next, path, nextStart, ctx); r != nil {
				return r
			}
			ctx.params = ctx.params[:saved]
		}
	}

	// 2. Param child (:param, with backtracking)
	if cur.paramChild != nil {
		saved := len(ctx.params)
		ctx.params = append(ctx.params, Param{
			Key:   cur.paramChild.paramName,
			Value: seg,
		})
		if r := matchTrieRecursive(cur.paramChild, path, nextStart, ctx); r != nil {
			return r
		}
		ctx.params = ctx.params[:saved]
	}

	// 3. Wildcard child (*filepath / *, matches remainder including slashes)
	if cur.wildcardChild != nil {
		ctx.params = append(ctx.params, Param{
			Key:   cur.wildcardName,
			Value: path[start:],
		})
		return cur.wildcardChild.route
	}

	return nil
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

	if !strings.ContainsAny(normalizedPath, ":*") {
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

// OPTIONS registers an OPTIONS route.
func (a *App) OPTIONS(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodOptions, path, handler, mw...)
}

// HEAD registers a HEAD route.
func (a *App) HEAD(path string, handler Handler, mw ...Middleware) *App {
	return a.register(http.MethodHead, path, handler, mw...)
}

// All registers a route matching any HTTP method.
func (a *App) All(path string, handler Handler, mw ...Middleware) *App {
	return a.register("ALL", path, handler, mw...)
}

// Static serves static files from root under prefix (Fiber-compatible).
func (a *App) Static(prefix, root string, cfg ...StaticConfig) *App {
	sc := StaticConfig{Index: "index.html"}
	if len(cfg) > 0 {
		if cfg[0].Index != "" {
			sc.Index = cfg[0].Index
		}
		sc.CacheControl = cfg[0].CacheControl
		sc.Browse = cfg[0].Browse
	}
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	cleanPrefix := strings.TrimRight(prefix, "/")
	pattern := cleanPrefix + "/*filepath"
	absRoot, _ := filepath.Abs(root)

	handler := func(c *Ctx) error {
		rel := c.Param("filepath")
		rel = filepath.Clean("/" + rel)
		full := filepath.Join(absRoot, rel)
		if !strings.HasPrefix(full, absRoot) {
			return c.SendStatus(http.StatusForbidden)
		}
		info, err := os.Stat(full)
		if err != nil {
			return a.notFound(c)
		}
		if info.IsDir() {
			if sc.Index != "" {
				idxPath := filepath.Join(full, sc.Index)
				if _, err := os.Stat(idxPath); err == nil {
					full = idxPath
				} else if !sc.Browse {
					return a.notFound(c)
				}
			} else if !sc.Browse {
				return a.notFound(c)
			}
		}
		if sc.CacheControl != "" {
			c.Header("Cache-Control", sc.CacheControl)
		}
		return c.SendFile(full)
	}

	a.GET(pattern, handler)
	if cleanPrefix != "" {
		a.GET(cleanPrefix, handler)
	}
	return a
}

func (a *App) matchRoute(method, path string, ctx *Ctx) *compiledRoute {
	if a.hasDomainRoutes {
		if route := a.matchDomainRoute(method, path, ctx); route != nil {
			if len(route.constraints) > 0 && !validateRouteConstraints(route.constraints, ctx.params) {
				ctx.params = ctx.params[:0]
				ctx.domainParams = ctx.domainParams[:0]
				return nil
			}
			return route
		}
	}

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
	case http.MethodOptions:
		route = a.staticOptions[path]
	case http.MethodHead:
		route = a.staticHead[path]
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
				if len(matched.constraints) > 0 && !validateRouteConstraints(matched.constraints, ctx.params) {
					ctx.params = ctx.params[:0]
					return nil
				}
				return matched
			}
			ctx.params = ctx.params[:0]
		}
		if matched := matchTrie(a.dynamicAll, path, ctx); matched != nil {
			if len(matched.constraints) > 0 && !validateRouteConstraints(matched.constraints, ctx.params) {
				ctx.params = ctx.params[:0]
				return nil
			}
			return matched
		}
		ctx.params = ctx.params[:0]
	}

	return nil
}

// ServeHTTP implements http.Handler.
func (a *App) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if a.config.ServerHeader != "" {
		w.Header().Set("Server", a.config.ServerHeader)
	}

	ctx := a.ctxPool.Get().(*Ctx)
	ctx.reset(w, r, r.URL.RawQuery, a.config.BodyLimit)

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
			if c.overriddenNotFound {
				return a.notFound(c)
			}
			if c.overriddenRoute != nil {
				route = c.overriddenRoute
			}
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

func (a *App) newServer(addr string) *http.Server {
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	srv := &http.Server{
		Addr:              addr,
		Handler:           a,
		ReadTimeout:       a.config.ReadTimeout,
		WriteTimeout:      a.config.WriteTimeout,
		IdleTimeout:       a.config.IdleTimeout,
		ReadHeaderTimeout: a.config.ReadHeaderTimeout,
	}
	a.mu.Lock()
	a.server = srv
	a.mu.Unlock()
	return srv
}

// Listen starts the zero-alloc native HTTP/1.1 server on the given address (e.g., ":3000").
func (a *App) Listen(addr string) error {
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	if !a.config.DisableStartupMessage {
		log.Printf("⚡ %s listening on http://localhost%s", a.config.AppName, addr)
	}
	return a.listenFast(nil, addr)
}

// ListenQuiet starts the zero-alloc native HTTP/1.1 server without startup banner logging.
func (a *App) ListenQuiet(addr string) error {
	return a.listenFast(nil, addr)
}

// ListenStdlib starts the standard net/http server (HTTP/2 + TLS ready).
func (a *App) ListenStdlib(addr string) error {
	srv := a.newServer(addr)
	if !a.config.DisableStartupMessage {
		log.Printf("⚡ %s (net/http) listening on http://localhost%s", a.config.AppName, srv.Addr)
	}
	return srv.ListenAndServe()
}

// ListenWithShutdown starts the server and gracefully shuts it down when ctx is cancelled.
func (a *App) ListenWithShutdown(ctx context.Context, addr string, shutdownTimeout time.Duration) error {
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	if !a.config.DisableStartupMessage {
		log.Printf("⚡ %s listening on http://localhost%s", a.config.AppName, addr)
	}
	return a.listenFast(ctx, addr)
}

// Shutdown gracefully shuts down the running server.
func (a *App) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	srv := a.server
	ln := a.fastListener
	a.mu.Unlock()
	if ln != nil {
		_ = ln.Close()
	}
	if srv == nil {
		return nil
	}
	return srv.Shutdown(ctx)
}

// PrintRoutes logs all registered routes.
func (a *App) PrintRoutes() {
	for _, r := range a.routes {
		fmt.Printf("  %-7s %s\n", r.Method, r.Path)
	}
}
