package auth

import (
	"context"
	"crypto"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"strings"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Alg string `json:"alg"`
	Use string `json:"use"`
	N   string `json:"n"`
	E   string `json:"e"`
}

type jwksDoc struct {
	Keys []jwkKey `json:"keys"`
}

// JWKSConfig configures a JWKSVerifier.
type JWKSConfig struct {
	JWKSURL    string
	Store      kilatgo.Store
	CacheTTL   time.Duration // default 1h
	CacheKey   string        // default "jwks:" + JWKSURL
	Issuer     string        // optional expected "iss"
	Audience   string        // optional expected "aud"
	HTTPClient *http.Client
}

// JWKSVerifier fetches and caches JWKS keys via kilatgo.Store and verifies RS256 JWTs.
type JWKSVerifier struct {
	cfg JWKSConfig
}

// NewJWKSVerifier creates a new JWKSVerifier.
func NewJWKSVerifier(cfg JWKSConfig) *JWKSVerifier {
	if cfg.CacheTTL <= 0 {
		cfg.CacheTTL = time.Hour
	}
	if cfg.CacheKey == "" {
		cfg.CacheKey = "jwks:" + cfg.JWKSURL
	}
	if cfg.HTTPClient == nil {
		cfg.HTTPClient = &http.Client{Timeout: 10 * time.Second}
	}
	return &JWKSVerifier{cfg: cfg}
}

func (v *JWKSVerifier) loadJWKS(ctx context.Context, forceRefresh bool) (jwksDoc, error) {
	if !forceRefresh && v.cfg.Store != nil {
		if raw, ok, err := v.cfg.Store.Get(ctx, v.cfg.CacheKey); err == nil && ok {
			var doc jwksDoc
			if json.Unmarshal(raw, &doc) == nil && len(doc.Keys) > 0 {
				return doc, nil
			}
		}
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.cfg.JWKSURL, nil)
	if err != nil {
		return jwksDoc{}, err
	}
	resp, err := v.cfg.HTTPClient.Do(req)
	if err != nil {
		return jwksDoc{}, err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return jwksDoc{}, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return jwksDoc{}, fmt.Errorf("auth/jwks: endpoint returned %d", resp.StatusCode)
	}
	var doc jwksDoc
	if err := json.Unmarshal(body, &doc); err != nil {
		return jwksDoc{}, err
	}
	if v.cfg.Store != nil {
		_ = v.cfg.Store.Set(ctx, v.cfg.CacheKey, body, v.cfg.CacheTTL)
	}
	return doc, nil
}

func (v *JWKSVerifier) findPublicKey(ctx context.Context, kid string) (*rsa.PublicKey, error) {
	doc, err := v.loadJWKS(ctx, false)
	if err != nil {
		return nil, err
	}
	if pub, ok := matchRSAKey(doc, kid); ok {
		return pub, nil
	}
	// Key rotation fallback: refresh JWKS once if kid not found in cache.
	doc, err = v.loadJWKS(ctx, true)
	if err != nil {
		return nil, err
	}
	if pub, ok := matchRSAKey(doc, kid); ok {
		return pub, nil
	}
	return nil, errors.New("auth/jwks: matching signing key not found")
}

func matchRSAKey(doc jwksDoc, kid string) (*rsa.PublicKey, bool) {
	for _, k := range doc.Keys {
		if k.Kty != "RSA" {
			continue
		}
		if kid != "" && k.Kid != kid {
			continue
		}
		pub, err := parseRSAPublicKey(k.N, k.E)
		if err == nil {
			return pub, true
		}
	}
	return nil, false
}

func parseRSAPublicKey(nStr, eStr string) (*rsa.PublicKey, error) {
	nBytes, err := base64.RawURLEncoding.DecodeString(nStr)
	if err != nil {
		return nil, err
	}
	eBytes, err := base64.RawURLEncoding.DecodeString(eStr)
	if err != nil {
		return nil, err
	}
	n := new(big.Int).SetBytes(nBytes)
	e := 0
	for _, b := range eBytes {
		e = (e << 8) | int(b)
	}
	if n.Sign() <= 0 || e <= 1 {
		return nil, errors.New("auth/jwks: invalid RSA key parameters")
	}
	return &rsa.PublicKey{N: n, E: e}, nil
}

// Verify verifies an RS256 JWT token against the JWKS and returns its claims.
func (v *JWKSVerifier) Verify(ctx context.Context, token string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("auth/jwks: invalid JWT format")
	}

	rawHdr, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return nil, errors.New("auth/jwks: invalid JWT header")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(rawHdr, &hdr); err != nil {
		return nil, errors.New("auth/jwks: malformed JWT header")
	}
	if hdr.Alg != "RS256" {
		return nil, fmt.Errorf("auth/jwks: unsupported alg %q", hdr.Alg)
	}

	pub, err := v.findPublicKey(ctx, hdr.Kid)
	if err != nil {
		return nil, err
	}

	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return nil, errors.New("auth/jwks: invalid signature encoding")
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(pub, crypto.SHA256, digest[:], sig); err != nil {
		return nil, errors.New("auth/jwks: invalid token signature")
	}

	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("auth/jwks: invalid JWT payload")
	}
	var claims map[string]any
	if err := json.Unmarshal(rawPayload, &claims); err != nil {
		return nil, err
	}

	now := time.Now().Unix()
	if exp, ok := claims["exp"].(float64); ok && now > int64(exp) {
		return nil, errors.New("auth/jwks: token expired")
	}
	if nbf, ok := claims["nbf"].(float64); ok && now < int64(nbf) {
		return nil, errors.New("auth/jwks: token not yet valid")
	}
	if v.cfg.Issuer != "" {
		if iss, _ := claims["iss"].(string); iss != v.cfg.Issuer {
			return nil, errors.New("auth/jwks: invalid issuer")
		}
	}
	if v.cfg.Audience != "" && !matchAudience(claims["aud"], v.cfg.Audience) {
		return nil, errors.New("auth/jwks: invalid audience")
	}
	return claims, nil
}

func matchAudience(aud any, expected string) bool {
	switch a := aud.(type) {
	case string:
		return a == expected
	case []any:
		for _, item := range a {
			if s, ok := item.(string); ok && s == expected {
				return true
			}
		}
	}
	return false
}

// Middleware returns a KilatGo middleware that verifies Bearer RS256 JWTs via JWKS
// and stores the decoded claims in c.Locals(contextKey) (default "user").
func (v *JWKSVerifier) Middleware(contextKey ...string) kilatgo.Middleware {
	ctxKey := "user"
	if len(contextKey) > 0 && contextKey[0] != "" {
		ctxKey = contextKey[0]
	}
	return func(c *kilatgo.Ctx) error {
		raw := c.GetHeader("Authorization")
		const prefix = "Bearer "
		if len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
			return c.Problem(kilatgo.NewProblem(http.StatusUnauthorized, "Unauthorized", "Missing or malformed Bearer token"))
		}
		claims, err := v.Verify(c.Context(), strings.TrimSpace(raw[len(prefix):]))
		if err != nil {
			return c.Problem(kilatgo.NewProblem(http.StatusUnauthorized, "Unauthorized", err.Error()))
		}
		c.Locals(ctxKey, claims)
		return c.Next()
	}
}
