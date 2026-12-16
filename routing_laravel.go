package kilatgo

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type constraintKind uint8

const (
	constraintNumber constraintKind = iota + 1
	constraintAlpha
	constraintUuid
	constraintIn
	constraintRegex
)

type paramConstraint struct {
	param  string
	kind   constraintKind
	raw    string
	values []string
	re     *regexp.Regexp
}

func (pc paramConstraint) match(val string) bool {
	switch pc.kind {
	case constraintNumber:
		return isASCIINumber(val)
	case constraintAlpha:
		return isASCIIAlpha(val)
	case constraintUuid:
		return isASCIIUuid(val)
	case constraintIn:
		for _, v := range pc.values {
			if v == val {
				return true
			}
		}
		return false
	case constraintRegex:
		return pc.re != nil && pc.re.MatchString(val)
	default:
		return true
	}
}

func isASCIINumber(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func isASCIIAlpha(s string) bool {
	if len(s) == 0 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')) {
			return false
		}
	}
	return true
}

func isASCIIHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func isASCIIUuid(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if s[i] != '-' {
				return false
			}
		} else if !isASCIIHex(s[i]) {
			return false
		}
	}
	return true
}

func validateRouteConstraints(constraints []paramConstraint, params []Param) bool {
	for i := range constraints {
		c := &constraints[i]
		found := false
		for j := range params {
			if params[j].Key == c.param {
				found = true
				if !c.match(params[j].Value) {
					return false
				}
				break
			}
		}
		if !found {
			return false
		}
	}
	return true
}

// Route is a fluent route builder returned by App.Get/Post/Put/Patch/Delete/RouteBuilder.
type Route struct {
	app          *App
	method       string
	paths        []string // expanded paths (shortest to longest when optional params exist)
	compiled     []*compiledRoute
	routeIndices []int
	name         string
	domain       string
	constraints  map[string]string
}

// Name assigns a route name for URL generation (App.URL / App.SignedURL).
func (r *Route) Name(name string) *Route {
	r.name = name
	if name != "" {
		r.app.namedRoutes[name] = r
	}
	for _, idx := range r.routeIndices {
		r.app.routes[idx].Name = name
	}
	return r
}

func (r *Route) addConstraint(c paramConstraint) *Route {
	for _, cr := range r.compiled {
		cr.constraints = append(cr.constraints, c)
	}
	if r.constraints == nil {
		r.constraints = make(map[string]string)
	}
	r.constraints[c.param] = c.raw
	for _, idx := range r.routeIndices {
		if r.app.routes[idx].Constraints == nil {
			r.app.routes[idx].Constraints = make(map[string]string)
		}
		r.app.routes[idx].Constraints[c.param] = c.raw
	}
	return r
}

// WhereNumber constrains param to ASCII digits [0-9]+ using a fast-path validator.
func (r *Route) WhereNumber(param string) *Route {
	return r.addConstraint(paramConstraint{param: param, kind: constraintNumber, raw: "number"})
}

// WhereAlpha constrains param to ASCII letters [a-zA-Z]+ using a fast-path validator.
func (r *Route) WhereAlpha(param string) *Route {
	return r.addConstraint(paramConstraint{param: param, kind: constraintAlpha, raw: "alpha"})
}

// WhereUuid constrains param to a standard 36-char UUID using a fast-path validator.
func (r *Route) WhereUuid(param string) *Route {
	return r.addConstraint(paramConstraint{param: param, kind: constraintUuid, raw: "uuid"})
}

// WhereIn constrains param to one of the given allowed values.
func (r *Route) WhereIn(param string, values []string) *Route {
	cp := make([]string, len(values))
	copy(cp, values)
	return r.addConstraint(paramConstraint{
		param:  param,
		kind:   constraintIn,
		raw:    "in:" + strings.Join(cp, ","),
		values: cp,
	})
}

// Where constrains param to a regular expression compiled once at boot.
func (r *Route) Where(param string, pattern string) *Route {
	re := regexp.MustCompile("^(?:" + pattern + ")$")
	return r.addConstraint(paramConstraint{
		param: param,
		kind:  constraintRegex,
		raw:   pattern,
		re:    re,
	})
}

// Middleware attaches route-specific middlewares to this route.
func (r *Route) Middleware(mw ...Middleware) *Route {
	for _, cr := range r.compiled {
		cr.middlewares = append(cr.middlewares, mw...)
	}
	return r
}

