package view

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"time"
)

// URLFunc generates a URL for a named route.
type URLFunc func(name string, params map[string]any) (string, error)

// SignedURLFunc generates a signed URL for a named route.
type SignedURLFunc func(name string, params map[string]any, ttl time.Duration, secret ...string) (string, error)

// HelperFunc is a custom template helper function.
type HelperFunc func(args []any, kwargs map[string]any) (any, error)

// Option configures a KilatView Engine.
type Option func(*Engine)

// WithReload enables mtime-based template reloading on every Render (dev mode).
func WithReload(reload bool) Option {
	return func(e *Engine) {
		e.reload = reload
	}
}

// WithExt sets the default template file extension (default ".html").
func WithExt(ext string) Option {
	return func(e *Engine) {
		if ext != "" && !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		e.ext = ext
	}
}

// WithURLFunc configures the route() template helper.
func WithURLFunc(fn URLFunc) Option {
	return func(e *Engine) {
		e.urlFunc = fn
	}
}

// WithSignedURLFunc configures the signed_route() template helper.
func WithSignedURLFunc(fn SignedURLFunc) Option {
	return func(e *Engine) {
		e.signedURLFunc = fn
	}
}

// WithCSRFFunc configures the token generator for csrf_field().
func WithCSRFFunc(fn func() string) Option {
	return func(e *Engine) {
		e.csrfFunc = fn
	}
}

// WithFunc registers a custom helper function callable inside {{ ... }} and {!! ... !!}.
func WithFunc(name string, fn HelperFunc) Option {
	return func(e *Engine) {
		if e.funcs == nil {
			e.funcs = make(map[string]HelperFunc)
		}
		e.funcs[name] = fn
	}
}

type cachedEntry struct {
	tmpl    *compiledTemplate
	modTime time.Time
}

// Engine is the KilatView templating engine implementing kilatgo.ViewEngine.
type Engine struct {
	dir           string
	absDir        string
	ext           string
	reload        bool
	urlFunc       URLFunc
	signedURLFunc SignedURLFunc
	csrfFunc      func() string
	funcs         map[string]HelperFunc

	mu      sync.RWMutex
	cache   map[string]cachedEntry
	bufPool sync.Pool
}

// New creates a new KilatView Engine rooted at dir.
func New(dir string, opts ...Option) (*Engine, error) {
	if strings.TrimSpace(dir) == "" {
		return nil, errors.New("view: template directory is required")
	}
	absDir, err := filepath.Abs(filepath.Clean(dir))
	if err != nil {
		return nil, fmt.Errorf("view: invalid template directory %q: %w", dir, err)
	}
	e := &Engine{
		dir:    dir,
		absDir: absDir,
		ext:    ".html",
		funcs:  make(map[string]HelperFunc),
		cache:  make(map[string]cachedEntry),
		bufPool: sync.Pool{
			New: func() any {
				b := new(bytes.Buffer)
				b.Grow(1024)
				return b
			},
		},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(e)
		}
	}
	return e, nil
}

// SetRouteHelpers wires route() and signed_route() helpers (invoked automatically by kilatgo.New).
func (e *Engine) SetRouteHelpers(
	urlFn func(name string, params map[string]any) (string, error),
	signedFn func(name string, params map[string]any, ttl time.Duration, secret ...string) (string, error),
) {
	if e.urlFunc == nil {
		e.urlFunc = urlFn
	}
	if e.signedURLFunc == nil {
		e.signedURLFunc = signedFn
	}
}

