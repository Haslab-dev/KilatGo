package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

// --- Tiny In-Memory database/sql/driver for testing ---

type memRow struct {
	cols []string
	vals []driver.Value
}

type memDBState struct {
	mu          sync.Mutex
	migrations  map[int64]string
	kv          map[string]kvEntry
	txCommits   int
	txRollbacks int
	execDelay   time.Duration
	executedSQL []string
}

type kvEntry struct {
	v         []byte
	expiresAt int64
}

func newMemState() *memDBState {
	return &memDBState{
		migrations: make(map[int64]string),
		kv:         make(map[string]kvEntry),
	}
}

type memConnector struct {
	state *memDBState
}

func (c *memConnector) Connect(_ context.Context) (driver.Conn, error) {
	return &memConn{state: c.state}, nil
}

func (c *memConnector) Driver() driver.Driver { return &memDriver{state: c.state} }

type memDriver struct{ state *memDBState }

func (d *memDriver) Open(_ string) (driver.Conn, error) {
	return &memConn{state: d.state}, nil
}

type memConn struct{ state *memDBState }

func (c *memConn) Prepare(query string) (driver.Stmt, error) { return nil, errors.New("unsupported") }
func (c *memConn) Close() error                              { return nil }
func (c *memConn) Begin() (driver.Tx, error)                 { return &memTx{state: c.state}, nil }
func (c *memConn) BeginTx(_ context.Context, _ driver.TxOptions) (driver.Tx, error) {
	return &memTx{state: c.state}, nil
}
func (c *memConn) Ping(_ context.Context) error { return nil }

func (c *memConn) ExecContext(_ context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	if c.state.execDelay > 0 {
		time.Sleep(c.state.execDelay)
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.state.executedSQL = append(c.state.executedSQL, query)

	q := strings.TrimSpace(query)
	switch {
	case strings.HasPrefix(q, "CREATE TABLE"),
		strings.HasPrefix(q, "DROP TABLE"),
		strings.HasPrefix(q, "SAVEPOINT"),
		strings.HasPrefix(q, "ROLLBACK TO SAVEPOINT"),
		strings.HasPrefix(q, "RELEASE SAVEPOINT"):
		return driver.RowsAffected(0), nil
	case strings.Contains(q, `INSERT INTO "_kilat_migrations"`):
		ver := args[0].Value.(int64)
		name := args[1].Value.(string)
		c.state.migrations[ver] = name
		return driver.RowsAffected(1), nil
	case strings.Contains(q, `DELETE FROM "_kilat_migrations"`):
		ver := args[0].Value.(int64)
		delete(c.state.migrations, ver)
		return driver.RowsAffected(1), nil
	case strings.Contains(q, `INSERT INTO "_kilat_store"`):
		key := args[0].Value.(string)
		val := append([]byte(nil), args[1].Value.([]byte)...)
		exp := args[2].Value.(int64)
		c.state.kv[key] = kvEntry{v: val, expiresAt: exp}
		return driver.RowsAffected(1), nil
	case strings.Contains(q, `DELETE FROM "_kilat_store"`):
		key := args[0].Value.(string)
		delete(c.state.kv, key)
		return driver.RowsAffected(1), nil
	}
	return driver.RowsAffected(0), nil
}

func (c *memConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if c.state.execDelay > 0 {
		time.Sleep(c.state.execDelay)
	}
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	c.state.executedSQL = append(c.state.executedSQL, query)

	if strings.Contains(query, `FROM "_kilat_migrations"`) {
		var rows [][]driver.Value
		for ver := range c.state.migrations {
			rows = append(rows, []driver.Value{ver})
		}
		return &memRows{cols: []string{"version"}, rows: rows}, nil
	}
	if strings.Contains(query, `FROM "_kilat_store"`) {
		key := args[0].Value.(string)
		e, ok := c.state.kv[key]
		if !ok {
			return &memRows{cols: []string{"v", "expires_at"}}, nil
		}
		return &memRows{
			cols: []string{"v", "expires_at"},
			rows: [][]driver.Value{{append([]byte(nil), e.v...), e.expiresAt}},
		}, nil
	}
	return &memRows{cols: []string{"ok"}, rows: [][]driver.Value{{int64(1)}}}, nil
}

type memTx struct{ state *memDBState }

func (t *memTx) Commit() error {
	t.state.mu.Lock()
	t.state.txCommits++
	t.state.mu.Unlock()
	return nil
}

func (t *memTx) Rollback() error {
	t.state.mu.Lock()
	t.state.txRollbacks++
	t.state.mu.Unlock()
	return nil
}

type memRows struct {
	cols []string
	rows [][]driver.Value
	idx  int
}

func (r *memRows) Columns() []string { return r.cols }
func (r *memRows) Close() error      { return nil }
func (r *memRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.rows) {
		return io.EOF
	}
	copy(dest, r.rows[r.idx])
	r.idx++
	return nil
}

