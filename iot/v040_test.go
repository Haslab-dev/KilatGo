package iot_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/iot"
)

func generateIoTTestCerts(t *testing.T) (caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM []byte) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "KilatGo IoT CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		t.Fatal(err)
	}
	caPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER})

	signLeaf := func(serial int64, cn string, ips []net.IP) ([]byte, []byte) {
		k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		tmpl := &x509.Certificate{
			SerialNumber: big.NewInt(serial),
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
			IPAddresses:  ips,
			DNSNames:     []string{"localhost"},
		}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, caTmpl, &k.PublicKey, caKey)
		if err != nil {
			t.Fatal(err)
		}
		kDER, err := x509.MarshalECPrivateKey(k)
		if err != nil {
			t.Fatal(err)
		}
		return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kDER})
	}

	srvCertPEM, srvKeyPEM = signLeaf(2, "localhost", []net.IP{net.ParseIP("127.0.0.1")})
	cliCertPEM, cliKeyPEM = signLeaf(3, "edge-device-01", nil)
	return
}

func TestBroker_ListenMTLS(t *testing.T) {
	caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM := generateIoTTestCerts(t)

	srvTLS, err := iot.NewMTLSConfigFromPEM(srvCertPEM, srvKeyPEM, caPEM)
	if err != nil {
		t.Fatalf("NewMTLSConfigFromPEM failed: %v", err)
	}

	// Find free TCP port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	broker := iot.NewBroker()
	defer broker.Close()

	go func() {
		_ = broker.ListenTLS(addr, srvTLS)
	}()

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(caPEM)
	cliCert, err := tls.X509KeyPair(cliCertPEM, cliKeyPEM)
	if err != nil {
		t.Fatal(err)
	}

	cliTLS := &tls.Config{
		RootCAs:      caPool,
		Certificates: []tls.Certificate{cliCert},
	}

	var client *iot.Client
	for i := 0; i < 20; i++ {
		client, err = iot.DialTLS(addr, "edge-01", cliTLS)
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("DialTLS with valid client cert failed: %v", err)
	}
	defer client.Close()

	gotCh := make(chan iot.Message, 1)
	if err := client.Subscribe("sensors/+/temp", 0, func(msg iot.Message) {
		gotCh <- msg
	}); err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	if err := client.Publish("sensors/room1/temp", []byte("23.5"), 0, false); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	select {
	case msg := <-gotCh:
		if msg.Topic != "sensors/room1/temp" || string(msg.Payload) != "23.5" {
			t.Fatalf("unexpected message: %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for mTLS MQTT message")
	}

	// Client without client cert must be rejected
	noCertTLS := &tls.Config{RootCAs: caPool}
	if badCli, err := iot.DialTLS(addr, "untrusted", noCertTLS); err == nil {
		// Depending on TLS 1.3 handshake timing, the alert may arrive on first read/write
		pubErr := badCli.Publish("a/b", []byte("x"), 1, false)
		_ = badCli.Close()
		if pubErr == nil {
			t.Fatal("expected mTLS rejection when client presents no certificate")
		}
	}
}

func TestBroker_WebSocketMQTT(t *testing.T) {
	broker := iot.NewBroker()
	defer broker.Close()

	app := kilatgo.New()
	broker.BridgeWebSocket(app, "/mqtt")

	ts := httptest.NewServer(app)
	defer ts.Close()

	wsURL := "ws" + strings.TrimPrefix(ts.URL, "http") + "/mqtt"

	subClient, err := iot.DialWebSocket(wsURL, "ws-sub")
	if err != nil {
		t.Fatalf("DialWebSocket sub failed: %v", err)
	}
	defer subClient.Close()

	pubClient, err := iot.DialWebSocket(wsURL, "ws-pub")
	if err != nil {
		t.Fatalf("DialWebSocket pub failed: %v", err)
	}
	defer pubClient.Close()

	gotCh := make(chan iot.Message, 1)
	if err := subClient.Subscribe("ws/telemetry/#", 0, func(msg iot.Message) {
		gotCh <- msg
	}); err != nil {
		t.Fatalf("WS Subscribe failed: %v", err)
	}

	if err := pubClient.Publish("ws/telemetry/cpu", []byte(`{"load":0.42}`), 0, false); err != nil {
		t.Fatalf("WS Publish failed: %v", err)
	}

	select {
	case msg := <-gotCh:
		if msg.Topic != "ws/telemetry/cpu" || string(msg.Payload) != `{"load":0.42}` {
			t.Fatalf("unexpected WS MQTT message: %+v", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for MQTT-over-WebSocket message")
	}
}

func TestCBORRPC_Roundtrip(t *testing.T) {
	toInt64 := func(v any) int64 {
		switch n := v.(type) {
		case int64:
			return n
		case uint64:
			return int64(n)
		default:
			return 0
		}
	}

	rpc := iot.NewRPCServer()
	rpc.Register("math.add", func(ctx context.Context, params any) (any, error) {
		m, ok := params.(map[string]any)
		if !ok {
			return nil, errors.New("params must be map")
		}
		return map[string]any{"sum": toInt64(m["a"]) + toInt64(m["b"])}, nil
	})
	rpc.Register("fail.op", func(ctx context.Context, params any) (any, error) {
		return nil, errors.New("device offline")
	})

	app := kilatgo.New()
	rpc.Mount(app, "/rpc")

	ts := httptest.NewServer(app)
	defer ts.Close()

	client := iot.NewRPCClient(ts.URL+"/rpc", ts.Client())

	res, err := client.Call(context.Background(), "math.add", map[string]any{"a": 19, "b": 23})
	if err != nil {
		t.Fatalf("RPC Call failed: %v", err)
	}
	resMap, ok := res.(map[string]any)
	if !ok || toInt64(resMap["sum"]) != 42 {
		t.Fatalf("unexpected RPC result: %#v", res)
	}

	if _, err := client.Call(context.Background(), "fail.op", nil); err == nil || !strings.Contains(err.Error(), "device offline") {
		t.Fatalf("expected 'device offline' error, got %v", err)
	}

	if _, err := client.Call(context.Background(), "unknown.method", nil); err == nil || !strings.Contains(err.Error(), "method not found") {
		t.Fatalf("expected 'method not found' error, got %v", err)
	}
}
