package auth

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

func signRS256(t *testing.T, priv *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	hdrBytes, _ := json.Marshal(map[string]any{"alg": "RS256", "typ": "JWT", "kid": kid})
	payBytes, _ := json.Marshal(claims)
	h := base64.RawURLEncoding.EncodeToString(hdrBytes)
	p := base64.RawURLEncoding.EncodeToString(payBytes)
	signingInput := h + "." + p
	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, priv, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatalf("SignPKCS1v15 failed: %v", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestOAuth2PKCEAndPresets(t *testing.T) {
	pkce, err := GeneratePKCE()
	if err != nil {
		t.Fatalf("GeneratePKCE failed: %v", err)
	}
	if len(pkce.Verifier) < 40 || pkce.Method != "S256" || pkce.Challenge == "" {
		t.Fatalf("unexpected PKCE: %+v", pkce)
	}

	g := GoogleProvider("cid", "csec", "https://app.example/cb")
	if !strings.Contains(g.AuthEndpoint, "accounts.google.com") {
		t.Fatalf("unexpected google endpoint: %s", g.AuthEndpoint)
	}
	gh := GitHubProvider("cid", "csec", "https://app.example/cb")
	if !strings.Contains(gh.AuthEndpoint, "github.com") {
		t.Fatalf("unexpected github endpoint: %s", gh.AuthEndpoint)
	}
	ms := MicrosoftProvider("my-tenant", "cid", "csec", "https://app.example/cb")
	if !strings.Contains(ms.AuthEndpoint, "my-tenant") {
		t.Fatalf("unexpected microsoft endpoint: %s", ms.AuthEndpoint)
	}
	kc := KeycloakProvider("https://sso.example", "prod", "cid", "csec", "https://app.example/cb")
	if !strings.Contains(kc.TokenEndpoint, "/realms/prod/") {
		t.Fatalf("unexpected keycloak endpoint: %s", kc.TokenEndpoint)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseForm(); err != nil {
			t.Fatal(err)
		}
		if r.Form.Get("code") != "auth-code-123" || r.Form.Get("code_verifier") != pkce.Verifier {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token":  "at-xyz",
			"token_type":    "Bearer",
			"expires_in":    3600,
			"refresh_token": "rt-xyz",
		})
	}))
	defer srv.Close()

	cfg := &OAuth2Config{
		ClientID:      "cid",
		ClientSecret:  "csec",
		RedirectURL:   "https://app.example/cb",
		AuthEndpoint:  srv.URL + "/auth",
		TokenEndpoint: srv.URL + "/token",
		Scopes:        []string{"openid", "profile"},
	}

	authURL := cfg.AuthURL("state-99", &pkce)
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Query().Get("code_challenge") != pkce.Challenge || parsed.Query().Get("state") != "state-99" {
		t.Fatalf("unexpected AuthURL query: %s", authURL)
	}

	tok, err := cfg.ExchangeCode(context.Background(), "auth-code-123", &pkce)
	if err != nil {
		t.Fatalf("ExchangeCode failed: %v", err)
	}
	if tok.AccessToken != "at-xyz" || tok.RefreshToken != "rt-xyz" {
		t.Fatalf("unexpected token response: %+v", tok)
	}
}