func openMemDB(t *testing.T, opts ...Option) (*DB, *memDBState) {
	t.Helper()
	st := newMemState()
	sqlDB := sql.OpenDB(&memConnector{state: st})
	t.Cleanup(func() { _ = sqlDB.Close() })
	return New(sqlDB, SQLite, opts...), st
}

// --- Tests ---

func TestDialectsAndQueryBuilder(t *testing.T) {
	// Postgres placeholders, quoting, CursorAfter
	q, args, err := Table("users", Postgres).
		Select("id", "email").
		Where("active = ?", true).
		CursorAfter("id", 42).
		Limit(10).
		Offset(20).
		Build()
	if err != nil {
		t.Fatalf("Build failed: %v", err)
	}
	wantPG := `SELECT "id", "email" FROM "users" WHERE (active = $1) AND ("id" > $2) ORDER BY "id" ASC LIMIT 10 OFFSET 20`
	if q != wantPG {
		t.Fatalf("got:\n  %s\nwant:\n  %s", q, wantPG)
	}
	if len(args) != 2 || args[0] != true || args[1] != 42 {
		t.Fatalf("unexpected args: %#v", args)
	}

	// MySQL quoting & Upsert
	uq, uargs, err := Table("items", MySQL).Upsert(
		[]string{"id", "qty"},
		[]any{1, 5},
		[]string{"id"},
		[]string{"qty"},
	)
	if err != nil {
		t.Fatalf("Upsert failed: %v", err)
	}
	wantMySQL := "INSERT INTO `items` (`id`, `qty`) VALUES (?, ?) ON DUPLICATE KEY UPDATE `qty` = VALUES(`qty`)"
	if uq != wantMySQL {
		t.Fatalf("got: %s\nwant: %s", uq, wantMySQL)
	}
	if len(uargs) != 2 {
		t.Fatalf("unexpected upsert args: %#v", uargs)
	}

	// Postgres Upsert & Update & SoftDelete
	pq, pargs, err := Table("items", Postgres).Upsert(
		[]string{"id", "qty"},
		[]any{1, 5},
		[]string{"id"},
		[]string{"qty"},
	)
	if err != nil {
		t.Fatalf("PG Upsert failed: %v", err)
	}
	wantPGUpsert := `INSERT INTO "items" ("id", "qty") VALUES ($1, $2) ON CONFLICT ("id") DO UPDATE SET "qty" = EXCLUDED."qty"`
	if pq != wantPGUpsert || len(pargs) != 2 {
		t.Fatalf("got: %s (%v)", pq, pargs)
	}

	sdq, sdargs, err := Table("users", Postgres).Where("id = ?", 7).SoftDelete()
	if err != nil {
		t.Fatalf("SoftDelete failed: %v", err)
	}
	if !strings.HasPrefix(sdq, `UPDATE "users" SET "deleted_at" = $1 WHERE (id = $2)`) || len(sdargs) != 2 {
		t.Fatalf("unexpected SoftDelete: %s %v", sdq, sdargs)
	}

	dq, dargs, err := Table("users", SQLite).Where("id = ?", 9).Delete()
	if err != nil || dq != `DELETE FROM "users" WHERE (id = ?)` || len(dargs) != 1 {
		t.Fatalf("unexpected Delete: %s %v %v", dq, dargs, err)
	}
}

func TestTxRollbackOnErrorAndPanic(t *testing.T) {
	d, st := openMemDB(t)
	ctx := context.Background()

	if err := d.Ping(ctx); err != nil {
		t.Fatalf("Ping failed: %v", err)
	}

	// Commit
	if err := d.Tx(ctx, func(tx *sql.Tx) error {
		return d.Savepoint(ctx, tx, "sp1", func() error { return nil })
	}); err != nil {
		t.Fatalf("Tx commit failed: %v", err)
	}
	if st.txCommits != 1 || st.txRollbacks != 0 {
		t.Fatalf("expected 1 commit, 0 rollbacks, got %d/%d", st.txCommits, st.txRollbacks)
	}

	// Error rollback
	_ = d.Tx(ctx, func(tx *sql.Tx) error {
		return errors.New("boom")
	})
	if st.txRollbacks != 1 {
		t.Fatalf("expected 1 rollback on error, got %d", st.txRollbacks)
	}

	// Panic rollback
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("expected panic to propagate")
			}
		}()
		_ = d.Tx(ctx, func(tx *sql.Tx) error {
			panic("kaboom")
		})
	}()
	if st.txRollbacks != 2 {
		t.Fatalf("expected 2 rollbacks after panic, got %d", st.txRollbacks)
	}
}

