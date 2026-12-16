package kilatgo

import (
	"context"
	"errors"
	"strconv"
	"sync"
	"time"
)

// ErrStoreInvalidCounter is returned by Incr when the existing key's value
// cannot be parsed as an integer.
var ErrStoreInvalidCounter = errors.New("kilatgo/store: value is not an integer")

// Store defines a unified key-value storage backend for middlewares and
// extensions (rate limiting, idempotency, response caching, etc.).
type Store interface {
	Get(ctx context.Context, key string) ([]byte, bool, error)
	Set(ctx context.Context, key string, val []byte, ttl time.Duration) error
	Delete(ctx context.Context, key string) error
	Incr(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error)
}

type memEntry struct {
	val       []byte
	expiresAt time.Time // zero means no expiration
}

func (e memEntry) expired(now time.Time) bool {
	return !e.expiresAt.IsZero() && now.After(e.expiresAt)
}

// MemoryStore is a thread-safe in-memory implementation of Store with per-key
// TTL expiration and background cleanup.
type MemoryStore struct {
	mu        sync.RWMutex
	data      map[string]memEntry
	stopCh    chan struct{}
	closeOnce sync.Once
}

// NewMemoryStore creates a new MemoryStore. An optional cleanupInterval controls
// how frequently expired keys are purged (defaults to 1 minute).
func NewMemoryStore(cleanupInterval ...time.Duration) *MemoryStore {
	interval := time.Minute
	if len(cleanupInterval) > 0 && cleanupInterval[0] > 0 {
		interval = cleanupInterval[0]
	}
	ms := &MemoryStore{
		data:   make(map[string]memEntry),
		stopCh: make(chan struct{}),
	}
	go ms.cleanupLoop(interval)
	return ms
}

func (m *MemoryStore) cleanupLoop(interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-m.stopCh:
			return
		case now := <-ticker.C:
			m.mu.Lock()
			for k, e := range m.data {
				if e.expired(now) {
					delete(m.data, k)
				}
			}
			m.mu.Unlock()
		}
	}
}

// Close stops the background cleanup goroutine. It is safe to call multiple times.
func (m *MemoryStore) Close() error {
	m.closeOnce.Do(func() {
		close(m.stopCh)
	})
	return nil
}

// Get retrieves the value for key. Returns (nil, false, nil) if missing or expired.
func (m *MemoryStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	now := time.Now()
	m.mu.RLock()
	e, ok := m.data[key]
	m.mu.RUnlock()
	if !ok || e.expired(now) {
		return nil, false, nil
	}
	cp := make([]byte, len(e.val))
	copy(cp, e.val)
	return cp, true, nil
}

// Set stores val under key with an optional TTL (ttl <= 0 means no expiration).
func (m *MemoryStore) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var exp time.Time
	if ttl > 0 {
		exp = time.Now().Add(ttl)
	}
	cp := make([]byte, len(val))
	copy(cp, val)

	m.mu.Lock()
	m.data[key] = memEntry{val: cp, expiresAt: exp}
	m.mu.Unlock()
	return nil
}

// Delete removes key from the store.
func (m *MemoryStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	delete(m.data, key)
	m.mu.Unlock()
	return nil
}

// Incr atomically increments the integer stored at key by delta.
// If key does not exist or is expired, it is initialized to delta with the given ttl.
// Existing non-expired keys preserve their remaining TTL.
func (m *MemoryStore) Incr(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	now := time.Now()
	m.mu.Lock()
	defer m.mu.Unlock()

	e, ok := m.data[key]
	if !ok || e.expired(now) {
		var exp time.Time
		if ttl > 0 {
			exp = now.Add(ttl)
		}
		m.data[key] = memEntry{
			val:       []byte(strconv.FormatInt(delta, 10)),
			expiresAt: exp,
		}
		return delta, nil
	}

	cur, err := strconv.ParseInt(string(e.val), 10, 64)
	if err != nil {
		return 0, ErrStoreInvalidCounter
	}
	next := cur + delta
	e.val = []byte(strconv.FormatInt(next, 10))
	m.data[key] = e
	return next, nil
}
