package kilatgo

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

type rawHeader struct {
	key string
	val string
}

// Fast HTTP/1.1 date header cache updated once per second by a single background ticker (0 syscalls on hot path).
var (
	dateTickerOnce  sync.Once
	cachedDateBytes atomic.Pointer[[]byte]
)

func initDateCache() {
	dateTickerOnce.Do(func() {
		now := []byte(time.Now().UTC().Format(http.TimeFormat))
		cachedDateBytes.Store(&now)
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for t := range ticker.C {
				b := []byte(t.UTC().Format(http.TimeFormat))
				cachedDateBytes.Store(&b)
			}
		}()
	})
}

func getDateHeaderBytes() []byte {
	if p := cachedDateBytes.Load(); p != nil {
		return *p
	}
	initDateCache()
	return *cachedDateBytes.Load()
}

type pooledJSONEncoder struct {
	buf bytes.Buffer
	enc *json.Encoder
}

var (
	readerPool = sync.Pool{
		New: func() any { return bufio.NewReaderSize(nil, 8192) },
	}
	jsonEncPool = sync.Pool{
		New: func() any {
			p := &pooledJSONEncoder{}
			p.buf.Grow(512)
			p.enc = json.NewEncoder(&p.buf)
			p.enc.SetEscapeHTML(false)
			return p
		},
	}
)

func bytesToString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return unsafe.String(unsafe.SliceData(b), len(b))
}

var statusLines = map[int]string{
	200: "HTTP/1.1 200 OK\r\n",
	201: "HTTP/1.1 201 Created\r\n",
	202: "HTTP/1.1 202 Accepted\r\n",
	204: "HTTP/1.1 204 No Content\r\n",
	301: "HTTP/1.1 301 Moved Permanently\r\n",
	302: "HTTP/1.1 302 Found\r\n",
	304: "HTTP/1.1 304 Not Modified\r\n",
	400: "HTTP/1.1 400 Bad Request\r\n",
	401: "HTTP/1.1 401 Unauthorized\r\n",
	403: "HTTP/1.1 403 Forbidden\r\n",
	404: "HTTP/1.1 404 Not Found\r\n",
	405: "HTTP/1.1 405 Method Not Allowed\r\n",
	408: "HTTP/1.1 408 Request Timeout\r\n",
	413: "HTTP/1.1 413 Request Entity Too Large\r\n",
	418: "HTTP/1.1 418 I'm a teapot\r\n",
	422: "HTTP/1.1 422 Unprocessable Entity\r\n",
	429: "HTTP/1.1 429 Too Many Requests\r\n",
	500: "HTTP/1.1 500 Internal Server Error\r\n",
	502: "HTTP/1.1 502 Bad Gateway\r\n",
	503: "HTTP/1.1 503 Service Unavailable\r\n",
	504: "HTTP/1.1 504 Gateway Timeout\r\n",
}

func appendStatusLine(dst []byte, code int) []byte {
	if s, ok := statusLines[code]; ok {
		return append(dst, s...)
	}
	dst = append(dst, "HTTP/1.1 "...)
	dst = strconv.AppendInt(dst, int64(code), 10)
	dst = append(dst, ' ')
	dst = append(dst, http.StatusText(code)...)
	return append(dst, "\r\n"...)
}

// fastWriteResponse writes a complete HTTP/1.1 response directly into c.outBuf with zero heap allocations.
func (c *Ctx) fastWriteResponse(code int, contentType string, body []byte) error {
	c.statusCode = code
	c.fastWritten = true
	buf := c.outBuf[:0]
	buf = appendStatusLine(buf, code)
	if c.fastRespCT != "" {
		buf = append(buf, "Content-Type: "...)
		buf = append(buf, c.fastRespCT...)
		buf = append(buf, "\r\n"...)
	} else if contentType != "" {
		buf = append(buf, "Content-Type: "...)
		buf = append(buf, contentType...)
		buf = append(buf, "\r\n"...)
	}
	buf = append(buf, "Content-Length: "...)
	buf = strconv.AppendInt(buf, int64(len(body)), 10)
	buf = append(buf, "\r\nDate: "...)
	buf = append(buf, getDateHeaderBytes()...)
	buf = append(buf, "\r\n"...)
	if !c.fastKeepAlive {
		buf = append(buf, "Connection: close\r\n"...)
	}
	for i := range c.fastRespHeaders {
		buf = append(buf, c.fastRespHeaders[i].key...)
		buf = append(buf, ": "...)
		buf = append(buf, c.fastRespHeaders[i].val...)
		buf = append(buf, "\r\n"...)
	}
	buf = append(buf, "\r\n"...)
	buf = append(buf, body...)
	c.outBuf = buf
	return nil
}

