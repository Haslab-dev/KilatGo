package kilatgo_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
	"github.com/Haslab-dev/KilatGo/middleware"
)

func TestMemoryStore_BasicTTLAndIncr(t *testing.T) {
	store := kilatgo.NewMemoryStore(20 * time.Millisecond)
	defer store.Close()

	ctx := context.Background()

	if err := store.Set(ctx, "k1", []byte("v1"), 60*time.Millisecond); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	got, ok, err := store.Get(ctx, "k1")
	if err != nil || !ok || string(got) != "v1" {
		t.Fatalf("Get = (%q, %v, %v), want (\"v1\", true, nil)", got, ok, err)
	}

	// Mutating returned slice must not corrupt store
	got[0] = 'X'
	got2, ok, _ := store.Get(ctx, "k1")
	if !ok || string(got2) != "v1" {
		t.Fatalf("store mutated via returned slice: %q", got2)
	}

	// Wait for TTL expiration
	time.Sleep(90 * time.Millisecond)
	if _, ok, _ := store.Get(ctx, "k1"); ok {
		t.Fatal("expected k1 to expire")
	}

	// Incr
	n, err := store.Incr(ctx, "cnt", 1, 80*time.Millisecond)
	if err != nil || n != 1 {
		t.Fatalf("Incr #1 = (%d, %v), want (1, nil)", n, err)
	}
	n, err = store.Incr(ctx, "cnt", 4, 80*time.Millisecond)
	if err != nil || n != 5 {
		t.Fatalf("Incr #2 = (%d, %v), want (5, nil)", n, err)
	}

	// Delete
	if err := store.Delete(ctx, "cnt"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	if _, ok, _ := store.Get(ctx, "cnt"); ok {
		t.Fatal("expected cnt to be deleted")
	}

	// Close idempotency
	if err := store.Close(); err != nil {
		t.Fatalf("second Close failed: %v", err)
	}
}

func TestMiddlewares_WithUnifiedStore(t *testing.T) {
	store := kilatgo.NewMemoryStore(time.Second)
	defer store.Close()

	app := kilatgo.New()
	var postCount atomic.Int32
	var getCount atomic.Int32

	app.Use(middleware.RateLimiter(middleware.RateLimitConfig{
		Max:        5,
		Expiration: time.Minute,
		Store:      store,
	}))
	app.POST("/orders", func(c *kilatgo.Ctx) error {
		n := postCount.Add(1)
		return c.JSON(201, map[string]int32{"seq": n})
	}, middleware.Idempotency(middleware.IdempotencyConfig{
		TTL:   time.Minute,
		Store: store,
	}))
	app.GET("/data", func(c *kilatgo.Ctx) error {
		n := getCount.Add(1)
		return c.JSON(200, map[string]int32{"hits": n})
	}, middleware.Cache(middleware.CacheConfig{
		Expiration: time.Minute,
		Store:      store,
	}))

	srv := httptest.NewServer(app)
	defer srv.Close()

	// 1. Idempotency replay
	req1, _ := http.NewRequest(http.MethodPost, srv.URL+"/orders", strings.NewReader(`{}`))
	req1.Header.Set("Idempotency-Key", "order-abc")
	resp1, err := http.DefaultClient.Do(req1)
	if err != nil {
		t.Fatalf("POST #1 failed: %v", err)
	}
	resp1.Body.Close()

	req2, _ := http.NewRequest(http.MethodPost, srv.URL+"/orders", strings.NewReader(`{}`))
	req2.Header.Set("Idempotency-Key", "order-abc")
	resp2, err := http.DefaultClient.Do(req2)
	if err != nil {
		t.Fatalf("POST #2 failed: %v", err)
	}
	b2, _ := io.ReadAll(resp2.Body)
	resp2.Body.Close()
	if resp2.Header.Get("Idempotency-Replayed") != "true" || !strings.Contains(string(b2), `"seq":1`) {
		t.Fatalf("expected idempotent replay, got hdr=%q body=%q", resp2.Header.Get("Idempotency-Replayed"), b2)
	}
	if postCount.Load() != 1 {
		t.Fatalf("expected handler called once, got %d", postCount.Load())
	}

	// 2. Cache MISS then HIT
	g1, err := http.Get(srv.URL + "/data")
	if err != nil {
		t.Fatalf("GET #1 failed: %v", err)
	}
	g1.Body.Close()
	if g1.Header.Get("X-Cache") != "MISS" {
		t.Fatalf("expected X-Cache=MISS, got %q", g1.Header.Get("X-Cache"))
	}

	g2, err := http.Get(srv.URL + "/data")
	if err != nil {
		t.Fatalf("GET #2 failed: %v", err)
	}
	g2.Body.Close()
	if g2.Header.Get("X-Cache") != "HIT" {
		t.Fatalf("expected X-Cache=HIT, got %q", g2.Header.Get("X-Cache"))
	}
	if getCount.Load() != 1 {
		t.Fatalf("expected GET handler called once, got %d", getCount.Load())
	}

	// 3. Rate limiter: 4 requests used so far; 5th succeeds, 6th returns 429
	g5, err := http.Get(srv.URL + "/data")
	if err != nil {
		t.Fatalf("GET #5 failed: %v", err)
	}
	g5.Body.Close()
	if g5.StatusCode != 200 {
		t.Fatalf("expected 5th request 200, got %d", g5.StatusCode)
	}

	g6, err := http.Get(srv.URL + "/data")
	if err != nil {
		t.Fatalf("GET #6 failed: %v", err)
	}
	g6.Body.Close()
	if g6.StatusCode != 429 {
		t.Fatalf("expected 6th request 429, got %d", g6.StatusCode)
	}
}

func generateTestCerts(t *testing.T) (caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM []byte) {
	t.Helper()

	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "KilatGo Test CA"},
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
	cliCertPEM, cliKeyPEM = signLeaf(3, "kilat-client", nil)
	return
}