var braceParamRe = regexp.MustCompile(`\{([^}]+)\}`)

func normalizeLaravelPath(path string) string {
	p := bracketParamRe.ReplaceAllString(path, ":$1")
	p = braceParamRe.ReplaceAllString(p, ":$1")
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return p
}

// expandOptionalPath expands ":id?" segments into concrete route paths (e.g. /users/:id? -> ["/users", "/users/:id"]).
func expandOptionalPath(normalized string) []string {
	if !strings.Contains(normalized, "?") {
		return []string{normalized}
	}
	segs := strings.Split(strings.TrimPrefix(normalized, "/"), "/")
	variants := [][]string{{}}
	for _, seg := range segs {
		if strings.HasPrefix(seg, ":") && strings.HasSuffix(seg, "?") && len(seg) > 2 {
			reqSeg := strings.TrimSuffix(seg, "?")
			var next [][]string
			// Variant without optional segment
			for _, v := range variants {
				cp := make([]string, len(v))
				copy(cp, v)
				next = append(next, cp)
			}
			// Variant with optional segment
			for _, v := range variants {
				cp := make([]string, len(v)+1)
				copy(cp, v)
				cp[len(v)] = reqSeg
				next = append(next, cp)
			}
			variants = next
		} else {
			for i := range variants {
				variants[i] = append(variants[i], seg)
			}
		}
	}
	seen := make(map[string]struct{}, len(variants))
	out := make([]string, 0, len(variants))
	for _, v := range variants {
		p := "/" + strings.Join(v, "/")
		if p != "/" {
			p = strings.TrimRight(p, "/")
		}
		if _, ok := seen[p]; !ok {
			seen[p] = struct{}{}
			out = append(out, p)
		}
	}
	return out
}

func (a *App) registerRouteBuilder(method, path string, handler Handler, mw ...Middleware) *Route {
	normalized := normalizeLaravelPath(path)
	expanded := expandOptionalPath(normalized)

	rt := &Route{
		app:    a,
		method: method,
		paths:  expanded,
	}

	for _, ep := range expanded {
		compiled := &compiledRoute{
			method:      method,
			path:        ep,
			handler:     handler,
			middlewares: mw,
		}
		idx := len(a.routes)
		a.routes = append(a.routes, RouteInfo{Method: method, Path: ep})
		rt.compiled = append(rt.compiled, compiled)
		rt.routeIndices = append(rt.routeIndices, idx)

		if !strings.ContainsAny(ep, ":*") {
			a.getStaticMap(method)[ep] = compiled
		} else {
			a.hasDynamic = true
			if trie := a.getDynamicTrie(method); trie != nil {
				insertTrie(trie, ep, compiled)
			}
		}
	}
	return rt
}

// RouteBuilder registers a route for method and returns a fluent *Route.
func (a *App) RouteBuilder(method, path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(method, path, handler, mw...)
}

// Get registers a GET route and returns a fluent *Route.
func (a *App) Get(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodGet, path, handler, mw...)
}

// Post registers a POST route and returns a fluent *Route.
func (a *App) Post(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodPost, path, handler, mw...)
}

// Put registers a PUT route and returns a fluent *Route.
func (a *App) Put(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodPut, path, handler, mw...)
}

// Patch registers a PATCH route and returns a fluent *Route.
func (a *App) Patch(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodPatch, path, handler, mw...)
}

// Delete registers a DELETE route and returns a fluent *Route.
func (a *App) Delete(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodDelete, path, handler, mw...)
}

// Options registers an OPTIONS route and returns a fluent *Route.
func (a *App) Options(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodOptions, path, handler, mw...)
}

// Head registers a HEAD route and returns a fluent *Route.
func (a *App) Head(path string, handler Handler, mw ...Middleware) *Route {
	return a.registerRouteBuilder(http.MethodHead, path, handler, mw...)
}

// Group fluent *Route methods:

func (g *Group) registerRouteBuilder(method, path string, handler Handler, mw ...Middleware) *Route {
	allMw := make([]Middleware, 0, len(g.middlewares)+len(mw))
	allMw = append(allMw, g.middlewares...)
	allMw = append(allMw, mw...)
	return g.app.registerRouteBuilder(method, g.fullPath(path), handler, allMw...)
}

