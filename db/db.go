package db

import (
	"context"
	"database/sql"
	"errors"
	"log"
	"time"
)

// SlowQueryHook is invoked when a query execution meets or exceeds the slow-query threshold.
type SlowQueryHook func(ctx context.Context, query string, args []any, elapsed time.Duration)

// Option configures a DB instance.
type Option func(*DB)

// WithSlowQueryThreshold enables slow-query logging for queries taking at least d.
// If hook is nil, a default standard-library logger is used.
func WithSlowQueryThreshold(d time.Duration, hook ...SlowQueryHook) Option {
	return func(db *DB) {
		db.slowThreshold = d
		if len(hook) > 0 && hook[0] != nil {
			db.slowHook = hook[0]
		} else if db.slowHook == nil {
			db.slowHook = func(_ context.Context, query string, _ []any, elapsed time.Duration) {
				log.Printf("[kilatdb] slow query (%s): %s", elapsed, query)
			}
		}
	}
}

// DB wraps *sql.DB with dialect awareness, fluent query building, transactions, and observability.
type DB struct {
	sqlDB         *sql.DB
	dialect       Dialect
	slowThreshold time.Duration
	slowHook      SlowQueryHook
}

// New wraps an existing *sql.DB with the given Dialect and options.
func New(sqlDB *sql.DB, dialect Dialect, opts ...Option) *DB {
	d := &DB{
		sqlDB:   sqlDB,
		dialect: dialect,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	return d
}

// Raw returns the underlying *sql.DB.
func (d *DB) Raw() *sql.DB {
	return d.sqlDB
}

// Dialect returns the configured SQL dialect.
func (d *DB) Dialect() Dialect {
	return d.dialect
}

// Close closes the underlying *sql.DB.
func (d *DB) Close() error {
	if d.sqlDB == nil {
		return nil
	}
	return d.sqlDB.Close()
}

// Ping verifies database connectivity.
func (d *DB) Ping(ctx context.Context) error {
	if d.sqlDB == nil {
		return errors.New("kilatdb: nil *sql.DB")
	}
	return d.sqlDB.PingContext(ctx)
}

func (d *DB) logIfSlow(ctx context.Context, query string, args []any, start time.Time) {
	if d.slowThreshold > 0 && d.slowHook != nil {
		elapsed := time.Since(start)
		if elapsed >= d.slowThreshold {
			d.slowHook(ctx, query, args, elapsed)
		}
	}
}

// Exec executes a query without returning any rows.
func (d *DB) Exec(ctx context.Context, query string, args ...any) (sql.Result, error) {
	start := time.Now()
	res, err := d.sqlDB.ExecContext(ctx, query, args...)
	d.logIfSlow(ctx, query, args, start)
	return res, err
}

// Query executes a query that returns rows.
func (d *DB) Query(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	start := time.Now()
	rows, err := d.sqlDB.QueryContext(ctx, query, args...)
	d.logIfSlow(ctx, query, args, start)
	return rows, err
}

// QueryRow executes a query expected to return at most one row.
func (d *DB) QueryRow(ctx context.Context, query string, args ...any) *sql.Row {
	start := time.Now()
	row := d.sqlDB.QueryRowContext(ctx, query, args...)
	d.logIfSlow(ctx, query, args, start)
	return row
}

// Table starts a fluent QueryBuilder bound to this DB and its dialect.
func (d *DB) Table(name string) *QueryBuilder {
	qb := Table(name, d.dialect)
	qb.db = d
	return qb
}

// Tx executes fn within a database transaction, automatically rolling back on
// returned errors or panics, and committing otherwise.
func (d *DB) Tx(ctx context.Context, fn func(tx *sql.Tx) error, opts ...*sql.TxOptions) (err error) {
	var txOpts *sql.TxOptions
	if len(opts) > 0 {
		txOpts = opts[0]
	}
	tx, err := d.sqlDB.BeginTx(ctx, txOpts)
	if err != nil {
		return err
	}

	defer func() {
		if r := recover(); r != nil {
			_ = tx.Rollback()
			panic(r)
		} else if err != nil {
			_ = tx.Rollback()
		} else {
			err = tx.Commit()
		}
	}()

	err = fn(tx)
	return err
}

// Savepoint executes fn inside a named SQL savepoint within tx, rolling back to
// the savepoint on error or panic, and releasing it on success.
func (d *DB) Savepoint(ctx context.Context, tx *sql.Tx, name string, fn func() error) (err error) {
	qName := d.dialect.QuoteIdent(name)
	if _, err = tx.ExecContext(ctx, "SAVEPOINT "+qName); err != nil {
		return err
	}
	defer func() {
		if r := recover(); r != nil {
			_, _ = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+qName)
			panic(r)
		} else if err != nil {
			_, _ = tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT "+qName)
		} else {
			_, err = tx.ExecContext(ctx, "RELEASE SAVEPOINT "+qName)
		}
	}()
	err = fn()
	return err
}
