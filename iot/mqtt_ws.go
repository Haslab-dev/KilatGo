package iot

import (
	"bufio"
	"crypto/rand"
	"crypto/sha1"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	kilat "github.com/Haslab-dev/KilatGo"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	wsOpCont   byte = 0x0
	wsOpText   byte = 0x1
	wsOpBinary byte = 0x2
	wsOpClose  byte = 0x8
	wsOpPing   byte = 0x9
	wsOpPong   byte = 0xA
)

func computeWebSocketAccept(key string) string {
	h := sha1.New()
	h.Write([]byte(strings.TrimSpace(key)))
	h.Write([]byte(wsGUID))
	return base64.StdEncoding.EncodeToString(h.Sum(nil))
}

func headerContainsToken(hdr, token string) bool {
	for _, part := range strings.Split(hdr, ",") {
		if strings.EqualFold(strings.TrimSpace(part), token) {
			return true
		}
	}
	return false
}

// wsConn wraps a net.Conn with RFC 6455 WebSocket binary framing so the MQTT
// packet codec can operate transparently over WebSockets.
type wsConn struct {
	conn     net.Conn
	br       *bufio.Reader
	isClient bool

	rMu  sync.Mutex
	rBuf []byte

	wMu sync.Mutex
}

func newWSConn(conn net.Conn, br *bufio.Reader, isClient bool) *wsConn {
	if br == nil {
		br = bufio.NewReader(conn)
	}
	return &wsConn{
		conn:     conn,
		br:       br,
		isClient: isClient,
	}
}

func (w *wsConn) Read(p []byte) (int, error) {
	w.rMu.Lock()
	defer w.rMu.Unlock()

	for len(w.rBuf) == 0 {
		opcode, payload, err := w.readFrame()
		if err != nil {
			return 0, err
		}
		switch opcode {
		case wsOpClose:
			return 0, io.EOF
		case wsOpPing:
			_ = w.writeFrame(wsOpPong, payload)
			continue
		case wsOpPong:
			continue
		case wsOpBinary, wsOpText, wsOpCont:
			if len(payload) > 0 {
				w.rBuf = payload
			}
		default:
			return 0, fmt.Errorf("iot/ws: unsupported opcode 0x%x", opcode)
		}
	}

	n := copy(p, w.rBuf)
	w.rBuf = w.rBuf[n:]
	return n, nil
}

