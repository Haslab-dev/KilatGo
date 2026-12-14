package kilatgo

import (
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"strings"
)

// Param represents a single URL path parameter.
type Param struct {
	Key   string
	Value string
}

// Ctx is a lightweight, pooled request context inspired by KilatJS.
type Ctx struct {
	Request *http.Request
	Writer  http.ResponseWriter

	params     []Param
	query      url.Values
	queryReady bool
	rawQuery   string
	state      map[string]any

	// Middleware chain state
	handlers []Middleware
	final    Handler
	index    int
}

func (c *Ctx) reset(w http.ResponseWriter, r *http.Request, rawQuery string) {
	c.Writer = w
	c.Request = r
	c.params = c.params[:0]
	c.queryReady = false
	c.query = nil
	c.rawQuery = rawQuery
	if c.state != nil {
		clear(c.state)
	}
	c.handlers = nil
	c.final = nil
	c.index = -1
}

// Param returns a path parameter by name, or empty string if not present.
func (c *Ctx) Param(name string) string {
	for i := range c.params {
		if c.params[i].Key == name {
			return c.params[i].Value
		}
	}
	return ""
}

// Query returns a query string parameter by name, lazily parsing the raw query.
func (c *Ctx) Query(name string) string {
	if !c.queryReady {
		if c.rawQuery == "" {
			return ""
		}
		// Fast path for simple single/multi-param queries without full map allocation
		if v, ok := fastQueryLookup(c.rawQuery, name); ok {
			return v
		}
		c.query, _ = url.ParseQuery(c.rawQuery)
		c.queryReady = true
	}
	return c.query.Get(name)
}

func fastQueryLookup(rawQuery, key string) (string, bool) {
	if strings.ContainsAny(rawQuery, "%+") {
		return "", false
	}
	s := rawQuery
	for len(s) > 0 {
		var pair string
		if idx := strings.IndexByte(s, '&'); idx >= 0 {
			pair = s[:idx]
			s = s[idx+1:]
		} else {
			pair = s
			s = ""
		}
		if eq := strings.IndexByte(pair, '='); eq >= 0 {
			if pair[:eq] == key {
				return pair[eq+1:], true
			}
		} else if pair == key {
			return "", true
		}
	}
	return "", true
}

// Set stores a value in the per-request state map.
func (c *Ctx) Set(key string, val any) {
	if c.state == nil {
		c.state = make(map[string]any, 4)
	}
	c.state[key] = val
}

// Get retrieves a value from the per-request state map.
func (c *Ctx) Get(key string) (any, bool) {
	if c.state == nil {
		return nil, false
	}
	v, ok := c.state[key]
	return v, ok
}

// Status sets the HTTP status code on the response.
func (c *Ctx) Status(code int) *Ctx {
	c.Writer.WriteHeader(code)
	return c
}

// Header sets a response header.
func (c *Ctx) Header(key, val string) *Ctx {
	c.Writer.Header().Set(key, val)
	return c
}

// Text writes a plain-text response.
func (c *Ctx) Text(code int, body string) error {
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Writer.WriteHeader(code)
	_, err := io.WriteString(c.Writer, body)
	return err
}

// HTML writes an HTML response (HTML-first SSR friendly).
func (c *Ctx) HTML(code int, html string) error {
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.Writer.WriteHeader(code)
	_, err := io.WriteString(c.Writer, html)
	return err
}

// JSON writes a JSON response.
func (c *Ctx) JSON(code int, v any) error {
	c.Writer.Header().Set("Content-Type", "application/json")
	c.Writer.WriteHeader(code)
	return json.NewEncoder(c.Writer).Encode(v)
}

// RawJSON writes pre-encoded JSON bytes without reflection overhead.
func (c *Ctx) RawJSON(code int, b []byte) error {
	c.Writer.Header().Set("Content-Type", "application/json")
	c.Writer.WriteHeader(code)
	_, err := c.Writer.Write(b)
	return err
}

// BindJSON decodes the request body JSON into dst.
func (c *Ctx) BindJSON(dst any) error {
	if c.Request.Body == nil {
		return io.EOF
	}
	defer c.Request.Body.Close()
	return json.NewDecoder(c.Request.Body).Decode(dst)
}

// Redirect sends an HTTP redirect response.
func (c *Ctx) Redirect(code int, location string) error {
	http.Redirect(c.Writer, c.Request, location, code)
	return nil
}

// Next executes the next middleware or final route handler in the chain.
func (c *Ctx) Next() error {
	c.index++
	if c.index < len(c.handlers) {
		return c.handlers[c.index](c)
	}
	if c.final != nil {
		return c.final(c)
	}
	return nil
}
