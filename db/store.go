package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

// SQLStore implements kilatgo.Store backed by a KilatDB *DB instance.
type SQLStore struct {
	db    *DB
	table string
}

var _ kilatgo.Store = (*SQLStore)(nil)

// NewSQLStore creates a SQLStore using tableName (defaults to "_kilat_store") and ensures the table exists.
func NewSQLStore(ctx context.Context, db *DB, tableName ...string) (*SQLStore, error) {
	tbl := "_kilat_store"
	if len(tableName) > 0 && strings.TrimSpace(tableName[0]) != "" {
		tbl = tableName[0]
	}
	s := &SQLStore{db: db, table: tbl}
	if err := s.EnsureTable(ctx); err != nil {
		return nil, err
	}
	return s, nil
}

// EnsureTable creates the backing key-value table if it does not already exist.
func (s *SQLStore) EnsureTable(ctx context.Context) error {
	t := s.db.dialect.QuoteIdent(s.table)
	kCol := s.db.dialect.QuoteIdent("k")
	vCol := s.db.dialect.QuoteIdent("v")
	eCol := s.db.dialect.QuoteIdent("expires_at")
	blobType := "BLOB"
	if s.db.dialect == Postgres {
		blobType = "BYTEA"
	}
	ddl := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s (%s VARCHAR(255) PRIMARY KEY, %s %s NOT NULL, %s BIGINT NOT NULL)",
		t, kCol, vCol, blobType, eCol,
	)
	_, err := s.db.Exec(ctx, ddl)
	return err
}

// Get retrieves a value by key. Returns (nil, false, nil) if missing or expired.
func (s *SQLStore) Get(ctx context.Context, key string) ([]byte, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	q := fmt.Sprintf("SELECT %s, %s FROM %s WHERE %s = %s",
		s.db.dialect.QuoteIdent("v"),
		s.db.dialect.QuoteIdent("expires_at"),
		s.db.dialect.QuoteIdent(s.table),
		s.db.dialect.QuoteIdent("k"),
		s.db.dialect.Placeholder(1),
	)
	var val []byte
	var expiresAt int64
	err := s.db.QueryRow(ctx, q, key).Scan(&val, &expiresAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	if expiresAt > 0 && time.Now().UnixNano() > expiresAt {
		_ = s.Delete(ctx, key)
		return nil, false, nil
	}
	cp := make([]byte, len(val))
	copy(cp, val)
	return cp, true, nil
}

// Set stores a value with an optional TTL (ttl <= 0 means no expiration).
func (s *SQLStore) Set(ctx context.Context, key string, val []byte, ttl time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	var expiresAt int64
	if ttl > 0 {
		expiresAt = time.Now().Add(ttl).UnixNano()
	}
	cp := make([]byte, len(val))
	copy(cp, val)

	query, args, err := Table(s.table, s.db.dialect).Upsert(
		[]string{"k", "v", "expires_at"},
		[]any{key, cp, expiresAt},
		[]string{"k"},
		[]string{"v", "expires_at"},
	)
	if err != nil {
		return err
	}
	_, err = s.db.Exec(ctx, query, args...)
	return err
}

// Delete removes a key from the store.
func (s *SQLStore) Delete(ctx context.Context, key string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	q := fmt.Sprintf("DELETE FROM %s WHERE %s = %s",
		s.db.dialect.QuoteIdent(s.table),
		s.db.dialect.QuoteIdent("k"),
		s.db.dialect.Placeholder(1),
	)
	_, err := s.db.Exec(ctx, q, key)
	return err
}

// Incr atomically increments an integer counter stored at key by delta.
func (s *SQLStore) Incr(ctx context.Context, key string, delta int64, ttl time.Duration) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	var next int64
	err := s.db.Tx(ctx, func(tx *sql.Tx) error {
		sel := fmt.Sprintf("SELECT %s, %s FROM %s WHERE %s = %s",
			s.db.dialect.QuoteIdent("v"),
			s.db.dialect.QuoteIdent("expires_at"),
			s.db.dialect.QuoteIdent(s.table),
			s.db.dialect.QuoteIdent("k"),
			s.db.dialect.Placeholder(1),
		)
		var val []byte
		var expiresAt int64
		now := time.Now()
		err := tx.QueryRowContext(ctx, sel, key).Scan(&val, &expiresAt)
		var cur int64
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if err == nil && (expiresAt == 0 || now.UnixNano() <= expiresAt) {
			parsed, pErr := strconv.ParseInt(string(val), 10, 64)
			if pErr != nil {
				return kilatgo.ErrStoreInvalidCounter
			}
			cur = parsed
		}
		next = cur + delta
		var newExp int64
		if ttl > 0 {
			newExp = now.Add(ttl).UnixNano()
		} else if err == nil && expiresAt > 0 && now.UnixNano() <= expiresAt {
			newExp = expiresAt
		}
		upsertSQL, upsertArgs, uErr := Table(s.table, s.db.dialect).Upsert(
			[]string{"k", "v", "expires_at"},
			[]any{key, []byte(strconv.FormatInt(next, 10)), newExp},
			[]string{"k"},
			[]string{"v", "expires_at"},
		)
		if uErr != nil {
			return uErr
		}
		_, err = tx.ExecContext(ctx, upsertSQL, upsertArgs...)
		return err
	})
	if err != nil {
		return 0, err
	}
	return next, nil
}
