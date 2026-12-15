package iot_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	kilat "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/iot"
)

func TestCBORRoundtrip(t *testing.T) {
	input := map[string]any{
		"int_zero":  int64(0),
		"int_small": int64(23),
		"int_u8":    int64(200),
		"int_u16":   int64(50000),
		"int_u32":   int64(3000000000),
		"neg_small": int64(-1),
		"neg_big":   int64(-100000),
		"neg_min64": int64(math.MinInt64),
		"float64":   3.141592653589793,
		"bool_t":    true,
		"bool_f":    false,
		"nil_val":   nil,
		"str":       "kilatgo-iot-🔥",
		"bytes":     []byte{0x00, 0x01, 0xfe, 0xff},
		"arr": []any{
			int64(1),
			"two",
			map[string]any{"nested": true, "temp": 24.5},
		},
	}

	raw, err := iot.MarshalCBOR(input)
	if err != nil {
		t.Fatalf("MarshalCBOR failed: %v", err)
	}

	decoded, err := iot.UnmarshalCBOR(raw)
	if err != nil {
		t.Fatalf("UnmarshalCBOR failed: %v", err)
	}

	if !reflect.DeepEqual(input, decoded) {
		t.Fatalf("CBOR roundtrip mismatch:\ngot:  %#v\nwant: %#v", decoded, input)
	}

	// Non-string map keys (map[any]any)
	anyMap := map[any]any{
		int64(1): "one",
		"two":    int64(2),
	}
	raw2, err := iot.MarshalCBOR(anyMap)
	if err != nil {
		t.Fatalf("MarshalCBOR(map[any]any) failed: %v", err)
	}
	dec2, err := iot.UnmarshalCBOR(raw2)
	if err != nil {
		t.Fatalf("UnmarshalCBOR(map[any]any) failed: %v", err)
	}
	if !reflect.DeepEqual(anyMap, dec2) {
		t.Fatalf("map[any]any roundtrip mismatch:\ngot:  %#v\nwant: %#v", dec2, anyMap)
	}
}

func TestMQTTMatchTopic(t *testing.T) {
	cases := []struct {
		filter string
		topic  string
		want   bool
	}{
		{"sensors/temp", "sensors/temp", true},
		{"sensors/temp", "sensors/hum", false},
		{"sensors/+/temp", "sensors/room1/temp", true},
		{"sensors/+/temp", "sensors/room1/hum", false},
		{"sensors/+/temp", "sensors/room1/a/temp", false},
		{"sensors/#", "sensors", true},
		{"sensors/#", "sensors/room1", true},
		{"sensors/#", "sensors/room1/temp", true},
		{"#", "a/b/c", true},
		{"#", "$SYS/broker/clients", false},
		{"+/broker/clients", "$SYS/broker/clients", false},
		{"$SYS/#", "$SYS/broker/clients", true},
		{"$SYS/+/clients", "$SYS/broker/clients", true},
		{"sensors/#/temp", "sensors/a/temp", false}, // '#' not at end
		{"", "sensors/temp", false},
	}
	for _, tc := range cases {
		if got := iot.MatchTopic(tc.filter, tc.topic); got != tc.want {
			t.Errorf("MatchTopic(%q, %q) = %v, want %v", tc.filter, tc.topic, got, tc.want)
		}
	}
}

func startTestBroker(t *testing.T, opts ...iot.BrokerOption) (*iot.Broker, string) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	b := iot.NewBroker(opts...)
	go func() {
		_ = b.Serve(ln)
	}()
	t.Cleanup(func() {
		_ = b.Close()
	})
	return b, ln.Addr().String()
}