func TestMigratorUpDown(t *testing.T) {
	d, st := openMemDB(t)
	ctx := context.Background()

	fsys := fstest.MapFS{
		"0001_init.up.sql":     {Data: []byte("CREATE TABLE users (id INT);")},
		"0001_init.down.sql":   {Data: []byte("DROP TABLE users;")},
		"0002_posts.up.sql":    {Data: []byte("CREATE TABLE posts (id INT);")},
		"0002_posts.down.sql":  {Data: []byte("DROP TABLE posts;")},
	}

	m := NewMigrator(d, fsys)
	n, err := m.Up(ctx)
	if err != nil || n != 2 {
		t.Fatalf("Up failed: n=%d err=%v", n, err)
	}
	if len(st.migrations) != 2 {
		t.Fatalf("expected 2 applied migrations, got %d", len(st.migrations))
	}

	// Re-running Up should apply 0
	n, err = m.Up(ctx)
	if err != nil || n != 0 {
		t.Fatalf("second Up should be 0, got %d err=%v", n, err)
	}

	// Down 1 step
	n, err = m.Down(ctx, 1)
	if err != nil || n != 1 {
		t.Fatalf("Down failed: n=%d err=%v", n, err)
	}
	statuses, err := m.Status(ctx)
	if err != nil || len(statuses) != 2 {
		t.Fatalf("Status failed: %v", err)
	}
	if !statuses[0].Applied || statuses[1].Applied {
		t.Fatalf("unexpected migration statuses: %+v", statuses)
	}
}

func TestSQLStoreTTLandIncr(t *testing.T) {
	d, _ := openMemDB(t)
	ctx := context.Background()

	store, err := NewSQLStore(ctx, d)
	if err != nil {
		t.Fatalf("NewSQLStore failed: %v", err)
	}

	if err := store.Set(ctx, "hello", []byte("world"), 0); err != nil {
		t.Fatalf("Set failed: %v", err)
	}
	v, ok, err := store.Get(ctx, "hello")
	if err != nil || !ok || string(v) != "world" {
		t.Fatalf("Get failed: v=%q ok=%v err=%v", v, ok, err)
	}

	// TTL expiration
	if err := store.Set(ctx, "ephemeral", []byte("temp"), 15*time.Millisecond); err != nil {
		t.Fatalf("Set TTL failed: %v", err)
	}
	time.Sleep(25 * time.Millisecond)
	_, ok, err = store.Get(ctx, "ephemeral")
	if err != nil || ok {
		t.Fatalf("expected expired key to be missing, ok=%v err=%v", ok, err)
	}

	// Incr
	c1, err := store.Incr(ctx, "hits", 3, time.Minute)
	if err != nil || c1 != 3 {
		t.Fatalf("Incr 1 failed: %d %v", c1, err)
	}
	c2, err := store.Incr(ctx, "hits", 4, 0)
	if err != nil || c2 != 7 {
		t.Fatalf("Incr 2 failed: %d %v", c2, err)
	}
	raw, ok, _ := store.Get(ctx, "hits")
	if !ok || string(raw) != strconv.Itoa(7) {
		t.Fatalf("unexpected counter value: %q", raw)
	}

	// Non-integer Incr returns ErrStoreInvalidCounter
	if _, err := store.Incr(ctx, "hello", 1, 0); !errors.Is(err, kilatgo.ErrStoreInvalidCounter) {
		t.Fatalf("expected ErrStoreInvalidCounter, got %v", err)
	}

	// Delete
	if err := store.Delete(ctx, "hello"); err != nil {
		t.Fatalf("Delete failed: %v", err)
	}
	_, ok, _ = store.Get(ctx, "hello")
	if ok {
		t.Fatal("expected deleted key to be absent")
	}
}

func TestSlowQueryHook(t *testing.T) {
	var mu sync.Mutex
	var logged []string
	d, st := openMemDB(t, WithSlowQueryThreshold(5*time.Millisecond, func(_ context.Context, query string, _ []any, _ time.Duration) {
		mu.Lock()
		logged = append(logged, query)
		mu.Unlock()
	}))
	st.execDelay = 10 * time.Millisecond

	_, err := d.Exec(context.Background(), "SELECT 1")
	if err != nil {
		t.Fatalf("Exec failed: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(logged) != 1 || logged[0] != "SELECT 1" {
		t.Fatalf("expected slow query hook to fire, got %v", logged)
	}
}