func TestApp_ListenMTLS(t *testing.T) {
	caPEM, srvCertPEM, srvKeyPEM, cliCertPEM, cliKeyPEM := generateTestCerts(t)
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.pem")
	srvCertFile := filepath.Join(dir, "srv.pem")
	srvKeyFile := filepath.Join(dir, "srv.key")
	if err := os.WriteFile(caFile, caPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srvCertFile, srvCertPEM, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(srvKeyFile, srvKeyPEM, 0600); err != nil {
		t.Fatal(err)
	}

	// Find a free port
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	app := kilatgo.New(kilatgo.Config{DisableStartupMessage: true})
	app.GET("/secure", func(c *kilatgo.Ctx) error {
		return c.SendString("mtls-ok")
	})

	errCh := make(chan error, 1)
	go func() {
		errCh <- app.ListenMTLS(addr, srvCertFile, srvKeyFile, caFile)
	}()
	defer app.Shutdown(context.Background())

	caPool := x509.NewCertPool()
	caPool.AppendCertsFromPEM(caPEM)

	cliCert, err := tls.X509KeyPair(cliCertPEM, cliKeyPEM)
	if err != nil {
		t.Fatal(err)
	}

	// Wait briefly for server to bind
	mtlsClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{
				RootCAs:      caPool,
				Certificates: []tls.Certificate{cliCert},
			},
		},
	}

	var resp *http.Response
	for i := 0; i < 20; i++ {
		resp, err = mtlsClient.Get("https://" + addr + "/secure")
		if err == nil {
			break
		}
		time.Sleep(25 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("mTLS request failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 || string(body) != "mtls-ok" {
		t.Fatalf("unexpected mTLS response: %d %q", resp.StatusCode, body)
	}

	// Client without client cert must be rejected
	noCertClient := &http.Client{
		Transport: &http.Transport{
			TLSClientConfig: &tls.Config{RootCAs: caPool},
		},
	}
	if _, err := noCertClient.Get("https://" + addr + "/secure"); err == nil {
		t.Fatal("expected TLS handshake failure when client presents no certificate")
	}
}