func TestMQTTBrokerAndClient(t *testing.T) {
	b, addr := startTestBroker(t)

	// 1. Server-side Handle() router
	routedCh := make(chan iot.Message, 1)
	b.Handle("devices/+/telemetry", func(msg iot.Message) {
		routedCh <- msg
	})

	// 2. Subscriber client
	sub, err := iot.Dial(addr, "sub-1")
	if err != nil {
		t.Fatalf("Dial sub: %v", err)
	}
	defer sub.Close()

	subCh := make(chan iot.Message, 4)
	if err := sub.Subscribe("devices/+/telemetry", 1, func(msg iot.Message) {
		subCh <- msg
	}); err != nil {
		t.Fatalf("Subscribe: %v", err)
	}

	// 3. Publisher client with LWT
	pub, err := iot.Dial(addr, "pub-1",
		iot.WithWill("devices/pub-1/status", []byte("offline"), 0, false),
	)
	if err != nil {
		t.Fatalf("Dial pub: %v", err)
	}

	// QoS 0 publish
	if err := pub.Publish("devices/pub-1/telemetry", []byte(`{"t":22.5}`), 0, false); err != nil {
		t.Fatalf("Publish QoS 0: %v", err)
	}
	select {
	case m := <-subCh:
		if string(m.Payload) != `{"t":22.5}` {
			t.Fatalf("sub got %q", m.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for QoS 0 message")
	}
	select {
	case m := <-routedCh:
		if m.Topic != "devices/pub-1/telemetry" || m.ClientID != "pub-1" {
			t.Fatalf("Handle() got %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for Handle() message")
	}

	// QoS 1 publish (PUBACK) + Retain
	if err := pub.Publish("devices/pub-1/config", []byte("v2"), 1, true); err != nil {
		t.Fatalf("Publish QoS 1 retain: %v", err)
	}

	// Late subscriber should immediately receive retained message
	lateSub, err := iot.Dial(addr, "late-sub")
	if err != nil {
		t.Fatalf("Dial late-sub: %v", err)
	}
	defer lateSub.Close()

	retCh := make(chan iot.Message, 1)
	if err := lateSub.Subscribe("devices/+/config", 0, func(msg iot.Message) {
		retCh <- msg
	}); err != nil {
		t.Fatalf("lateSub Subscribe: %v", err)
	}
	select {
	case m := <-retCh:
		if !m.Retain || string(m.Payload) != "v2" {
			t.Fatalf("retained got %+v", m)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for retained message")
	}

	// LWT on abrupt TCP close
	lwtCh := make(chan iot.Message, 1)
	if err := sub.Subscribe("devices/pub-1/status", 0, func(msg iot.Message) {
		lwtCh <- msg
	}); err != nil {
		t.Fatalf("Subscribe LWT: %v", err)
	}
	if err := pub.Abort(); err != nil {
		t.Fatalf("Abort pub: %v", err)
	}
	select {
	case m := <-lwtCh:
		if string(m.Payload) != "offline" {
			t.Fatalf("LWT got %q, want offline", m.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timeout waiting for LWT message")
	}
}

func TestMQTTAuthRejection(t *testing.T) {
	_, addr := startTestBroker(t, iot.WithAuth(func(clientID, user, pass string) bool {
		return user == "admin" && pass == "secret"
	}))

	// Bad credentials -> CONNACK code 5 (ErrMQTTAuth)
	if _, err := iot.Dial(addr, "bad-client", iot.WithCredentials("admin", "wrong")); !errors.Is(err, iot.ErrMQTTAuth) {
		t.Fatalf("expected ErrMQTTAuth, got %v", err)
	}

	// Valid credentials -> accepted
	c, err := iot.Dial(addr, "good-client", iot.WithCredentials("admin", "secret"))
	if err != nil {
		t.Fatalf("expected accepted connection, got %v", err)
	}
	if err := c.Ping(); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}
	_ = c.Close()
}

func TestMQTTSSEBridge(t *testing.T) {
	b := iot.NewBroker()
	app := kilat.New()
	b.BridgeHTTP(app, "/events", "sensors/#")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	req := httptest.NewRequest(http.MethodGet, "/events", nil).WithContext(ctx)
	rec := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		app.ServeHTTP(rec, req)
		close(done)
	}()

	// Give handler a moment to subscribe, then publish and cancel.
	time.Sleep(30 * time.Millisecond)
	b.Publish("sensors/living-room", []byte("23.4C"), false)
	time.Sleep(30 * time.Millisecond)
	cancel()
	<-done

	body := rec.Body.String()
	if !strings.Contains(body, "event: message") || !strings.Contains(body, "23.4C") {
		t.Fatalf("SSE output missing expected message: %q", body)
	}
}

func TestCoAPServer(t *testing.T) {
	srv := iot.NewCoAP()
	srv.Get("/sensors/:id", func(c *iot.CoAPContext) {
		id := c.Param("id")
		_ = c.Reply(iot.CoAPContent, []byte("sensor:"+id), iot.CoAPFormatTextPlain)
	})
	srv.Post("/sensors/:id", func(c *iot.CoAPContext) {
		_ = c.Reply(iot.CoAPCreated, c.Payload())
	})

	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("ListenPacket: %v", err)
	}
	go func() {
		_ = srv.ServePacketConn(pc)
	}()
	defer srv.Close()

	conn, err := net.Dial("udp", pc.LocalAddr().String())
	if err != nil {
		t.Fatalf("Dial UDP: %v", err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(2 * time.Second))

	roundtrip := func(pkt iot.CoAPPacket) iot.CoAPPacket {
		raw, err := iot.MarshalCoAP(pkt)
		if err != nil {
			t.Fatalf("MarshalCoAP: %v", err)
		}
		if _, err := conn.Write(raw); err != nil {
			t.Fatalf("UDP write: %v", err)
		}
		buf := make([]byte, 2048)
		n, err := conn.Read(buf)
		if err != nil {
			t.Fatalf("UDP read: %v", err)
		}
		resp, err := iot.UnmarshalCoAP(buf[:n])
		if err != nil {
			t.Fatalf("UnmarshalCoAP: %v", err)
		}
		return resp
	}

	// 1. CON GET /sensors/temp-42 -> ACK 2.05 Content
	resp := roundtrip(iot.CoAPPacket{
		Type:      iot.CoAPCON,
		Code:      iot.CoAPGET,
		MessageID: 1001,
		Token:     []byte{0xaa, 0xbb},
		Options: []iot.CoAPOption{
			{Number: iot.CoAPOptUriPath, Value: []byte("sensors")},
			{Number: iot.CoAPOptUriPath, Value: []byte("temp-42")},
		},
	})
	if resp.Type != iot.CoAPACK || resp.Code != iot.CoAPContent || resp.MessageID != 1001 ||
		!bytes.Equal(resp.Token, []byte{0xaa, 0xbb}) || string(resp.Payload) != "sensor:temp-42" {
		t.Fatalf("GET unexpected response: %+v payload=%q", resp, resp.Payload)
	}

	// 2. CON POST /sensors/temp-42 -> ACK 2.01 Created
	resp = roundtrip(iot.CoAPPacket{
		Type:      iot.CoAPCON,
		Code:      iot.CoAPPOST,
		MessageID: 1002,
		Token:     []byte{0x01},
		Options: []iot.CoAPOption{
			{Number: iot.CoAPOptUriPath, Value: []byte("sensors")},
			{Number: iot.CoAPOptUriPath, Value: []byte("temp-42")},
		},
		Payload: []byte("ok"),
	})
	if resp.Code != iot.CoAPCreated || string(resp.Payload) != "ok" {
		t.Fatalf("POST unexpected response: %+v payload=%q", resp, resp.Payload)
	}

	// 3. CON GET /unknown -> ACK 4.04 Not Found
	resp = roundtrip(iot.CoAPPacket{
		Type:      iot.CoAPCON,
		Code:      iot.CoAPGET,
		MessageID: 1003,
		Options: []iot.CoAPOption{
			{Number: iot.CoAPOptUriPath, Value: []byte("unknown")},
		},
	})
	if resp.Code != iot.CoAPNotFound {
		t.Fatalf("404 unexpected code: %s", resp.Code)
	}

	// 4. CoAP Observe: GET with Observe=0 then srv.Notify()
	obsResp := roundtrip(iot.CoAPPacket{
		Type:      iot.CoAPCON,
		Code:      iot.CoAPGET,
		MessageID: 1004,
		Token:     []byte{0x55},
		Options: []iot.CoAPOption{
			{Number: iot.CoAPOptObserve, Value: nil},
			{Number: iot.CoAPOptUriPath, Value: []byte("sensors")},
			{Number: iot.CoAPOptUriPath, Value: []byte("temp-42")},
		},
	})
	if _, ok := obsResp.ObserveOption(); !ok {
		t.Fatalf("expected Observe option on initial GET reply")
	}

	srv.Notify("/sensors/temp-42", []byte("25.1C"))
	buf := make([]byte, 2048)
	n, err := conn.Read(buf)
	if err != nil {
		t.Fatalf("UDP read notify: %v", err)
	}
	notif, err := iot.UnmarshalCoAP(buf[:n])
	if err != nil {
		t.Fatalf("UnmarshalCoAP notify: %v", err)
	}
	if notif.Code != iot.CoAPContent || string(notif.Payload) != "25.1C" || !bytes.Equal(notif.Token, []byte{0x55}) {
		t.Fatalf("Notify unexpected packet: %+v payload=%q", notif, notif.Payload)
	}
}

func TestDeviceShadow(t *testing.T) {
	b := iot.NewBroker()
	deltaCh := make(chan iot.Message, 2)
	unsub := b.Subscribe("$things/dev-1/shadow/update/delta", func(msg iot.Message) {
		deltaCh <- msg
	})
	defer unsub()

	store := iot.NewShadowStore(b)
	if err := store.UpdateReported("dev-1", map[string]any{"led": "off", "fw": "1.0"}); err != nil {
		t.Fatalf("UpdateReported: %v", err)
	}
	if err := store.UpdateDesired("dev-1", map[string]any{"led": "on", "fw": "1.0"}); err != nil {
		t.Fatalf("UpdateDesired: %v", err)
	}

	delta := store.Delta("dev-1")
	if !reflect.DeepEqual(delta, map[string]any{"led": "on"}) {
		t.Fatalf("Delta = %#v, want map[led:on]", delta)
	}

	select {
	case msg := <-deltaCh:
		var body map[string]any
		if err := json.Unmarshal(msg.Payload, &body); err != nil {
			t.Fatalf("unmarshal delta payload: %v", err)
		}
		state, _ := body["state"].(map[string]any)
		if state["led"] != "on" {
			t.Fatalf("MQTT delta state = %#v", state)
		}
	case <-time.After(time.Second):
		t.Fatal("timeout waiting for shadow delta MQTT notification")
	}

	// Device reports desired state -> delta becomes empty
	if err := store.UpdateReported("dev-1", map[string]any{"led": "on"}); err != nil {
		t.Fatalf("UpdateReported sync: %v", err)
	}
	if d := store.Delta("dev-1"); len(d) != 0 {
		t.Fatalf("expected empty delta after sync, got %#v", d)
	}
}

func TestOTAManifestAndByteRange(t *testing.T) {
	dir := t.TempDir()
	fwContent := []byte("0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ")
	fwPath := filepath.Join(dir, "v1.2.0.bin")
	if err := os.WriteFile(fwPath, fwContent, 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	app := kilat.New()
	iot.RegisterOTARoutes(app, "/ota", dir)

	// 1. Manifest check
	req := httptest.NewRequest(http.MethodGet, "/ota/manifest.json", nil)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("manifest status %d", rec.Code)
	}
	var manifest iot.OTAManifest
	if err := json.Unmarshal(rec.Body.Bytes(), &manifest); err != nil {
		t.Fatalf("unmarshal manifest: %v", err)
	}
	sum := sha256.Sum256(fwContent)
	wantSHA := hex.EncodeToString(sum[:])
	if manifest.Version != "v1.2.0" || manifest.SHA256 != wantSHA ||
		manifest.Size != int64(len(fwContent)) || manifest.URL != "/ota/firmware/v1.2.0.bin" {
		t.Fatalf("unexpected manifest: %+v", manifest)
	}

	// 2. Byte-Range 206 Partial Content check via c.SendFile
	req = httptest.NewRequest(http.MethodGet, "/ota/firmware/v1.2.0.bin", nil)
	req.Header.Set("Range", "bytes=10-19")
	rec = httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d", rec.Code)
	}
	if rec.Body.String() != "ABCDEFGHIJ" {
		t.Fatalf("range body = %q, want %q", rec.Body.String(), "ABCDEFGHIJ")
	}
}