// Get registers a GET route on the Group and returns a fluent *Route.
func (g *Group) Get(path string, handler Handler, mw ...Middleware) *Route {
	return g.registerRouteBuilder(http.MethodGet, path, handler, mw...)
}

// Post registers a POST route on the Group and returns a fluent *Route.
func (g *Group) Post(path string, handler Handler, mw ...Middleware) *Route {
	return g.registerRouteBuilder(http.MethodPost, path, handler, mw...)
}

// Put registers a PUT route on the Group and returns a fluent *Route.
func (g *Group) Put(path string, handler Handler, mw ...Middleware) *Route {
	return g.registerRouteBuilder(http.MethodPut, path, handler, mw...)
}

// Patch registers a PATCH route on the Group and returns a fluent *Route.
func (g *Group) Patch(path string, handler Handler, mw ...Middleware) *Route {
	return g.registerRouteBuilder(http.MethodPatch, path, handler, mw...)
}

// Delete registers a DELETE route on the Group and returns a fluent *Route.
func (g *Group) Delete(path string, handler Handler, mw ...Middleware) *Route {
	return g.registerRouteBuilder(http.MethodDelete, path, handler, mw...)
}

// --- Named Route URL Generation & Signed URLs ---

// URL builds a URL for the named route, substituting path parameters and appending extra params as sorted query string.
func (a *App) URL(name string, params map[string]any) (string, error) {
	rt, ok := a.namedRoutes[name]
	if !ok {
		return "", fmt.Errorf("kilatgo: route %q not found", name)
	}

	// Try paths from longest (most params) to shortest (for optional param routes).
	var bestPath string
	var consumed map[string]struct{}
	var lastErr error

	for i := len(rt.paths) - 1; i >= 0; i-- {
		candidate := rt.paths[i]
		used := make(map[string]struct{})
		segs := strings.Split(strings.TrimPrefix(candidate, "/"), "/")
		okPath := true
		for j, seg := range segs {
			if strings.HasPrefix(seg, ":") && len(seg) > 1 {
				pName := seg[1:]
				val, exists := params[pName]
				if !exists || val == nil {
					lastErr = fmt.Errorf("kilatgo: missing required parameter %q for route %q", pName, name)
					okPath = false
					break
				}
				used[pName] = struct{}{}
				segs[j] = url.PathEscape(fmt.Sprint(val))
			} else if strings.HasPrefix(seg, "*") && len(seg) > 1 {
				pName := seg[1:]
				val, exists := params[pName]
				if !exists || val == nil {
					lastErr = fmt.Errorf("kilatgo: missing required wildcard parameter %q for route %q", pName, name)
					okPath = false
					break
				}
				used[pName] = struct{}{}
				segs[j] = fmt.Sprint(val)
			}
		}
		if okPath {
			bestPath = "/" + strings.Join(segs, "/")
			if bestPath != "/" {
				bestPath = strings.TrimRight(bestPath, "/")
			}
			consumed = used
			break
		}
	}

	if bestPath == "" {
		if lastErr != nil {
			return "", lastErr
		}
		return "", fmt.Errorf("kilatgo: unable to build URL for route %q", name)
	}

	if len(params) > len(consumed) {
		extraKeys := make([]string, 0, len(params)-len(consumed))
		for k := range params {
			if _, used := consumed[k]; !used {
				extraKeys = append(extraKeys, k)
			}
		}
		sort.Strings(extraKeys)
		var qb strings.Builder
		qb.WriteString(bestPath)
		for i, k := range extraKeys {
			if i == 0 {
				qb.WriteByte('?')
			} else {
				qb.WriteByte('&')
			}
			qb.WriteString(url.QueryEscape(k))
			qb.WriteByte('=')
			qb.WriteString(url.QueryEscape(fmt.Sprint(params[k])))
		}
		return qb.String(), nil
	}

	return bestPath, nil
}

func computeHMAC(data, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(data))
	return hex.EncodeToString(mac.Sum(nil))
}

func buildCanonicalSignedTarget(path string, q url.Values) string {
	clone := make(url.Values, len(q))
	for k, v := range q {
		if k == "signature" {
			continue
		}
		clone[k] = v
	}
	encoded := clone.Encode() // sorted by key
	if encoded == "" {
		return path
	}
	return path + "?" + encoded
}

