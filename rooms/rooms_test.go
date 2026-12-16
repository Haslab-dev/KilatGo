package rooms

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

type mockConn struct {
	mu     sync.Mutex
	buf    bytes.Buffer
	closed bool
}

func (m *mockConn) Write(p []byte) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.Write(p)
}

func (m *mockConn) Close() error {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	return nil
}

func (m *mockConn) String() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.buf.String()
}

func TestHubJoinLeaveBroadcastPresence(t *testing.T) {
	hub := NewHub()
	c1 := &mockConn{}
	c2 := &mockConn{}
	c3 := &mockConn{}

	hub.Join("lobby", "alice", map[string]any{"role": "host"}, c1)
	hub.Join("lobby", "bob", map[string]any{"role": "guest"}, c2)
	hub.Join("other", "carol", nil, c3)

	members := hub.Presence("lobby")
	if len(members) != 2 || members[0].ClientID != "alice" || members[1].ClientID != "bob" {
		t.Fatalf("unexpected presence: %+v", members)
	}
	if members[0].Meta["role"] != "host" {
		t.Fatalf("unexpected meta: %+v", members[0].Meta)
	}

	sent := hub.Broadcast("lobby", []byte("hello"), "alice")
	if sent != 1 {
		t.Fatalf("expected 1 recipient, got %d", sent)
	}
	if c1.String() != "" {
		t.Fatalf("expected alice to be excluded, got %q", c1.String())
	}
	if c2.String() != "hello" {
		t.Fatalf("expected bob to receive 'hello', got %q", c2.String())
	}
	if c3.String() != "" {
		t.Fatalf("expected other room to be untouched, got %q", c3.String())
	}

	hub.Leave("lobby", "bob")
	if got := hub.Presence("lobby"); len(got) != 1 || got[0].ClientID != "alice" {
		t.Fatalf("unexpected presence after leave: %+v", got)
	}
}

func writeMaskedClientTextFrame(w io.Writer, msg string) error {
	payload := []byte(msg)
	var hdr [6]byte
	hdr[0] = 0x80 | opText
	hdr[1] = 0x80 | byte(len(payload))
	hdr[2], hdr[3], hdr[4], hdr[5] = 0x11, 0x22, 0x33, 0x44
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	masked := make([]byte, len(payload))
	for i, b := range payload {
		masked[i] = b ^ hdr[2+(i%4)]
	}
	_, err := w.Write(masked)
	return err
}

func readServerTextFrame(r *bufio.Reader) (string, error) {
	var hdr [2]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return "", err
	}
	n := int(hdr[1] & 0x7f)
	if n == 126 {
		var ext [2]byte
		if _, err := io.ReadFull(r, ext[:]); err != nil {
			return "", err
		}
		n = int(binary.BigEndian.Uint16(ext[:]))
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return "", err
	}
	return string(buf), nil
}

func TestWebSocketHandlerEndToEnd(t *testing.T) {
	hub := NewHub()
	app := kilatgo.New()
	app.GET("/ws", hub.WebSocketHandler())

	srv := httptest.NewServer(app)
	defer srv.Close()

	addr := strings.TrimPrefix(srv.URL, "http://")

	dial := func(clientID string) (net.Conn, *bufio.Reader) {
		conn, err := net.DialTimeout("tcp", addr, 2*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		req := "GET /ws?room=chat&client_id=" + clientID + " HTTP/1.1\r\n" +
			"Host: " + addr + "\r\n" +
			"Upgrade: websocket\r\n" +
			"Connection: Upgrade\r\n" +
			"Sec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n" +
			"Sec-WebSocket-Version: 13\r\n\r\n"
		if _, err := conn.Write([]byte(req)); err != nil {
			t.Fatal(err)
		}
		br := bufio.NewReader(conn)
		resp, err := http.ReadResponse(br, nil)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusSwitchingProtocols {
			t.Fatalf("expected 101, got %d", resp.StatusCode)
		}
		return conn, br
	}

	c1, _ := dial("u1")
	defer c1.Close()
	c2, br2 := dial("u2")
	defer c2.Close()

	// Wait briefly for both joins to register
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		if len(hub.Presence("chat")) == 2 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if len(hub.Presence("chat")) != 2 {
		t.Fatalf("expected 2 members in chat, got %d", len(hub.Presence("chat")))
	}

	if err := writeMaskedClientTextFrame(c1, "ping-room"); err != nil {
		t.Fatal(err)
	}
	msg, err := readServerTextFrame(br2)
	if err != nil || msg != "ping-room" {
		t.Fatalf("expected 'ping-room', got %q (err=%v)", msg, err)
	}
}