// fastWriteString avoids string->[]byte copy when writing plain text / HTML responses.
func (c *Ctx) fastWriteString(code int, contentType string, body string) error {
	c.statusCode = code
	c.fastWritten = true
	buf := c.outBuf[:0]
	buf = appendStatusLine(buf, code)
	if c.fastRespCT != "" {
		buf = append(buf, "Content-Type: "...)
		buf = append(buf, c.fastRespCT...)
		buf = append(buf, "\r\n"...)
	} else if contentType != "" {
		buf = append(buf, "Content-Type: "...)
		buf = append(buf, contentType...)
		buf = append(buf, "\r\n"...)
	}
	buf = append(buf, "Content-Length: "...)
	buf = strconv.AppendInt(buf, int64(len(body)), 10)
	buf = append(buf, "\r\nDate: "...)
	buf = append(buf, getDateHeaderBytes()...)
	buf = append(buf, "\r\n"...)
	if !c.fastKeepAlive {
		buf = append(buf, "Connection: close\r\n"...)
	}
	for i := range c.fastRespHeaders {
		buf = append(buf, c.fastRespHeaders[i].key...)
		buf = append(buf, ": "...)
		buf = append(buf, c.fastRespHeaders[i].val...)
		buf = append(buf, "\r\n"...)
	}
	buf = append(buf, "\r\n"...)
	buf = append(buf, body...)
	c.outBuf = buf
	return nil
}

// ensureNetHTTP lazily builds *http.Request for handlers/middlewares that need full net/http compatibility.
func (c *Ctx) ensureNetHTTP() {
	if c.Request != nil {
		return
	}
	hdr := make(http.Header, len(c.fastReqHeaders))
	for i := range c.fastReqHeaders {
		hdr.Add(c.fastReqHeaders[i].key, c.fastReqHeaders[i].val)
	}
	u := &url.URL{
		Path:     c.fastPath,
		RawQuery: c.rawQuery,
	}
	var body io.ReadCloser = http.NoBody
	if len(c.bodyBytes) > 0 {
		body = io.NopCloser(bytes.NewReader(c.bodyBytes))
	}
	c.Request = &http.Request{
		Method:        c.fastMethod,
		URL:           u,
		Proto:         "HTTP/1.1",
		ProtoMajor:    1,
		ProtoMinor:    1,
		Header:        hdr,
		Body:          body,
		ContentLength: int64(len(c.bodyBytes)),
		Host:          hdr.Get("Host"),
		RemoteAddr:    c.fastRemoteAddr,
		RequestURI:    c.fastOrigURI,
	}
}

func (a *App) listenFast(ctx context.Context, addr string) error {
	initDateCache()
	if !strings.Contains(addr, ":") {
		addr = ":" + addr
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}

	a.mu.Lock()
	a.fastListener = ln
	a.mu.Unlock()

	if ctx != nil {
		go func() {
			<-ctx.Done()
			_ = ln.Close()
		}()
	}

	for {
		conn, err := ln.Accept()
		if err != nil {
			if errors.Is(err, net.ErrClosed) {
				return nil
			}
			continue
		}
		if tc, ok := conn.(*net.TCPConn); ok {
			_ = tc.SetNoDelay(true)
			_ = tc.SetKeepAlive(true)
		}
		go a.serveFastConn(conn)
	}
}

func trimCRLF(b []byte) []byte {
	n := len(b)
	if n > 0 && b[n-1] == '\n' {
		n--
	}
	if n > 0 && b[n-1] == '\r' {
		n--
	}
	return b[:n]
}

func equalFoldASCII(a []byte, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca := a[i]
		if ca >= 'A' && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if ca != b[i] {
			return false
		}
	}
	return true
}