func (w *wsConn) readFrame() (byte, []byte, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(w.br, hdr[:]); err != nil {
		return 0, nil, err
	}
	opcode := hdr[0] & 0x0f
	masked := hdr[1]&0x80 != 0
	length := uint64(hdr[1] & 0x7f)

	switch length {
	case 126:
		var ext [2]byte
		if _, err := io.ReadFull(w.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = uint64(binary.BigEndian.Uint16(ext[:]))
	case 127:
		var ext [8]byte
		if _, err := io.ReadFull(w.br, ext[:]); err != nil {
			return 0, nil, err
		}
		length = binary.BigEndian.Uint64(ext[:])
	}

	var maskKey [4]byte
	if masked {
		if _, err := io.ReadFull(w.br, maskKey[:]); err != nil {
			return 0, nil, err
		}
	}

	if length > 16<<20 {
		return 0, nil, errors.New("iot/ws: frame exceeds 16MB limit")
	}

	payload := make([]byte, length)
	if length > 0 {
		if _, err := io.ReadFull(w.br, payload); err != nil {
			return 0, nil, err
		}
		if masked {
			for i := range payload {
				payload[i] ^= maskKey[i%4]
			}
		}
	}
	return opcode, payload, nil
}

func (w *wsConn) Write(p []byte) (int, error) {
	if err := w.writeFrame(wsOpBinary, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

func (w *wsConn) writeFrame(opcode byte, payload []byte) error {
	w.wMu.Lock()
	defer w.wMu.Unlock()

	var hdr [14]byte
	hdr[0] = 0x80 | (opcode & 0x0f) // FIN = 1
	idx := 2
	n := len(payload)
	switch {
	case n <= 125:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		idx = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		idx = 10
	}

	var maskKey [4]byte
	if w.isClient {
		hdr[1] |= 0x80
		if _, err := rand.Read(maskKey[:]); err != nil {
			return err
		}
		copy(hdr[idx:idx+4], maskKey[:])
		idx += 4
	}

	if _, err := w.conn.Write(hdr[:idx]); err != nil {
		return err
	}
	if n == 0 {
		return nil
	}
	if w.isClient {
		masked := make([]byte, n)
		for i, b := range payload {
			masked[i] = b ^ maskKey[i%4]
		}
		_, err := w.conn.Write(masked)
		return err
	}
	_, err := w.conn.Write(payload)
	return err
}

func (w *wsConn) Close() error {
	_ = w.writeFrame(wsOpClose, nil)
	return w.conn.Close()
}

func (w *wsConn) LocalAddr() net.Addr                { return w.conn.LocalAddr() }
func (w *wsConn) RemoteAddr() net.Addr               { return w.conn.RemoteAddr() }
func (w *wsConn) SetDeadline(t time.Time) error      { return w.conn.SetDeadline(t) }
func (w *wsConn) SetReadDeadline(t time.Time) error  { return w.conn.SetReadDeadline(t) }
func (w *wsConn) SetWriteDeadline(t time.Time) error { return w.conn.SetWriteDeadline(t) }

// WebSocketHandler returns a KilatGo HTTP handler that upgrades incoming
// RFC 6455 WebSocket connections and bridges them directly to the MQTT Broker.
func (b *Broker) WebSocketHandler() kilat.Handler {
	return func(c *kilat.Ctx) error {
		if c.Writer == nil || c.Request == nil {
			return c.SendStatus(http.StatusNotImplemented)
		}
		if !strings.EqualFold(c.GetHeader("Upgrade"), "websocket") ||
			!headerContainsToken(c.GetHeader("Connection"), "upgrade") {
			return c.Status(http.StatusBadRequest).SendString("expected websocket upgrade")
		}
		wsKey := strings.TrimSpace(c.GetHeader("Sec-WebSocket-Key"))
		if wsKey == "" {
			return c.Status(http.StatusBadRequest).SendString("missing Sec-WebSocket-Key")
		}

		hijacker, ok := c.Writer.(http.Hijacker)
		if !ok {
			return c.Status(http.StatusInternalServerError).SendString("websocket hijack unsupported")
		}
		conn, rw, err := hijacker.Hijack()
		if err != nil {
			return err
		}

		accept := computeWebSocketAccept(wsKey)
		var resp strings.Builder
		resp.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
		resp.WriteString("Upgrade: websocket\r\n")
		resp.WriteString("Connection: Upgrade\r\n")
		resp.WriteString("Sec-WebSocket-Accept: ")
		resp.WriteString(accept)
		resp.WriteString("\r\n")

		if protoHdr := c.GetHeader("Sec-WebSocket-Protocol"); protoHdr != "" {
			for _, p := range strings.Split(protoHdr, ",") {
				p = strings.TrimSpace(p)
				if p == "mqtt" || p == "mqttv3.1" {
					resp.WriteString("Sec-WebSocket-Protocol: ")
					resp.WriteString(p)
					resp.WriteString("\r\n")
					break
				}
			}
		}
		resp.WriteString("\r\n")

		if _, err := rw.WriteString(resp.String()); err != nil {
			_ = conn.Close()
			return nil
		}
		if err := rw.Flush(); err != nil {
			_ = conn.Close()
			return nil
		}

		wc := newWSConn(conn, rw.Reader, false)
		b.handleConn(wc)
		return nil
	}
}

// BridgeWebSocket mounts the MQTT-over-WebSocket handler on app at path.
func (b *Broker) BridgeWebSocket(app *kilat.App, path string) {
	app.GET(path, b.WebSocketHandler())
}

// DialWebSocket connects to an MQTT broker over ws:// or wss:// using RFC 6455
// WebSockets and performs the MQTT v3.1.1 CONNECT/CONNACK handshake.
func DialWebSocket(wsURL, clientID string, opts ...ClientOption) (*Client, error) {
	u, err := url.Parse(wsURL)
	if err != nil {
		return nil, err
	}

	host := u.Host
	var conn net.Conn
	switch u.Scheme {
	case "ws", "http":
		if !strings.Contains(host, ":") {
			host += ":80"
		}
		conn, err = net.DialTimeout("tcp", host, 5*time.Second)
	case "wss", "https":
		if !strings.Contains(host, ":") {
			host += ":443"
		}
		conn, err = tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", host, &tls.Config{
			MinVersion: tls.VersionTLS12,
		})
	default:
		return nil, fmt.Errorf("iot/ws: unsupported scheme %q", u.Scheme)
	}
	if err != nil {
		return nil, err
	}

	var keyBytes [16]byte
	if _, err := rand.Read(keyBytes[:]); err != nil {
		_ = conn.Close()
		return nil, err
	}
	wsKey := base64.StdEncoding.EncodeToString(keyBytes[:])

	reqPath := u.RequestURI()
	if reqPath == "" {
		reqPath = "/"
	}

	req := fmt.Sprintf(
		"GET %s HTTP/1.1\r\nHost: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\nSec-WebSocket-Key: %s\r\nSec-WebSocket-Version: 13\r\nSec-WebSocket-Protocol: mqtt\r\n\r\n",
		reqPath, u.Host, wsKey,
	)
	if _, err := conn.Write([]byte(req)); err != nil {
		_ = conn.Close()
		return nil, err
	}

	br := bufio.NewReader(conn)
	httpResp, err := http.ReadResponse(br, nil)
	if err != nil {
		_ = conn.Close()
		return nil, err
	}
	_ = httpResp.Body.Close()

	if httpResp.StatusCode != http.StatusSwitchingProtocols {
		_ = conn.Close()
		return nil, fmt.Errorf("iot/ws: expected 101 Switching Protocols, got %d", httpResp.StatusCode)
	}
	if httpResp.Header.Get("Sec-WebSocket-Accept") != computeWebSocketAccept(wsKey) {
		_ = conn.Close()
		return nil, errors.New("iot/ws: invalid Sec-WebSocket-Accept header")
	}

	cfg := buildClientConfig(opts)
	wc := newWSConn(conn, br, true)
	return dialWithConn(wc, clientID, cfg)
}
