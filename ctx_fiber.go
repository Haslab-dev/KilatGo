package kilatgo

import (
	"bufio"
	"context"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
)

// Fiber v2/v3 Extended Ctx Parity Methods

// Context returns the underlying request context.Context.
func (c *Ctx) Context() context.Context {
	return c.Request.Context()
}

// SetUserContext attaches a custom context.Context to the underlying request.
func (c *Ctx) SetUserContext(ctx context.Context) {
	c.Request = c.Request.WithContext(ctx)
}

// BaseURL returns protocol + "://" + host (e.g. "http://example.com:8080").
func (c *Ctx) BaseURL() string {
	return c.Protocol() + "://" + c.Request.Host
}

// Scheme returns the request scheme ("http" or "https").
func (c *Ctx) Scheme() string {
	return c.Protocol()
}

// Port returns the remote port of the client connection.
func (c *Ctx) Port() string {
	if _, p, err := net.SplitHostPort(c.Request.RemoteAddr); err == nil {
		return p
	}
	return ""
}

// IPs returns the slice of IP addresses parsed from X-Forwarded-For.
func (c *Ctx) IPs() []string {
	xff := c.Request.Header.Get("X-Forwarded-For")
	if xff == "" {
		return nil
	}
	parts := strings.Split(xff, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// Secure returns true if the request was made over HTTPS.
func (c *Ctx) Secure() bool {
	return c.Protocol() == "https"
}

// XHR returns true if X-Requested-With is XMLHttpRequest.
func (c *Ctx) XHR() bool {
	return strings.EqualFold(c.Request.Header.Get("X-Requested-With"), "xmlhttprequest")
}

// Subdomains returns the subdomain segments of the request hostname.
func (c *Ctx) Subdomains(offset ...int) []string {
	off := 2
	if len(offset) > 0 {
		off = offset[0]
	}
	parts := strings.Split(c.Hostname(), ".")
	if len(parts) <= off {
		return nil
	}
	return parts[:len(parts)-off]
}

// AllParams returns all path parameters as a map.
func (c *Ctx) AllParams() map[string]string {
	m := make(map[string]string, len(c.params))
	for _, p := range c.params {
		m[p.Key] = p.Value
	}
	return m
}

// Queries returns all query string parameters as a map.
func (c *Ctx) Queries() map[string]string {
	if !c.queryReady {
		if c.rawQuery != "" {
			c.query, _ = url.ParseQuery(c.rawQuery)
		}
		c.queryReady = true
	}
	out := make(map[string]string, len(c.query))
	for k, v := range c.query {
		if len(v) > 0 {
			out[k] = v[0]
		}
	}
	return out
}

// QueryFloat parses a query parameter as a float64.
func (c *Ctx) QueryFloat(name string, defaultVal ...float64) float64 {
	v := c.Query(name)
	if v == "" {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return 0
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		if len(defaultVal) > 0 {
			return defaultVal[0]
		}
		return 0
	}
	return f
}

// FormValue returns the first value for the named component of the form body.
func (c *Ctx) FormValue(key string, defaultVal ...string) string {
	if v := c.Request.FormValue(key); v != "" {
		return v
	}
	if len(defaultVal) > 0 {
		return defaultVal[0]
	}
	return ""
}

// MultipartForm parses and returns the multipart form.
func (c *Ctx) MultipartForm() (*multipart.Form, error) {
	limit := c.bodyLimit
	if limit <= 0 {
		limit = 32 << 20
	}
	if err := c.Request.ParseMultipartForm(limit); err != nil {
		return nil, err
	}
	return c.Request.MultipartForm, nil
}

// FormFile returns the first file for the provided form key.
func (c *Ctx) FormFile(key string) (*multipart.FileHeader, error) {
	_, fh, err := c.Request.FormFile(key)
	return fh, err
}

// SaveFile saves an uploaded multipart.FileHeader to disk at path.
func (c *Ctx) SaveFile(fh *multipart.FileHeader, path string) error {
	src, err := fh.Open()
	if err != nil {
		return err
	}
	defer src.Close()
	dst, err := os.Create(path)
	if err != nil {
		return err
	}
	defer dst.Close()
	_, err = io.Copy(dst, src)
	return err
}

// GetReqHeaders returns all incoming request headers.
func (c *Ctx) GetReqHeaders() map[string][]string {
	return c.Request.Header
}

// GetRespHeaders returns all outgoing response headers.
func (c *Ctx) GetRespHeaders() map[string][]string {
	return c.Writer.Header()
}

// Is returns true if the incoming request's Content-Type matches ext (e.g. "json", "html", "xml").
func (c *Ctx) Is(ext string) bool {
	ct := strings.ToLower(c.Request.Header.Get("Content-Type"))
	ext = strings.TrimPrefix(strings.ToLower(ext), ".")
	return strings.Contains(ct, ext)
}

// Accepts performs simple Accept header content negotiation and returns the first matching offer.
func (c *Ctx) Accepts(offers ...string) string {
	return negotiateHeader(c.Request.Header.Get("Accept"), offers...)
}

// AcceptsEncodings negotiates Accept-Encoding against offers.
func (c *Ctx) AcceptsEncodings(offers ...string) string {
	return negotiateHeader(c.Request.Header.Get("Accept-Encoding"), offers...)
}

// AcceptsCharsets negotiates Accept-Charset against offers.
func (c *Ctx) AcceptsCharsets(offers ...string) string {
	return negotiateHeader(c.Request.Header.Get("Accept-Charset"), offers...)
}

// AcceptsLanguages negotiates Accept-Language against offers.
func (c *Ctx) AcceptsLanguages(offers ...string) string {
	return negotiateHeader(c.Request.Header.Get("Accept-Language"), offers...)
}

func negotiateHeader(header string, offers ...string) string {
	if len(offers) == 0 {
		return ""
	}
	if header == "" || strings.Contains(header, "*/*") || header == "*" {
		return offers[0]
	}
	lower := strings.ToLower(header)
	for _, offer := range offers {
		if strings.Contains(lower, strings.ToLower(offer)) {
			return offer
		}
	}
	return ""
}

// Send writes raw bytes (Fiber alias for SendBytes).
func (c *Ctx) Send(body []byte) error {
	return c.SendBytes(body)
}

// Write implements io.Writer on Ctx.
func (c *Ctx) Write(p []byte) (int, error) {
	return c.Writer.Write(p)
}

// WriteString writes a string directly to the response writer.
func (c *Ctx) WriteString(s string) (int, error) {
	return io.WriteString(c.Writer, s)
}

// Format performs content-negotiated response serialization (JSON, XML, HTML, Text).
func (c *Ctx) Format(body any) error {
	accept := c.Accepts("application/json", "text/html", "application/xml", "text/plain")
	switch accept {
	case "application/json":
		return c.JSON(c.statusCode, body)
	case "application/xml":
		return c.XML(c.statusCode, body)
	case "text/html":
		if s, ok := body.(string); ok {
			return c.HTML(c.statusCode, s)
		}
		return c.JSON(c.statusCode, body)
	default:
		if s, ok := body.(string); ok {
			return c.Text(c.statusCode, s)
		}
		return c.JSON(c.statusCode, body)
	}
}

// Vary adds fields to the Vary response header.
func (c *Ctx) Vary(fields ...string) *Ctx {
	if len(fields) == 0 {
		return c
	}
	existing := c.Writer.Header().Get("Vary")
	joined := strings.Join(fields, ", ")
	if existing != "" {
		c.Writer.Header().Set("Vary", existing+", "+joined)
	} else {
		c.Writer.Header().Set("Vary", joined)
	}
	return c
}

// Location sets the Location response header.
func (c *Ctx) Location(path string) *Ctx {
	c.Writer.Header().Set("Location", path)
	return c
}

// Links sets the Link HTTP header from alternating url, rel pairs.
func (c *Ctx) Links(link ...string) *Ctx {
	var parts []string
	for i := 0; i+1 < len(link); i += 2 {
		parts = append(parts, "<"+link[i]+">; rel=\""+link[i+1]+"\"")
	}
	if len(parts) > 0 {
		c.Writer.Header().Set("Link", strings.Join(parts, ", "))
	}
	return c
}

// Attachment sets Content-Disposition to attachment (optionally with filename).
func (c *Ctx) Attachment(filename ...string) *Ctx {
	if len(filename) > 0 && filename[0] != "" {
		c.Writer.Header().Set("Content-Disposition", `attachment; filename="`+filename[0]+`"`)
	} else {
		c.Writer.Header().Set("Content-Disposition", "attachment")
	}
	return c
}

// RedirectBack redirects to the Referer header or fallback URL.
func (c *Ctx) RedirectBack(fallback string, code ...int) error {
	status := http.StatusFound
	if len(code) > 0 {
		status = code[0]
	}
	target := c.Request.Header.Get("Referer")
	if target == "" {
		target = fallback
	}
	return c.Redirect(status, target)
}

// SendStreamWriter streams response chunks (ideal for SSE / live streaming) using a buffered writer.
func (c *Ctx) SendStreamWriter(fn func(w *bufio.Writer)) error {
	c.Writer.WriteHeader(c.statusCode)
	flusher, canFlush := c.Writer.(http.Flusher)
	bw := bufio.NewWriter(c.Writer)
	fn(bw)
	if err := bw.Flush(); err != nil {
		return err
	}
	if canFlush {
		flusher.Flush()
	}
	return nil
}