func (e *Engine) resolvePath(name string) (string, error) {
	if name == "" || strings.ContainsRune(name, '\x00') {
		return "", fmt.Errorf("view: invalid template name %q", name)
	}
	// Reject path traversal and absolute paths
	if filepath.IsAbs(name) || strings.HasPrefix(name, "/") || strings.HasPrefix(name, "\\") {
		return "", fmt.Errorf("view: path traversal rejected for %q", name)
	}
	slashName := filepath.ToSlash(name)
	for _, seg := range strings.Split(slashName, "/") {
		if seg == ".." {
			return "", fmt.Errorf("view: path traversal rejected for %q", name)
		}
	}

	rel := filepath.FromSlash(slashName)
	if filepath.Ext(rel) == "" && e.ext != "" {
		rel += e.ext
	}
	joined := filepath.Join(e.absDir, rel)
	absTarget, err := filepath.Abs(filepath.Clean(joined))
	if err != nil {
		return "", err
	}
	prefix := e.absDir + string(filepath.Separator)
	if !strings.HasPrefix(absTarget, prefix) {
		return "", fmt.Errorf("view: path escapes template directory: %q", name)
	}
	return absTarget, nil
}

func (e *Engine) loadTemplate(name string) (*compiledTemplate, error) {
	fullPath, err := e.resolvePath(name)
	if err != nil {
		return nil, err
	}

	if !e.reload {
		e.mu.RLock()
		entry, ok := e.cache[fullPath]
		e.mu.RUnlock()
		if ok {
			return entry.tmpl, nil
		}
	} else {
		info, statErr := os.Stat(fullPath)
		if statErr != nil {
			return nil, fmt.Errorf("view: template %q: %w", name, statErr)
		}
		e.mu.RLock()
		entry, ok := e.cache[fullPath]
		e.mu.RUnlock()
		if ok && !info.ModTime().After(entry.modTime) {
			return entry.tmpl, nil
		}
	}

	info, err := os.Stat(fullPath)
	if err != nil {
		return nil, fmt.Errorf("view: template %q: %w", name, err)
	}
	raw, err := os.ReadFile(fullPath)
	if err != nil {
		return nil, fmt.Errorf("view: read template %q: %w", name, err)
	}

	tokens, err := lex(string(raw))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	tmpl, err := parse(tokens)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}

	e.mu.Lock()
	e.cache[fullPath] = cachedEntry{tmpl: tmpl, modTime: info.ModTime()}
	e.mu.Unlock()

	return tmpl, nil
}

// Render compiles (or loads from cache) the named template and renders it with data.
func (e *Engine) Render(name string, data map[string]any) (string, error) {
	buf := e.bufPool.Get().(*bytes.Buffer)
	buf.Reset()
	defer e.bufPool.Put(buf)

	ec := &evalContext{
		engine: e,
		scopes: make([]map[string]any, 0, 4),
	}
	if data != nil {
		ec.push(data)
	} else {
		ec.push(map[string]any{})
	}

	sections := make(map[string]string)
	visitedExtends := make(map[string]bool)
	visitedIncludes := make(map[string]bool)

	if err := e.renderWithLayout(name, ec, buf, sections, visitedExtends, visitedIncludes); err != nil {
		return "", err
	}
	return buf.String(), nil
}

func (e *Engine) renderWithLayout(
	name string,
	ec *evalContext,
	out *bytes.Buffer,
	sections map[string]string,
	visitedExtends map[string]bool,
	visitedIncludes map[string]bool,
) error {
	if visitedExtends[name] {
		return fmt.Errorf("view: circular @extends detected for %q", name)
	}
	visitedExtends[name] = true

	tmpl, err := e.loadTemplate(name)
	if err != nil {
		return err
	}

	if tmpl.extends == "" {
		return e.execNodes(tmpl.nodes, ec, out, sections, visitedIncludes)
	}

	// Render child nodes to populate sections (discarding non-section whitespace/output when extending)
	var childBuf bytes.Buffer
	if err := e.execNodes(tmpl.nodes, ec, &childBuf, sections, visitedIncludes); err != nil {
		return err
	}

	parentVal, err := ec.eval(tmpl.extends)
	if err != nil {
		return err
	}
	parentName := fmt.Sprint(parentVal)
	return e.renderWithLayout(parentName, ec, out, sections, visitedExtends, visitedIncludes)
}