// SignedURL generates an HMAC-SHA256 signed URL for a named route with optional TTL.
// If secret is omitted or empty, Config.SigningKey is used.
func (a *App) SignedURL(name string, params map[string]any, ttl time.Duration, secret ...string) (string, error) {
	sec := a.config.SigningKey
	if len(secret) > 0 && secret[0] != "" {
		sec = secret[0]
	}
	if sec == "" {
		return "", errors.New("kilatgo: signing secret is required")
	}

	rawURL, err := a.URL(name, params)
	if err != nil {
		return "", err
	}

	u, err := url.Parse(rawURL)
	if err != nil {
		return "", err
	}
	q := u.Query()
	if ttl != 0 {
		exp := time.Now().Add(ttl).Unix()
		q.Set("expires", strconv.FormatInt(exp, 10))
	}

	canonical := buildCanonicalSignedTarget(u.Path, q)
	sig := computeHMAC(canonical, sec)
	q.Set("signature", sig)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// SignedMiddleware verifies the HMAC-SHA256 signature and expiration on incoming requests.
// Returns RFC 7807 403 Forbidden if missing, expired, or tampered.
func SignedMiddleware(secret string) Middleware {
	return func(c *Ctx) error {
		sig := c.Query("signature")
		if sig == "" {
			return c.Problem(NewProblem(http.StatusForbidden, "Forbidden", "missing URL signature"))
		}

		if expStr := c.Query("expires"); expStr != "" {
			exp, err := strconv.ParseInt(expStr, 10, 64)
			if err != nil || time.Now().Unix() > exp {
				return c.Problem(NewProblem(http.StatusForbidden, "Forbidden", "signed URL has expired"))
			}
		}

		var q url.Values
		if c.rawQuery != "" {
			parsed, err := url.ParseQuery(c.rawQuery)
			if err != nil {
				return c.Problem(NewProblem(http.StatusForbidden, "Forbidden", "invalid query string"))
			}
			q = parsed
		} else {
			q = url.Values{}
		}

		canonical := buildCanonicalSignedTarget(c.Path(), q)
		expected := computeHMAC(canonical, secret)

		gotBytes, err := hex.DecodeString(sig)
		if err != nil {
			return c.Problem(NewProblem(http.StatusForbidden, "Forbidden", "invalid URL signature"))
		}
		expBytes, _ := hex.DecodeString(expected)
		if !hmac.Equal(gotBytes, expBytes) {
			return c.Problem(NewProblem(http.StatusForbidden, "Forbidden", "invalid URL signature"))
		}

		return c.Next()
	}
}

// --- Resource & APIResource ---

// ResourceController defines the 7 standard Laravel-style CRUD handlers.
type ResourceController interface {
	Index(c *Ctx) error
	Create(c *Ctx) error
	Store(c *Ctx) error
	Show(c *Ctx) error
	Edit(c *Ctx) error
	Update(c *Ctx) error
	Destroy(c *Ctx) error
}

// APIResourceController defines the 5 API CRUD handlers (excluding create/edit forms).
type APIResourceController interface {
	Index(c *Ctx) error
	Store(c *Ctx) error
	Show(c *Ctx) error
	Update(c *Ctx) error
	Destroy(c *Ctx) error
}

func resourceBaseName(prefix string) string {
	trimmed := strings.Trim(prefix, "/")
	if trimmed == "" {
		return "resource"
	}
	parts := strings.Split(trimmed, "/")
	return parts[len(parts)-1]
}

func normalizeResourcePrefix(prefix string) string {
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	if len(prefix) > 1 {
		prefix = strings.TrimRight(prefix, "/")
	}
	return prefix
}

// Resource registers 7 standard CRUD routes (index, create, store, show, edit, update, destroy)
// auto-named <base>.index, <base>.create, etc.
func (a *App) Resource(prefix string, ctrl ResourceController, mw ...Middleware) *App {
	p := normalizeResourcePrefix(prefix)
	base := resourceBaseName(p)
	a.Get(p, ctrl.Index, mw...).Name(base + ".index")
	a.Get(p+"/create", ctrl.Create, mw...).Name(base + ".create")
	a.Post(p, ctrl.Store, mw...).Name(base + ".store")
	a.Get(p+"/:id", ctrl.Show, mw...).Name(base + ".show")
	a.Get(p+"/:id/edit", ctrl.Edit, mw...).Name(base + ".edit")
	a.Put(p+"/:id", ctrl.Update, mw...).Name(base + ".update")
	a.Delete(p+"/:id", ctrl.Destroy, mw...).Name(base + ".destroy")
	return a
}

// APIResource registers 5 API CRUD routes (index, store, show, update, destroy)
// auto-named <base>.index, <base>.store, etc.
func (a *App) APIResource(prefix string, ctrl APIResourceController, mw ...Middleware) *App {
	p := normalizeResourcePrefix(prefix)
	base := resourceBaseName(p)
	a.Get(p, ctrl.Index, mw...).Name(base + ".index")
	a.Post(p, ctrl.Store, mw...).Name(base + ".store")
	a.Get(p+"/:id", ctrl.Show, mw...).Name(base + ".show")
	a.Put(p+"/:id", ctrl.Update, mw...).Name(base + ".update")
	a.Delete(p+"/:id", ctrl.Destroy, mw...).Name(base + ".destroy")
	return a
}

// Resource registers 7 CRUD routes under the Group prefix.
func (g *Group) Resource(prefix string, ctrl ResourceController, mw ...Middleware) *Group {
	p := normalizeResourcePrefix(g.fullPath(prefix))
	base := resourceBaseName(p)
	allMw := make([]Middleware, 0, len(g.middlewares)+len(mw))
	allMw = append(allMw, g.middlewares...)
	allMw = append(allMw, mw...)
	g.app.Get(p, ctrl.Index, allMw...).Name(base + ".index")
	g.app.Get(p+"/create", ctrl.Create, allMw...).Name(base + ".create")
	g.app.Post(p, ctrl.Store, allMw...).Name(base + ".store")
	g.app.Get(p+"/:id", ctrl.Show, allMw...).Name(base + ".show")
	g.app.Get(p+"/:id/edit", ctrl.Edit, allMw...).Name(base + ".edit")
	g.app.Put(p+"/:id", ctrl.Update, allMw...).Name(base + ".update")
	g.app.Delete(p+"/:id", ctrl.Destroy, allMw...).Name(base + ".destroy")
	return g
}

// APIResource registers 5 API CRUD routes under the Group prefix.
func (g *Group) APIResource(prefix string, ctrl APIResourceController, mw ...Middleware) *Group {
	p := normalizeResourcePrefix(g.fullPath(prefix))
	base := resourceBaseName(p)
	allMw := make([]Middleware, 0, len(g.middlewares)+len(mw))
	allMw = append(allMw, g.middlewares...)
	allMw = append(allMw, mw...)
	g.app.Get(p, ctrl.Index, allMw...).Name(base + ".index")
	g.app.Post(p, ctrl.Store, allMw...).Name(base + ".store")
	g.app.Get(p+"/:id", ctrl.Show, allMw...).Name(base + ".show")
	g.app.Put(p+"/:id", ctrl.Update, allMw...).Name(base + ".update")
	g.app.Delete(p+"/:id", ctrl.Destroy, allMw...).Name(base + ".destroy")
	return g
}

// --- Domain / Subdomain Routing ---

type domainSegment struct {
	literal string
	param   string
}

type domainRouteEntry struct {
	pattern     string
	segments    []domainSegment
	method      string
	pathTrie    *trieNode
	staticPaths map[string]*compiledRoute
}

func parseDomainPattern(pattern string) []domainSegment {
	// Strip port if provided in pattern
	if colon := strings.IndexByte(pattern, ':'); colon > 0 && !strings.Contains(pattern[colon+1:], "}") {
		pattern = pattern[:colon]
	}
	parts := strings.Split(strings.ToLower(pattern), ".")
	segs := make([]domainSegment, len(parts))
	for i, p := range parts {
		if strings.HasPrefix(p, "{") && strings.HasSuffix(p, "}") && len(p) > 2 {
			segs[i] = domainSegment{param: p[1 : len(p)-1]}
		} else if strings.HasPrefix(p, ":") && len(p) > 1 {
			segs[i] = domainSegment{param: p[1:]}
		} else {
			segs[i] = domainSegment{literal: p}
		}
	}
	return segs
}

func matchDomainSegments(segs []domainSegment, host string, ctx *Ctx) bool {
	if host == "" {
		return false
	}
	parts := strings.Split(host, ".")
	if len(parts) != len(segs) {
		return false
	}
	savedParams := len(ctx.params)
	savedDom := len(ctx.domainParams)
	for i, seg := range segs {
		if seg.param != "" {
			if parts[i] == "" {
				ctx.params = ctx.params[:savedParams]
				ctx.domainParams = ctx.domainParams[:savedDom]
				return false
			}
			ctx.params = append(ctx.params, Param{Key: seg.param, Value: parts[i]})
			ctx.domainParams = append(ctx.domainParams, Param{Key: seg.param, Value: parts[i]})
		} else if !strings.EqualFold(parts[i], seg.literal) {
			ctx.params = ctx.params[:savedParams]
			ctx.domainParams = ctx.domainParams[:savedDom]
			return false
		}
	}
	return true
}

func (a *App) matchDomainRoute(method, path string, ctx *Ctx) *compiledRoute {
	host := ctx.Hostname()
	if host == "" {
		return nil
	}
	for _, dr := range a.domainRoutes {
		if dr.method != method && dr.method != "ALL" {
			continue
		}
		savedParams := len(ctx.params)
		savedDom := len(ctx.domainParams)
		if !matchDomainSegments(dr.segments, host, ctx) {
			continue
		}
		if r, ok := dr.staticPaths[path]; ok {
			return r
		}
		if dr.pathTrie != nil {
			if r := matchTrie(dr.pathTrie, path, ctx); r != nil {
				return r
			}
		}
		ctx.params = ctx.params[:savedParams]
		ctx.domainParams = ctx.domainParams[:savedDom]
	}
	return nil
}

// DomainGroup registers routes scoped to a host/subdomain pattern.
type DomainGroup struct {
	app         *App
	pattern     string
	segments    []domainSegment
	prefix      string
	middlewares []Middleware
}

// Domain registers routes scoped to a host pattern such as "{tenant}.example.com".
func (a *App) Domain(hostPattern string, fn func(g *DomainGroup)) *App {
	dg := &DomainGroup{
		app:      a,
		pattern:  hostPattern,
		segments: parseDomainPattern(hostPattern),
	}
	if fn != nil {
		fn(dg)
	}
	return a
}

// Use appends middlewares to this DomainGroup.
func (d *DomainGroup) Use(mw ...Middleware) *DomainGroup {
	d.middlewares = append(d.middlewares, mw...)
	return d
}

// Group creates a path-prefixed sub-group within the DomainGroup.
func (d *DomainGroup) Group(prefix string, mw ...Middleware) *DomainGroup {
	if !strings.HasPrefix(prefix, "/") {
		prefix = "/" + prefix
	}
	joined := d.prefix + prefix
	if len(joined) > 1 {
		joined = strings.TrimRight(joined, "/")
	}
	combined := make([]Middleware, 0, len(d.middlewares)+len(mw))
	combined = append(combined, d.middlewares...)
	combined = append(combined, mw...)
	return &DomainGroup{
		app:         d.app,
		pattern:     d.pattern,
		segments:    d.segments,
		prefix:      joined,
		middlewares: combined,
	}
}

func (d *DomainGroup) fullPath(path string) string {
	if path == "" || path == "/" {
		if d.prefix == "" {
			return "/"
		}
		return d.prefix
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	if d.prefix == "" || d.prefix == "/" {
		return path
	}
	return d.prefix + path
}

func (d *DomainGroup) registerRoute(method, path string, handler Handler, mw ...Middleware) *Route {
	normalized := normalizeLaravelPath(d.fullPath(path))
	expanded := expandOptionalPath(normalized)

	allMw := make([]Middleware, 0, len(d.middlewares)+len(mw))
	allMw = append(allMw, d.middlewares...)
	allMw = append(allMw, mw...)

	d.app.hasDomainRoutes = true
	var entry *domainRouteEntry
	for _, existing := range d.app.domainRoutes {
		if existing.pattern == d.pattern && existing.method == method {
			entry = existing
			break
		}
	}
	if entry == nil {
		entry = &domainRouteEntry{
			pattern:     d.pattern,
			segments:    d.segments,
			method:      method,
			staticPaths: make(map[string]*compiledRoute),
		}
		d.app.domainRoutes = append(d.app.domainRoutes, entry)
	}

	rt := &Route{
		app:    d.app,
		method: method,
		paths:  expanded,
		domain: d.pattern,
	}

	for _, ep := range expanded {
		compiled := &compiledRoute{
			method:      method,
			path:        ep,
			handler:     handler,
			middlewares: allMw,
		}
		idx := len(d.app.routes)
		d.app.routes = append(d.app.routes, RouteInfo{
			Method: method,
			Path:   ep,
			Domain: d.pattern,
		})
		rt.compiled = append(rt.compiled, compiled)
		rt.routeIndices = append(rt.routeIndices, idx)

		if !strings.ContainsAny(ep, ":*") {
			entry.staticPaths[ep] = compiled
		} else {
			if entry.pathTrie == nil {
				entry.pathTrie = newTrieNode()
			}
			insertTrie(entry.pathTrie, ep, compiled)
		}
	}
	return rt
}

func (d *DomainGroup) Get(path string, handler Handler, mw ...Middleware) *Route {
	return d.registerRoute(http.MethodGet, path, handler, mw...)
}

func (d *DomainGroup) Post(path string, handler Handler, mw ...Middleware) *Route {
	return d.registerRoute(http.MethodPost, path, handler, mw...)
}

func (d *DomainGroup) Put(path string, handler Handler, mw ...Middleware) *Route {
	return d.registerRoute(http.MethodPut, path, handler, mw...)
}

func (d *DomainGroup) Patch(path string, handler Handler, mw ...Middleware) *Route {
	return d.registerRoute(http.MethodPatch, path, handler, mw...)
}

func (d *DomainGroup) Delete(path string, handler Handler, mw ...Middleware) *Route {
	return d.registerRoute(http.MethodDelete, path, handler, mw...)
}

func (d *DomainGroup) GET(path string, handler Handler, mw ...Middleware) *DomainGroup {
	d.registerRoute(http.MethodGet, path, handler, mw...)
	return d
}

func (d *DomainGroup) POST(path string, handler Handler, mw ...Middleware) *DomainGroup {
	d.registerRoute(http.MethodPost, path, handler, mw...)
	return d
}

func (d *DomainGroup) PUT(path string, handler Handler, mw ...Middleware) *DomainGroup {
	d.registerRoute(http.MethodPut, path, handler, mw...)
	return d
}

func (d *DomainGroup) PATCH(path string, handler Handler, mw ...Middleware) *DomainGroup {
	d.registerRoute(http.MethodPatch, path, handler, mw...)
	return d
}

func (d *DomainGroup) DELETE(path string, handler Handler, mw ...Middleware) *DomainGroup {
	d.registerRoute(http.MethodDelete, path, handler, mw...)
	return d
}

// --- MethodOverride, Redirect, View ---

// MethodOverride middleware allows HTML forms to spoof PUT/PATCH/DELETE via
// X-HTTP-Method-Override header or "_method" form field on POST requests.
func MethodOverride() Middleware {
	return func(c *Ctx) error {
		if c.Method() == http.MethodPost {
			override := c.GetHeader("X-HTTP-Method-Override")
			if override == "" {
				override = c.FormValue("_method")
			}
			override = strings.ToUpper(strings.TrimSpace(override))
			if override == http.MethodPut || override == http.MethodPatch || override == http.MethodDelete {
				if c.fastMode {
					c.fastMethod = override
				}
				if c.Request != nil {
					c.Request.Method = override
				}
				if c.app != nil {
					c.params = c.params[:0]
					c.domainParams = c.domainParams[:0]
					matched := c.app.matchRoute(override, c.Path(), c)
					if matched == nil {
						c.overriddenNotFound = true
						c.overriddenRoute = nil
					} else {
						c.overriddenRoute = matched
						c.overriddenNotFound = false
					}
				}
			}
		}
		return c.Next()
	}
}

// Redirect registers a GET route that redirects from -> to with the given HTTP status (default 302).
func (a *App) Redirect(from, to string, status int) *App {
	if status == 0 {
		status = http.StatusFound
	}
	a.GET(from, func(c *Ctx) error {
		return c.Redirect(status, to)
	})
	return a
}

// View registers a GET route that directly renders the named template with static data.
func (a *App) View(path, template string, data any) *App {
	var m map[string]any
	if data != nil {
		if cast, ok := data.(map[string]any); ok {
			m = cast
		} else {
			m = map[string]any{"data": data}
		}
	}
	a.GET(path, func(c *Ctx) error {
		return c.Render(http.StatusOK, template, m)
	})
	return a
}