func TestJWKSVerifierAndRBACMiddleware(t *testing.T) {
	priv, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	nB64 := base64.RawURLEncoding.EncodeToString(priv.N.Bytes())
	eB64 := base64.RawURLEncoding.EncodeToString(big.NewInt(int64(priv.E)).Bytes())

	var hits atomic.Int32
	jwksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{
				{"kty": "RSA", "kid": "k1", "alg": "RS256", "use": "sig", "n": nB64, "e": eB64},
			},
		})
	}))
	defer jwksSrv.Close()

	store := kilatgo.NewMemoryStore()
	defer store.Close()

	verifier := NewJWKSVerifier(JWKSConfig{
		JWKSURL:  jwksSrv.URL,
		Store:    store,
		CacheTTL: time.Minute,
		Issuer:   "https://issuer.example",
		Audience: "kilat-api",
	})

	validTok := signRS256(t, priv, "k1", map[string]any{
		"sub":         "user-1",
		"iss":         "https://issuer.example",
		"aud":         "kilat-api",
		"exp":         float64(time.Now().Add(time.Hour).Unix()),
		"roles":       []string{"admin"},
		"permissions": []string{"users:read", "users:write"},
	})

	// Verify twice; JWKS endpoint should only be hit once due to Store caching.
	claims, err := verifier.Verify(context.Background(), validTok)
	if err != nil || claims["sub"] != "user-1" {
		t.Fatalf("Verify 1 failed: %v %+v", err, claims)
	}
	if _, err := verifier.Verify(context.Background(), validTok); err != nil {
		t.Fatalf("Verify 2 failed: %v", err)
	}
	if hits.Load() != 1 {
		t.Fatalf("expected 1 JWKS fetch (cached), got %d", hits.Load())
	}

	// Tampered signature must fail
	if _, err := verifier.Verify(context.Background(), validTok+"x"); err == nil {
		t.Fatal("expected tampered token to fail")
	}

	// Expired token must fail
	expTok := signRS256(t, priv, "k1", map[string]any{
		"sub": "user-1",
		"iss": "https://issuer.example",
		"aud": "kilat-api",
		"exp": float64(time.Now().Add(-time.Minute).Unix()),
	})
	if _, err := verifier.Verify(context.Background(), expTok); err == nil {
		t.Fatal("expected expired token to fail")
	}

	// RBAC Middleware integration with KilatGo
	app := kilatgo.New()
	app.GET("/admin", func(c *kilatgo.Ctx) error {
		return c.SendString("ok")
	}, verifier.Middleware(), RequireRole("admin"), RequirePermission("users:write"))

	app.GET("/superadmin", func(c *kilatgo.Ctx) error {
		return c.SendString("ok")
	}, verifier.Middleware(), RequireRole("superadmin"))

	// Valid admin request -> 200
	req := httptest.NewRequest(http.MethodGet, "/admin", nil)
	req.Header.Set("Authorization", "Bearer "+validTok)
	rec := httptest.NewRecorder()
	app.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /admin, got %d: %s", rec.Code, rec.Body.String())
	}

	// Missing role -> 403
	req2 := httptest.NewRequest(http.MethodGet, "/superadmin", nil)
	req2.Header.Set("Authorization", "Bearer "+validTok)
	rec2 := httptest.NewRecorder()
	app.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for /superadmin, got %d", rec2.Code)
	}
}

func TestRefreshTokenRotationAndReuseDetection(t *testing.T) {
	store := kilatgo.NewMemoryStore()
	defer store.Close()

	mgr := NewRefreshTokenManager(store, time.Hour)
	ctx := context.Background()

	t1, famID, err := mgr.Issue(ctx, "user-42")
	if err != nil || t1 == "" || famID == "" {
		t.Fatalf("Issue failed: %v", err)
	}

	// Normal rotation t1 -> t2
	t2, sub, fam2, err := mgr.Rotate(ctx, t1)
	if err != nil || sub != "user-42" || fam2 != famID || t2 == t1 {
		t.Fatalf("Rotate t1 failed: t2=%q sub=%q fam=%q err=%v", t2, sub, fam2, err)
	}

	// Replay t1 -> ErrTokenReuseDetected and revokes family!
	if _, _, _, err := mgr.Rotate(ctx, t1); !errors.Is(err, ErrTokenReuseDetected) {
		t.Fatalf("expected ErrTokenReuseDetected on replay, got %v", err)
	}

	// Now t2 (same family) must also be rejected!
	if _, _, _, err := mgr.Rotate(ctx, t2); !errors.Is(err, ErrTokenReuseDetected) {
		t.Fatalf("expected ErrTokenReuseDetected for family token t2 after replay, got %v", err)
	}
}
