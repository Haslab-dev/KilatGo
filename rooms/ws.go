package rooms

import (
	"bufio"
	"crypto/sha1"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

const wsGUID = "258EAFA5-E914-47DA-95CA-C5AB0DC85B11"

const (
	opText   = 0x1
	opBinary = 0x2
	opClose  = 0x8
	opPing   = 0x9
	opPong   = 0xA
)

// WSConfig configures the Hub's WebSocket HTTP upgrade handler.
type WSConfig struct {
	// Resolve extracts (room, clientID, metadata) from the incoming request.
	// Defaults to query params ?room=...&client_id=... if nil.
	Resolve func(c *kilatgo.Ctx) (room string, clientID string, meta map[string]any, err error)
	// OnMessage is called when a client sends a frame. If nil, messages are
	// broadcast to all other members in the same room.
	OnMessage func(hub *Hub, room, clientID string, payload []byte)
}

// WSConn wraps a hijacked net.Conn with RFC 6455 WebSocket framing.
type WSConn struct {
	conn net.Conn
	br   *bufio.Reader
	wmu  sync.Mutex
}

func newWSConn(conn net.Conn, br *bufio.Reader) *WSConn {
	return &WSConn{conn: conn, br: br}
}

// Write sends a WebSocket text frame to the client.
func (w *WSConn) Write(p []byte) (int, error) {
	if err := w.writeFrame(opText, p); err != nil {
		return 0, err
	}
	return len(p), nil
}

// Close sends a WebSocket close frame and closes the underlying connection.
func (w *WSConn) Close() error {
	_ = w.writeFrame(opClose, nil)
	return w.conn.Close()
}

func (w *WSConn) writeFrame(opcode byte, payload []byte) error {
	w.wmu.Lock()
	defer w.wmu.Unlock()

	n := len(payload)
	var hdr [10]byte
	hdr[0] = 0x80 | (opcode & 0x0f)
	hdrLen := 2
	switch {
	case n < 126:
		hdr[1] = byte(n)
	case n <= 65535:
		hdr[1] = 126
		binary.BigEndian.PutUint16(hdr[2:4], uint16(n))
		hdrLen = 4
	default:
		hdr[1] = 127
		binary.BigEndian.PutUint64(hdr[2:10], uint64(n))
		hdrLen = 10
	}
	if _, err := w.conn.Write(hdr[:hdrLen]); err != nil {
		return err
	}
	if n > 0 {
		_, err := w.conn.Write(payload)
		return err
	}
	return nil
}

func (w *WSConn) readFrame() (byte, []byte, error) {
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
		return 0, nil, errors.New("rooms/ws: frame exceeds 16MB limit")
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

func computeWSAccept(key string) string {
	h := sha1.Sum([]byte(key + wsGUID))
	return base64.StdEncoding.EncodeToString(h[:])
}

func headerHasToken(hdr, token string) bool {
	for _, p := range strings.Split(hdr, ",") {
		if strings.EqualFold(strings.TrimSpace(p), token) {
			return true
		}
	}
	return false
}

// WebSocketHandler returns a KilatGo handler that upgrades HTTP requests to
// RFC 6455 WebSocket connections, joins the resolved room, and relays messages.
func (h *Hub) WebSocketHandler(cfg ...WSConfig) kilatgo.Handler {
	var opt WSConfig
	if len(cfg) > 0 {
		opt = cfg[0]
	}

	return func(c *kilatgo.Ctx) error {
		if c.Writer == nil || c.Request == nil {
			return c.SendStatus(http.StatusNotImplemented)
		}
		if !strings.EqualFold(c.GetHeader("Upgrade"), "websocket") ||
			!headerHasToken(c.GetHeader("Connection"), "upgrade") {
			return c.Status(http.StatusBadRequest).SendString("expected websocket upgrade")
		}
		wsKey := strings.TrimSpace(c.GetHeader("Sec-WebSocket-Key"))
		if wsKey == "" {
			return c.Status(http.StatusBadRequest).SendString("missing Sec-WebSocket-Key")
		}

		var room, clientID string
		var meta map[string]any
		if opt.Resolve != nil {
			var err error
			room, clientID, meta, err = opt.Resolve(c)
			if err != nil {
				return c.Status(http.StatusBadRequest).SendString(err.Error())
			}
		} else {
			room = c.Query("room")
			clientID = c.Query("client_id")
		}
		if room == "" || clientID == "" {
			return c.Status(http.StatusBadRequest).SendString("room and client_id are required")
		}

		hijacker, ok := c.Writer.(http.Hijacker)
		if !ok {
			return c.Status(http.StatusInternalServerError).SendString("websocket hijack unsupported")
		}
		conn, rw, err := hijacker.Hijack()
		if err != nil {
			return err
		}

		resp := "HTTP/1.1 101 Switching Protocols\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Accept: " + computeWSAccept(wsKey) + "\r\n\r\n"
		if _, err := rw.WriteString(resp); err != nil {
			_ = conn.Close()
			return nil
		}
		if err := rw.Flush(); err != nil {
			_ = conn.Close()
			return nil
		}

		wc := newWSConn(conn, rw.Reader)
		h.Join(room, clientID, meta, wc)
		defer func() {
			h.Leave(room, clientID)
			_ = wc.Close()
		}()

		for {
			op, payload, err := wc.readFrame()
			if err != nil {
				return nil
			}
			switch op {
			case opClose:
				return nil
			case opPing:
				_ = wc.writeFrame(opPong, payload)
			case opText, opBinary:
				if opt.OnMessage != nil {
					opt.OnMessage(h, room, clientID, payload)
				} else {
					h.Broadcast(room, payload, clientID)
				}
			}
		}
	}
}