func parseMethodBytes(b []byte) string {
	switch len(b) {
	case 3:
		if b[0] == 'G' && b[1] == 'E' && b[2] == 'T' {
			return http.MethodGet
		}
		if b[0] == 'P' && b[1] == 'U' && b[2] == 'T' {
			return http.MethodPut
		}
	case 4:
		if b[0] == 'P' && b[1] == 'O' && b[2] == 'S' && b[3] == 'T' {
			return http.MethodPost
		}
		if b[0] == 'H' && b[1] == 'E' && b[2] == 'A' && b[3] == 'D' {
			return http.MethodHead
		}
	case 5:
		if string(b) == http.MethodPatch {
			return http.MethodPatch
		}
	case 6:
		if string(b) == http.MethodDelete {
			return http.MethodDelete
		}
	case 7:
		if string(b) == http.MethodOptions {
			return http.MethodOptions
		}
	}
	return string(b)
}

func (a *App) serveFastConn(conn net.Conn) {
	defer conn.Close()

	br := readerPool.Get().(*bufio.Reader)
	br.Reset(conn)
	defer func() {
		br.Reset(nil)
		readerPool.Put(br)
	}()

	c := a.ctxPool.Get().(*Ctx)
	defer a.ctxPool.Put(c)

	remoteAddr := conn.RemoteAddr().String()
	hasGlobalMW := len(a.globalMiddlewares) > 0
	serverHeader := a.config.ServerHeader
	bodyLimit := a.config.BodyLimit
	immutable := a.config.Immutable

	for {
		// Read request line: METHOD SP TARGET SP HTTP/1.x\r\n
		line, err := br.ReadSlice('\n')
		if err != nil {
			return
		}
		line = trimCRLF(line)
		if len(line) == 0 {
			continue
		}

		sp1 := bytes.IndexByte(line, ' ')
		if sp1 <= 0 {
			_, _ = conn.Write([]byte("HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			return
		}
		rest := line[sp1+1:]
		sp2 := bytes.IndexByte(rest, ' ')
		if sp2 <= 0 {
			_, _ = conn.Write([]byte("HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\nConnection: close\r\n\r\n"))
			return
		}

		method := parseMethodBytes(line[:sp1])
		targetBytes := rest[:sp2]
		protoBytes := rest[sp2+1:]

		keepAlive := true
		if len(protoBytes) >= 8 && protoBytes[7] == '0' {
			keepAlive = false
		}

		// Copy target into pooled scratch buffer (or owned strings when Config.Immutable == true)
		c.urlScratch = append(c.urlScratch[:0], targetBytes...)
		var pathStr, rawQuery string
		if qIdx := bytes.IndexByte(c.urlScratch, '?'); qIdx >= 0 {
			if immutable {
				pathStr = string(c.urlScratch[:qIdx])
				rawQuery = string(c.urlScratch[qIdx+1:])
			} else {
				pathStr = bytesToString(c.urlScratch[:qIdx])
				rawQuery = bytesToString(c.urlScratch[qIdx+1:])
			}
		} else {
			if immutable {
				pathStr = string(c.urlScratch)
			} else {
				pathStr = bytesToString(c.urlScratch)
			}
		}

		// Reset context in fast mode
		c.resetFast(method, pathStr, rawQuery, remoteAddr, keepAlive, bodyLimit)
		if serverHeader != "" {
			c.fastRespHeaders = append(c.fastRespHeaders, rawHeader{key: "Server", val: serverHeader})
		}

		// Parse headers without map allocations (store into pooled hdrScratch so GetHeader/Cookie/BodyParser work in fastMode)
		c.hdrScratch = c.hdrScratch[:0]
		contentLength := int64(0)
		isChunked := false
		for {
			hline, err := br.ReadSlice('\n')
			if err != nil {
				return
			}
			if len(hline) <= 2 && (hline[0] == '\r' || hline[0] == '\n') {
				break
			}
			hline = trimCRLF(hline)
			if len(hline) == 0 {
				break
			}
			colon := bytes.IndexByte(hline, ':')
			if colon <= 0 {
				continue
			}
			kBytes := hline[:colon]
			vBytes := hline[colon+1:]
			for len(vBytes) > 0 && (vBytes[0] == ' ' || vBytes[0] == '\t') {
				vBytes = vBytes[1:]
			}

			switch len(kBytes) {
			case 14:
				if equalFoldASCII(kBytes, "content-length") {
					if n, perr := strconv.ParseInt(bytesToString(vBytes), 10, 64); perr == nil && n > 0 {
						contentLength = n
					}
				}
			case 10:
				if equalFoldASCII(kBytes, "connection") {
					if equalFoldASCII(vBytes, "close") {
						c.fastKeepAlive = false
					} else if equalFoldASCII(vBytes, "keep-alive") {
						c.fastKeepAlive = true
					}
				}
			case 17:
				if equalFoldASCII(kBytes, "transfer-encoding") {
					if bytes.Contains(vBytes, []byte("chunked")) {
						isChunked = true
					}
				}
			}

			kStart := len(c.hdrScratch)
			c.hdrScratch = append(c.hdrScratch, kBytes...)
			kEnd := len(c.hdrScratch)
			c.hdrScratch = append(c.hdrScratch, vBytes...)
			vEnd := len(c.hdrScratch)
			c.fastReqHeaders = append(c.fastReqHeaders, rawHeader{
				key: bytesToString(c.hdrScratch[kStart:kEnd]),
				val: bytesToString(c.hdrScratch[kEnd:vEnd]),
			})
		}

		// Read body if present
		if contentLength > 0 {
			if bodyLimit > 0 && contentLength > bodyLimit {
				_ = c.fastWriteString(http.StatusRequestEntityTooLarge, "application/json", `{"error":"request entity too large"}`)
				_, _ = conn.Write(c.outBuf)
				return
			}
			if cap(c.bodyBytes) < int(contentLength) {
				c.bodyBytes = make([]byte, contentLength)
			} else {
				c.bodyBytes = c.bodyBytes[:contentLength]
			}
			if _, err := io.ReadFull(br, c.bodyBytes); err != nil {
				return
			}
			c.bodyRead = true
		} else if isChunked {
			var acc bytes.Buffer
			for {
				szLine, err := br.ReadSlice('\n')
				if err != nil {
					return
				}
				szLine = trimCRLF(szLine)
				if semi := bytes.IndexByte(szLine, ';'); semi >= 0 {
					szLine = szLine[:semi]
				}
				sz, err := strconv.ParseInt(string(szLine), 16, 64)
				if err != nil || sz < 0 {
					return
				}
				if sz == 0 {
					_, _ = br.ReadSlice('\n')
					break
				}
				if bodyLimit > 0 && int64(acc.Len())+sz > bodyLimit {
					_ = c.fastWriteString(http.StatusRequestEntityTooLarge, "application/json", `{"error":"request entity too large"}`)
					_, _ = conn.Write(c.outBuf)
					return
				}
				if _, err := io.CopyN(&acc, br, sz); err != nil {
					return
				}
				_, _ = br.ReadSlice('\n')
			}
			c.bodyBytes = append(c.bodyBytes[:0], acc.Bytes()...)
			c.bodyRead = true
		} else {
			c.bodyRead = true
		}

		// Route lookup & dispatch
		route := a.matchRoute(method, pathStr, c)

		var hErr error
		if !hasGlobalMW {
			if route == nil {
				hErr = a.notFound(c)
			} else if len(route.middlewares) == 0 {
				hErr = route.handler(c)
			} else {
				c.handlers = route.middlewares
				c.final = route.handler
				hErr = c.Next()
			}
		} else {
			c.handlers = a.globalMiddlewares
			c.final = func(ctx *Ctx) error {
				if ctx.overriddenNotFound {
					return a.notFound(ctx)
				}
				if ctx.overriddenRoute != nil {
					route = ctx.overriddenRoute
				}
				if route == nil {
					return a.notFound(ctx)
				}
				if len(route.middlewares) == 0 {
					return route.handler(ctx)
				}
				ctx.handlers = route.middlewares
				ctx.final = route.handler
				ctx.index = -1
				return ctx.Next()
			}
			hErr = c.Next()
		}

		if hErr != nil && a.onError != nil {
			a.onError(c, hErr)
		}

		if c.fastWritten {
			if _, err := conn.Write(c.outBuf); err != nil {
				return
			}
		}

		if !c.fastKeepAlive {
			return
		}
	}
}
