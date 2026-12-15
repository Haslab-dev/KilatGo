package middleware

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/Haslab-dev/KilatGo"
)

// JWTConfig configures the zero-dependency HS256 JWT middleware.
type JWTConfig struct {
	Secret     string
	ContextKey string // default "user"
	HeaderName string // default "Authorization"
	AuthScheme string // default "Bearer"
}

// SignJWT signs a claims map with HMAC-SHA256 (HS256) using Go stdlib only.
func SignJWT(claims map[string]any, secret string, ttl ...time.Duration) (string, error) {
	header := base64.RawURLEncoding.EncodeToString([]byte(`{"alg":"HS256","typ":"JWT"}`))
	payloadMap := make(map[string]any, len(claims)+2)
	for k, v := range claims {
		payloadMap[k] = v
	}
	now := time.Now().Unix()
	if _, ok := payloadMap["iat"]; !ok {
		payloadMap["iat"] = now
	}
	if len(ttl) > 0 && ttl[0] > 0 {
		payloadMap["exp"] = now + int64(ttl[0].Seconds())
	}
	pb, err := json.Marshal(payloadMap)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(pb)
	signingInput := header + "." + payload
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return signingInput + "." + sig, nil
}

// VerifyJWT verifies an HS256 JWT signature and expiration (exp) claim.
func VerifyJWT(token, secret string) (map[string]any, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return nil, errors.New("invalid token format")
	}
	signingInput := parts[0] + "." + parts[1]
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(signingInput))
	expected := mac.Sum(nil)
	actual, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil || !hmac.Equal(actual, expected) {
		return nil, errors.New("invalid token signature")
	}
	rawPayload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errors.New("invalid token payload")
	}
	var claims map[string]any
	if err := json.Unmarshal(rawPayload, &claims); err != nil {
		return nil, err
	}
	if exp, ok := claims["exp"].(float64); ok && time.Now().Unix() > int64(exp) {
		return nil, errors.New("token expired")
	}
	return claims, nil
}

// JWT returns a zero-dependency HS256 JWT authentication middleware.
func JWT(cfg JWTConfig) kilatgo.Middleware {
	ctxKey := cfg.ContextKey
	if ctxKey == "" {
		ctxKey = "user"
	}
	hdr := cfg.HeaderName
	if hdr == "" {
		hdr = "Authorization"
	}
	scheme := cfg.AuthScheme
	if scheme == "" {
		scheme = "Bearer"
	}
	prefix := scheme + " "

	return func(c *kilatgo.Ctx) error {
		raw := c.GetHeader(hdr)
		if len(raw) <= len(prefix) || !strings.EqualFold(raw[:len(prefix)], prefix) {
			return c.Problem(kilatgo.NewProblem(http.StatusUnauthorized, "Unauthorized", "Missing or malformed JWT"))
		}
		claims, err := VerifyJWT(strings.TrimSpace(raw[len(prefix):]), cfg.Secret)
		if err != nil {
			return c.Problem(kilatgo.NewProblem(http.StatusUnauthorized, "Unauthorized", err.Error()))
		}
		c.Locals(ctxKey, claims)
		return c.Next()
	}
}
