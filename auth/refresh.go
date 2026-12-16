package auth

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"sync"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

var (
	ErrInvalidRefreshToken = errors.New("auth/refresh: invalid or expired refresh token")
	ErrTokenReuseDetected  = errors.New("auth/refresh: token reuse detected, family revoked")
)

type refreshRecord struct {
	FamilyID string `json:"family_id"`
	Subject  string `json:"subject"`
	Used     bool   `json:"used"`
}

// RefreshTokenManager manages rotating refresh tokens with reuse detection
// backed by a kilatgo.Store.
type RefreshTokenManager struct {
	store kilatgo.Store
	ttl   time.Duration
	mu    sync.Mutex
}

// NewRefreshTokenManager creates a RefreshTokenManager with the given store and token TTL.
func NewRefreshTokenManager(store kilatgo.Store, ttl time.Duration) *RefreshTokenManager {
	if ttl <= 0 {
		ttl = 7 * 24 * time.Hour
	}
	return &RefreshTokenManager{store: store, ttl: ttl}
}

func randomToken(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func tokenKey(tok string) string    { return "rt:tok:" + tok }
func familyKey(famID string) string { return "rt:fam:" + famID + ":revoked" }

// Issue creates a new refresh token family and returns (token, familyID, err).
func (m *RefreshTokenManager) Issue(ctx context.Context, subject string) (string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	famID, err := randomToken(16)
	if err != nil {
		return "", "", err
	}
	tok, err := randomToken(32)
	if err != nil {
		return "", "", err
	}
	rec := refreshRecord{FamilyID: famID, Subject: subject, Used: false}
	raw, err := json.Marshal(rec)
	if err != nil {
		return "", "", err
	}
	if err := m.store.Set(ctx, tokenKey(tok), raw, m.ttl); err != nil {
		return "", "", err
	}
	return tok, famID, nil
}

// Rotate validates and consumes token, returning a fresh token in the same family.
// If an already-used token is replayed, the entire token family is revoked and
// ErrTokenReuseDetected is returned.
func (m *RefreshTokenManager) Rotate(ctx context.Context, token string) (string, string, string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()

	raw, ok, err := m.store.Get(ctx, tokenKey(token))
	if err != nil {
		return "", "", "", err
	}
	if !ok {
		return "", "", "", ErrInvalidRefreshToken
	}

	var rec refreshRecord
	if err := json.Unmarshal(raw, &rec); err != nil {
		return "", "", "", ErrInvalidRefreshToken
	}

	// Check if family is already revoked.
	if _, revoked, err := m.store.Get(ctx, familyKey(rec.FamilyID)); err != nil {
		return "", "", "", err
	} else if revoked {
		return "", "", "", ErrTokenReuseDetected
	}

	// Reuse detection: token was already rotated! Revoke entire family.
	if rec.Used {
		_ = m.store.Set(ctx, familyKey(rec.FamilyID), []byte("1"), m.ttl)
		return "", "", "", ErrTokenReuseDetected
	}

	// Mark current token as used (keep in store for TTL to detect future replays).
	rec.Used = true
	usedRaw, err := json.Marshal(rec)
	if err != nil {
		return "", "", "", err
	}
	if err := m.store.Set(ctx, tokenKey(token), usedRaw, m.ttl); err != nil {
		return "", "", "", err
	}

	// Issue next token in the same family.
	nextTok, err := randomToken(32)
	if err != nil {
		return "", "", "", err
	}
	nextRec := refreshRecord{FamilyID: rec.FamilyID, Subject: rec.Subject, Used: false}
	nextRaw, err := json.Marshal(nextRec)
	if err != nil {
		return "", "", "", err
	}
	if err := m.store.Set(ctx, tokenKey(nextTok), nextRaw, m.ttl); err != nil {
		return "", "", "", err
	}
	return nextTok, rec.Subject, rec.FamilyID, nil
}

// RevokeFamily revokes an entire refresh token family.
func (m *RefreshTokenManager) RevokeFamily(ctx context.Context, familyID string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.store.Set(ctx, familyKey(familyID), []byte("1"), m.ttl)
}