func (e *Engine) execNodes(
	nodes []node,
	ec *evalContext,
	out *bytes.Buffer,
	sections map[string]string,
	visitedIncludes map[string]bool,
) error {
	for _, n := range nodes {
		switch nd := n.(type) {
		case textNode:
			out.WriteString(nd.text)

		case exprNode:
			val, err := ec.eval(nd.expr)
			if err != nil {
				return err
			}
			if val == nil {
				continue
			}
			s := fmt.Sprint(val)
			if nd.raw {
				out.WriteString(s)
			} else {
				escapeHTMLInto(out, s)
			}

		case ifNode:
			matched := false
			for _, br := range nd.branches {
				val, err := ec.eval(br.cond)
				if err != nil {
					return err
				}
				if isTruthy(val) {
					matched = true
					if err := e.execNodes(br.body, ec, out, sections, visitedIncludes); err != nil {
						return err
					}
					break
				}
			}
			if !matched && len(nd.elseBody) > 0 {
				if err := e.execNodes(nd.elseBody, ec, out, sections, visitedIncludes); err != nil {
					return err
				}
			}

		case forNode:
			listVal, err := ec.eval(nd.listExpr)
			if err != nil {
				return err
			}
			items := toSlice(listVal)
			if len(items) == 0 {
				if len(nd.emptyBody) > 0 {
					if err := e.execNodes(nd.emptyBody, ec, out, sections, visitedIncludes); err != nil {
						return err
					}
				}
				continue
			}

			frame := make(map[string]any, 3)
			ec.push(frame)
			total := len(items)
			for idx, item := range items {
				if nd.keyVar != "" {
					frame[nd.keyVar] = idx
				}
				frame[nd.valVar] = item
				frame["loop"] = map[string]any{
					"index": idx,
					"first": idx == 0,
					"last":  idx == total-1,
					"count": total,
				}
				if err := e.execNodes(nd.body, ec, out, sections, visitedIncludes); err != nil {
					ec.pop()
					return err
				}
			}
			ec.pop()

		case sectionNode:
			nameVal, err := ec.eval(nd.nameExpr)
			if err != nil {
				return err
			}
			secName := fmt.Sprint(nameVal)
			// Child sections take precedence over parent sections
			if _, exists := sections[secName]; !exists {
				var secBuf bytes.Buffer
				if err := e.execNodes(nd.body, ec, &secBuf, sections, visitedIncludes); err != nil {
					return err
				}
				sections[secName] = secBuf.String()
			}

		case yieldNode:
			nameVal, err := ec.eval(nd.nameExpr)
			if err != nil {
				return err
			}
			secName := fmt.Sprint(nameVal)
			if content, ok := sections[secName]; ok {
				out.WriteString(content)
			} else if nd.defaultExpr != "" {
				defVal, err := ec.eval(nd.defaultExpr)
				if err != nil {
					return err
				}
				if defVal != nil {
					out.WriteString(fmt.Sprint(defVal))
				}
			}

		case includeNode:
			nameVal, err := ec.eval(nd.nameExpr)
			if err != nil {
				return err
			}
			incName := fmt.Sprint(nameVal)
			if visitedIncludes[incName] {
				return fmt.Errorf("view: circular @include detected for %q", incName)
			}
			visitedIncludes[incName] = true
			incTmpl, err := e.loadTemplate(incName)
			if err != nil {
				delete(visitedIncludes, incName)
				return err
			}
			err = e.execNodes(incTmpl.nodes, ec, out, sections, visitedIncludes)
			delete(visitedIncludes, incName)
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func toSlice(v any) []any {
	if v == nil {
		return nil
	}
	switch s := v.(type) {
	case []any:
		return s
	case []string:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out
	case []map[string]any:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out
	case []int:
		out := make([]any, len(s))
		for i, x := range s {
			out[i] = x
		}
		return out
	}

	rv := reflect.ValueOf(v)
	if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
		return nil
	}
	n := rv.Len()
	out := make([]any, n)
	for i := 0; i < n; i++ {
		out[i] = rv.Index(i).Interface()
	}
	return out
}
