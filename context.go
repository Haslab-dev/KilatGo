package kilatgo

import (
	"encoding/json"
	"encoding/xml"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Param represents a single URL path parameter.
type Param struct {
	Key   string
	Value string
}

// Ctx is a lightweight, pooled request context with Fiber-compatible ergonomics.
type Ctx struct {
	Request *http.Request
	Writer  http.ResponseWriter

	params       []Param
	domainParams []Param
	query        url.Values
	queryReady   bool
	rawQuery     string
	state        map[string]any

	app                *App
	overriddenRoute    *compiledRoute
	overriddenNotFound bool

	statusCode int
	bodyBytes  []byte
	bodyRead   bool
	bodyLimit  int64

	// Middleware chain state
	handlers []Middleware
	final    Handler
	index    int

	// Zero-alloc native HTTP/1.1 fast engine state
	fastMode        bool
	fastMethod      string
	fastPath        string
	fastOrigURI     string
	fastRemoteAddr  string
	fastKeepAlive   bool
	fastWritten     bool
	fastRespCT      string
	fastReqHeaders  []rawHeader
	fastRespHeaders []rawHeader
	urlScratch      []byte
	hdrScratch      []byte
	outBuf          []byte
}

func (c *Ctx) reset(w http.ResponseWriter, r *http.Request, rawQuery string, bodyLimit int64) {
	c.fastMode = false
	c.Writer = w
	c.Request = r
	c.params = c.params[:0]
	c.domainParams = c.domainParams[:0]
	c.overriddenRoute = nil
	c.overriddenNotFound = false
	c.queryReady = false
	c.query = nil
	c.rawQuery = rawQuery
	if c.state != nil {
		clear(c.state)
	}
	c.statusCode = http.StatusOK
	c.bodyBytes = c.bodyBytes[:0]
	c.bodyRead = false
	c.bodyLimit = bodyLimit
	c.handlers = nil
	c.final = nil
	c.index = -1
}

func (c *Ctx) resetFast(method, path, rawQuery, remoteAddr string, keepAlive bool, bodyLimit int64) {
	c.fastMode = true
	c.Writer = nil
	c.Request = nil
	c.fastMethod = method
	c.fastPath = path
	c.fastOrigURI = path
	c.fastRemoteAddr = remoteAddr
	c.fastKeepAlive = keepAlive
	c.fastWritten = false
	c.fastRespCT = ""
	c.fastReqHeaders = c.fastReqHeaders[:0]
	c.fastRespHeaders = c.fastRespHeaders[:0]
	c.params = c.params[:0]
	c.domainParams = c.domainParams[:0]
	c.overriddenRoute = nil
	c.overriddenNotFound = false
	c.queryReady = false
	c.query = nil
	c.rawQuery = rawQuery
	if c.state != nil {
		clear(c.state)
	}
	c.statusCode = http.StatusOK
	c.bodyBytes = c.bodyBytes[:0]
	c.bodyRead = false
	c.bodyLimit = bodyLimit
	c.handlers = nil
	c.final = nil
	c.index = -1
}

// Method returns the HTTP request method.
func (c *Ctx) Method() string {
	if c.fastMode {
		return c.fastMethod
	}
	return c.Request.Method
}

// Path returns the URL path.
func (c *Ctx) Path() string {
	if c.fastMode {
		return c.fastPath
	}
	return c.Request.URL.Path
}

// OriginalURL returns the original request URI (path + query).
func (c *Ctx) OriginalURL() string {
	if c.fastMode && c.Request == nil {
		if c.rawQuery != "" {
			return c.fastPath + "?" + c.rawQuery
		}
		return c.fastPath
	}
	return c.Request.RequestURI
}

// Protocol returns "https" if TLS is present or X-Forwarded-Proto is https, else "http".
func (c *Ctx) Protocol() string {
	if c.Request != nil && c.Request.TLS != nil {
		return "https"
	}
	if proto := c.GetHeader("X-Forwarded-Proto"); proto != "" {
		return proto
	}
	return "http"
}

// Hostname returns the host name without port.
func (c *Ctx) Hostname() string {
	host := ""
	if c.fastMode && c.Request == nil {
		host = c.GetHeader("Host")
	} else if c.Request != nil {
		host = c.Request.Host
	}
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

// IP returns the client IP address (checking X-Forwarded-For / X-Real-IP first).
func (c *Ctx) IP() string {
	if xff := c.GetHeader("X-Forwarded-For"); xff != "" {
		if idx := strings.IndexByte(xff, ','); idx > 0 {
			return strings.TrimSpace(xff[:idx])
		}
		return strings.TrimSpace(xff)
	}
	if xri := c.GetHeader("X-Real-IP"); xri != "" {
		return strings.TrimSpace(xri)
	}
	remote := c.fastRemoteAddr
	if c.Request != nil {
		remote = c.Request.RemoteAddr
	}
	if h, _, err := net.SplitHostPort(remote); err == nil {
		return h
	}
	return remote
}

// GetHeader returns a request header value (with optional default).
func (c *Ctx) GetHeader(key string, defaultVal ...string) string {
	if c.fastMode && c.Request == nil {
		for i := range c.fastReqHeaders {
			if strings.EqualFold(c.fastReqHeaders[i].key, key) {
				return c.fastReqHeaders[i].val
			}
		}
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return ""
	}
	if v := c.Request.Header.Get(key); v != "" {
		return v
	}
	if len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return ""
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

// DomainParam returns a domain parameter extracted from the Host header, or empty string if not present.
func (c *Ctx) DomainParam(name string) string {
	for i := range c.domainParams {
		if c.domainParams[i].Key == name {
			return c.domainParams[i].Value
		}
	}
	return ""
}

// Params returns a path parameter by name with an optional default value (Fiber-compatible).
func (c *Ctx) Params(key string, defaultVal ...string) string {
	if v := c.Param(key); v != "" {
		return v
	}
	if len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return ""
}

// ParamsInt returns a path parameter parsed as an integer.
func (c *Ctx) ParamsInt(key string, defaultVal ...int) (int, error) {
	v := c.Param(key)
	if v == "" {
		if len(defaultVal) > 0 {
			return defaultVal[0], nil
		}
		return 0, errors.New("param not found")
	}
	return strconv.Atoi(v)
}

// Query returns a query string parameter by name with optional default, lazily parsing rawQuery.
func (c *Ctx) Query(name string, defaultVal ...string) string {
	if !c.queryReady {
		if c.rawQuery == "" {
			if len(defaultVal) > 0 {
				return defaultVal[0]
			}
			return ""
		}
		if v, ok := fastQueryLookup(c.rawQuery, name); ok {
			if v == "" && len(defaultVal) > 0 {
				return defaultVal[0]
			}
			return v
		}
		c.query, _ = url.ParseQuery(c.rawQuery)
		c.queryReady = true
	}
	v := c.query.Get(name)
	if v == "" && len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return v
}

// QueryInt parses a query parameter as an integer.
func (c *Ctx) QueryInt(name string, defaultVal ...int) int {
	v := c.Query(name)
	if v == "" {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return 0
	}
	return n
}

// QueryBool parses a query parameter as a boolean.
func (c *Ctx) QueryBool(name string, defaultVal ...bool) bool {
	v := c.Query(name)
	if v == "" {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return false
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return false
	}
	return b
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

// Locals gets or sets a local value in the per-request state (Fiber-compatible).
func (c *Ctx) Locals(key string, value ...any) any {
	if len(value) > 0 {
		c.Set(key, value[0])
		return value[0]
	}
	v, _ := c.Get(key)
	return v
}

// Cookie returns the value of a request cookie by name.
func (c *Ctx) Cookie(name string, defaultVal ...string) string {
	if c.fastMode && c.Request == nil {
		raw := c.GetHeader("Cookie")
		for _, part := range strings.Split(raw, ";") {
			if eq := strings.IndexByte(part, '='); eq > 0 {
				if strings.TrimSpace(part[:eq]) == name {
					return strings.TrimSpace(part[eq+1:])
				}
			}
		}
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return ""
	}
	cookie, err := c.Request.Cookie(name)
	if err != nil {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return ""
	}
	return cookie.Value
}

// SetCookie sets a response cookie.
func (c *Ctx) SetCookie(cookie *http.Cookie) {
	if c.fastMode {
		if v := cookie.String(); v != "" {
			c.Append("Set-Cookie", v)
		}
		return
	}
	http.SetCookie(c.Writer, cookie)
}

// ClearCookie expires a response cookie.
func (c *Ctx) ClearCookie(names ...string) {
	for _, name := range names {
		c.SetCookie(&http.Cookie{
			Name:   name,
			Value:  "",
			Path:   "/",
			MaxAge: -1,
		})
	}
}

// Body reads and caches the raw request body respecting BodyLimit.
func (c *Ctx) Body() ([]byte, error) {
	if c.bodyRead {
		return c.bodyBytes, nil
	}
	if c.Request.Body == nil {
		c.bodyRead = true
		return nil, nil
	}
	var reader io.Reader = c.Request.Body
	if c.bodyLimit > 0 {
		reader = io.LimitReader(c.Request.Body, c.bodyLimit+1)
	}
	data, err := io.ReadAll(reader)
	_ = c.Request.Body.Close()
	if err != nil {
		return nil, err
	}
	if c.bodyLimit > 0 && int64(len(data)) > c.bodyLimit {
		return nil, ErrBodyTooLarge
	}
	c.bodyBytes = data
	c.bodyRead = true
	return c.bodyBytes, nil
}

// BindJSON decodes the request body JSON into dst.
func (c *Ctx) BindJSON(dst any) error {
	if c.fastMode {
		if len(c.bodyBytes) == 0 {
			return io.EOF
		}
		return json.Unmarshal(c.bodyBytes, dst)
	}
	if c.Request.Body == nil {
		return io.EOF
	}
	defer c.Request.Body.Close()
	if c.bodyLimit > 0 {
		return json.NewDecoder(io.LimitReader(c.Request.Body, c.bodyLimit)).Decode(dst)
	}
	return json.NewDecoder(c.Request.Body).Decode(dst)
}

// BodyParser parses JSON, form-urlencoded, or XML request bodies into dst (Fiber-compatible).
func (c *Ctx) BodyParser(dst any) error {
	ct := strings.ToLower(c.GetHeader("Content-Type"))
	if strings.Contains(ct, "application/json") || ct == "" {
		return c.BindJSON(dst)
	}
	if strings.Contains(ct, "application/x-www-form-urlencoded") {
		if c.fastMode && c.Request == nil {
			vals, err := url.ParseQuery(string(c.bodyBytes))
			if err != nil {
				return err
			}
			if m, ok := dst.(*map[string]string); ok {
				out := make(map[string]string, len(vals))
				for k, v := range vals {
					if len(v) > 0 {
						out[k] = v[0]
					}
				}
				*m = out
				return nil
			}
			b, err := json.Marshal(vals)
			if err != nil {
				return err
			}
			return json.Unmarshal(b, dst)
		}
		if err := c.Request.ParseForm(); err != nil {
			return err
		}
		if m, ok := dst.(*map[string]string); ok {
			out := make(map[string]string, len(c.Request.PostForm))
			for k, v := range c.Request.PostForm {
				if len(v) > 0 {
					out[k] = v[0]
				}
			}
			*m = out
			return nil
		}
		b, err := json.Marshal(c.Request.PostForm)
		if err != nil {
			return err
		}
		return json.Unmarshal(b, dst)
	}
	if strings.Contains(ct, "application/xml") || strings.Contains(ct, "text/xml") {
		raw, err := c.Body()
		if err != nil {
			return err
		}
		return xml.Unmarshal(raw, dst)
	}
	return c.BindJSON(dst)
}

// Status sets the HTTP status code for the response.
func (c *Ctx) Status(code int) *Ctx {
	c.statusCode = code
	return c
}

// ResponseStatus returns the current response status code.
func (c *Ctx) ResponseStatus() int {
	return c.statusCode
}

// Header sets a response header.
func (c *Ctx) Header(key, val string) *Ctx {
	if c.fastMode {
		if strings.EqualFold(key, "Content-Type") {
			c.fastRespCT = val
		} else {
			c.fastRespHeaders = append(c.fastRespHeaders, rawHeader{key: key, val: val})
		}
		return c
	}
	c.Writer.Header().Set(key, val)
	return c
}

// SetHeader is an alias for Header.
func (c *Ctx) SetHeader(key, val string) *Ctx {
	return c.Header(key, val)
}

// Append appends a value to a response header.
func (c *Ctx) Append(key, val string) *Ctx {
	if c.fastMode {
		c.fastRespHeaders = append(c.fastRespHeaders, rawHeader{key: key, val: val})
		return c
	}
	c.Writer.Header().Add(key, val)
	return c
}

// Type sets the Content-Type header based on a file extension or MIME type.
func (c *Ctx) Type(ext string) *Ctx {
	ct := ext
	if !strings.Contains(ext, "/") {
		if !strings.HasPrefix(ext, ".") {
			ext = "." + ext
		}
		if m := mime.TypeByExtension(ext); m != "" {
			ct = m
		}
	}
	return c.Header("Content-Type", ct)
}

// SendStatus writes only the given HTTP status code.
func (c *Ctx) SendStatus(code int) error {
	if c.fastMode {
		return c.fastWriteResponse(code, "", nil)
	}
	c.statusCode = code
	c.Writer.WriteHeader(code)
	return nil
}

// SendString writes a plain-text response using the current status code (default 200).
func (c *Ctx) SendString(body string) error {
	if c.fastMode {
		return c.fastWriteString(c.statusCode, "text/plain; charset=utf-8", body)
	}
	if c.Writer.Header().Get("Content-Type") == "" {
		c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	}
	c.Writer.WriteHeader(c.statusCode)
	_, err := io.WriteString(c.Writer, body)
	return err
}

// SendBytes writes raw bytes using the current status code (default 200).
func (c *Ctx) SendBytes(body []byte) error {
	if c.fastMode {
		return c.fastWriteResponse(c.statusCode, "application/octet-stream", body)
	}
	c.Writer.WriteHeader(c.statusCode)
	_, err := c.Writer.Write(body)
	return err
}

// SendStream copies from r to the response writer.
func (c *Ctx) SendStream(r io.Reader) error {
	c.Writer.WriteHeader(c.statusCode)
	_, err := io.Copy(c.Writer, r)
	return err
}

// Text writes a plain-text response with explicit status code.
func (c *Ctx) Text(code int, body string) error {
	if c.fastMode {
		return c.fastWriteString(code, "text/plain; charset=utf-8", body)
	}
	c.statusCode = code
	c.Writer.Header().Set("Content-Type", "text/plain; charset=utf-8")
	c.Writer.WriteHeader(code)
	_, err := io.WriteString(c.Writer, body)
	return err
}

// Render renders a template using Config.Views and writes an HTML response.
func (c *Ctx) Render(status int, name string, data map[string]any) error {
	if c.app == nil || c.app.config.Views == nil {
		return errors.New("kilatgo: view engine not configured")
	}
	html, err := c.app.config.Views.Render(name, data)
	if err != nil {
		return err
	}
	return c.HTML(status, html)
}

// HTML writes an HTML response (HTML-first SSR friendly).
func (c *Ctx) HTML(code int, html string) error {
	if c.fastMode {
		return c.fastWriteString(code, "text/html; charset=utf-8", html)
	}
	c.statusCode = code
	c.Writer.Header().Set("Content-Type", "text/html; charset=utf-8")
	c.Writer.WriteHeader(code)
	_, err := io.WriteString(c.Writer, html)
	return err
}

// JSON writes a JSON response.
func (c *Ctx) JSON(code int, v any) error {
	if c.fastMode {
		pe := jsonEncPool.Get().(*pooledJSONEncoder)
		pe.buf.Reset()
		err := pe.enc.Encode(v)
		if err != nil {
			jsonEncPool.Put(pe)
			return err
		}
		b := pe.buf.Bytes()
		if len(b) > 0 && b[len(b)-1] == '\n' {
			b = b[:len(b)-1]
		}
		werr := c.fastWriteResponse(code, "application/json", b)
		jsonEncPool.Put(pe)
		return werr
	}
	c.statusCode = code
	c.Writer.Header().Set("Content-Type", "application/json")
	c.Writer.WriteHeader(code)
	return json.NewEncoder(c.Writer).Encode(v)
}

// JSONP writes a JSONP response with the given callback name (default "callback").
func (c *Ctx) JSONP(v any, callback ...string) error {
	cb := "callback"
	if len(callback) > 0 && callback[0] != "" {
		cb = callback[0]
	}
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	if c.fastMode {
		return c.fastWriteString(c.statusCode, "application/javascript; charset=utf-8", cb+"("+string(b)+");")
	}
	c.Writer.Header().Set("Content-Type", "application/javascript; charset=utf-8")
	c.Writer.WriteHeader(c.statusCode)
	_, err = io.WriteString(c.Writer, cb+"("+string(b)+");")
	return err
}

// XML writes an XML response.
func (c *Ctx) XML(code int, v any) error {
	c.statusCode = code
	c.Writer.Header().Set("Content-Type", "application/xml; charset=utf-8")
	c.Writer.WriteHeader(code)
	return xml.NewEncoder(c.Writer).Encode(v)
}

// RawJSON writes pre-encoded JSON bytes without reflection overhead.
func (c *Ctx) RawJSON(code int, b []byte) error {
	if c.fastMode {
		return c.fastWriteResponse(code, "application/json", b)
	}
	c.statusCode = code
	c.Writer.Header().Set("Content-Type", "application/json")
	c.Writer.WriteHeader(code)
	_, err := c.Writer.Write(b)
	return err
}

// SendFile serves a file from disk with RFC 9110 Byte-Range (206 Partial Content) support.
func (c *Ctx) SendFile(file string) error {
	if c.fastMode {
		data, err := os.ReadFile(file)
		if err != nil {
			return c.SendStatus(http.StatusNotFound)
		}
		ct := mime.TypeByExtension(filepath.Ext(file))
		if ct == "" {
			ct = http.DetectContentType(data)
		}
		c.Header("Accept-Ranges", "bytes")
		if rng := c.GetHeader("Range"); strings.HasPrefix(rng, "bytes=") {
			spec := strings.TrimPrefix(rng, "bytes=")
			if dash := strings.IndexByte(spec, '-'); dash >= 0 {
				total := len(data)
				start, err1 := strconv.Atoi(spec[:dash])
				end := total - 1
				var err2 error
				if dash+1 < len(spec) {
					end, err2 = strconv.Atoi(spec[dash+1:])
				}
				if err1 != nil || err2 != nil || start < 0 || start >= total || end < start {
					c.Header("Content-Range", "bytes */"+strconv.Itoa(total))
					return c.SendStatus(http.StatusRequestedRangeNotSatisfiable)
				}
				if end >= total {
					end = total - 1
				}
				c.Header("Content-Range", "bytes "+strconv.Itoa(start)+"-"+strconv.Itoa(end)+"/"+strconv.Itoa(total))
				return c.fastWriteResponse(http.StatusPartialContent, ct, data[start:end+1])
			}
		}
		return c.fastWriteResponse(http.StatusOK, ct, data)
	}
	http.ServeFile(c.Writer, c.Request, file)
	return nil
}

// Download prompts the client to download the file with Content-Disposition attachment.
func (c *Ctx) Download(file string, filename ...string) error {
	name := filepath.Base(file)
	if len(filename) > 0 && filename[0] != "" {
		name = filename[0]
	}
	c.Header("Content-Disposition", `attachment; filename="`+name+`"`)
	return c.SendFile(file)
}

// Redirect sends an HTTP redirect response.
func (c *Ctx) Redirect(code int, location string) error {
	c.statusCode = code
	if c.fastMode {
		c.Header("Location", location)
		return c.fastWriteResponse(code, "", nil)
	}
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
