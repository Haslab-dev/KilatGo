package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"
)

const migrationsTable = "_kilat_migrations"

// Migration represents a versioned SQL migration pair.
type Migration struct {
	Version int64
	Name    string
	UpSQL   string
	DownSQL string
}

// MigrationStatus describes whether a migration has been applied.
type MigrationStatus struct {
	Version int64
	Name    string
	Applied bool
}

// Migrator manages forward and backward SQL schema migrations tracked in _kilat_migrations.
type Migrator struct {
	db   *DB
	fsys fs.FS
}

// NewMigrator creates a Migrator reading NNNN_name.up.sql / NNNN_name.down.sql from fsys.
func NewMigrator(db *DB, fsys fs.FS) *Migrator {
	return &Migrator{db: db, fsys: fsys}
}

// NewMigratorDir creates a Migrator reading migration files from a filesystem directory.
func NewMigratorDir(db *DB, dir string) *Migrator {
	return &Migrator{db: db, fsys: os.DirFS(dir)}
}

func (m *Migrator) ensureTable(ctx context.Context) error {
	t := m.db.dialect.QuoteIdent(migrationsTable)
	vCol := m.db.dialect.QuoteIdent("version")
	nCol := m.db.dialect.QuoteIdent("name")
	aCol := m.db.dialect.QuoteIdent("applied_at")
	ddl := fmt.Sprintf(
		"CREATE TABLE IF NOT EXISTS %s (%s BIGINT PRIMARY KEY, %s VARCHAR(255) NOT NULL, %s BIGINT NOT NULL)",
		t, vCol, nCol, aCol,
	)
	_, err := m.db.Exec(ctx, ddl)
	return err
}

func (m *Migrator) loadMigrations() ([]Migration, error) {
	if m.fsys == nil {
		return nil, errors.New("kilatdb/migrator: nil fs.FS")
	}
	entries, err := fs.ReadDir(m.fsys, ".")
	if err != nil {
		return nil, err
	}
	byVer := make(map[int64]*Migration)
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		var dir string
		var base string
		if strings.HasSuffix(name, ".up.sql") {
			dir = "up"
			base = strings.TrimSuffix(name, ".up.sql")
		} else if strings.HasSuffix(name, ".down.sql") {
			dir = "down"
			base = strings.TrimSuffix(name, ".down.sql")
		} else {
			continue
		}
		idx := strings.IndexByte(base, '_')
		if idx <= 0 {
			continue
		}
		ver, err := strconv.ParseInt(base[:idx], 10, 64)
		if err != nil {
			continue
		}
		migName := base[idx+1:]
		raw, err := fs.ReadFile(m.fsys, name)
		if err != nil {
			return nil, err
		}
		mig, ok := byVer[ver]
		if !ok {
			mig = &Migration{Version: ver, Name: migName}
			byVer[ver] = mig
		}
		if dir == "up" {
			mig.UpSQL = string(raw)
		} else {
			mig.DownSQL = string(raw)
		}
	}

	out := make([]Migration, 0, len(byVer))
	for _, mig := range byVer {
		out = append(out, *mig)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Version < out[j].Version })
	return out, nil
}

func (m *Migrator) appliedVersions(ctx context.Context) (map[int64]bool, error) {
	q := fmt.Sprintf("SELECT %s FROM %s ORDER BY %s ASC",
		m.db.dialect.QuoteIdent("version"),
		m.db.dialect.QuoteIdent(migrationsTable),
		m.db.dialect.QuoteIdent("version"),
	)
	rows, err := m.db.Query(ctx, q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	applied := make(map[int64]bool)
	for rows.Next() {
		var ver int64
		if err := rows.Scan(&ver); err != nil {
			return nil, err
		}
		applied[ver] = true
	}
	return applied, rows.Err()
}

// Up applies all pending up-migrations in ascending version order.
func (m *Migrator) Up(ctx context.Context) (int, error) {
	if err := m.ensureTable(ctx); err != nil {
		return 0, err
	}
	migs, err := m.loadMigrations()
	if err != nil {
		return 0, err
	}
	applied, err := m.appliedVersions(ctx)
	if err != nil {
		return 0, err
	}

	count := 0
	for _, mig := range migs {
		if applied[mig.Version] || strings.TrimSpace(mig.UpSQL) == "" {
			continue
		}
		err := m.db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, mig.UpSQL); err != nil {
				return fmt.Errorf("kilatdb/migrator: up %d (%s): %w", mig.Version, mig.Name, err)
			}
			ins := fmt.Sprintf("INSERT INTO %s (%s, %s, %s) VALUES (%s, %s, %s)",
				m.db.dialect.QuoteIdent(migrationsTable),
				m.db.dialect.QuoteIdent("version"),
				m.db.dialect.QuoteIdent("name"),
				m.db.dialect.QuoteIdent("applied_at"),
				m.db.dialect.Placeholder(1),
				m.db.dialect.Placeholder(2),
				m.db.dialect.Placeholder(3),
			)
			_, err := tx.ExecContext(ctx, ins, mig.Version, mig.Name, time.Now().UTC().Unix())
			return err
		})
		if err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// Down rolls back up to steps applied migrations in descending version order.
// If steps <= 0, it rolls back 1 migration.
func (m *Migrator) Down(ctx context.Context, steps int) (int, error) {
	if steps <= 0 {
		steps = 1
	}
	if err := m.ensureTable(ctx); err != nil {
		return 0, err
	}
	migs, err := m.loadMigrations()
	if err != nil {
		return 0, err
	}
	applied, err := m.appliedVersions(ctx)
	if err != nil {
		return 0, err
	}

	count := 0
	for i := len(migs) - 1; i >= 0 && count < steps; i-- {
		mig := migs[i]
		if !applied[mig.Version] {
			continue
		}
		if strings.TrimSpace(mig.DownSQL) == "" {
			return count, fmt.Errorf("kilatdb/migrator: missing down migration for %d (%s)", mig.Version, mig.Name)
		}
		err := m.db.Tx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, mig.DownSQL); err != nil {
				return fmt.Errorf("kilatdb/migrator: down %d (%s): %w", mig.Version, mig.Name, err)
			}
			del := fmt.Sprintf("DELETE FROM %s WHERE %s = %s",
				m.db.dialect.QuoteIdent(migrationsTable),
				m.db.dialect.QuoteIdent("version"),
				m.db.dialect.Placeholder(1),
			)
			_, err := tx.ExecContext(ctx, del, mig.Version)
			return err
		})
		if err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

// Status returns the ordered list of migrations and whether each is applied.
func (m *Migrator) Status(ctx context.Context) ([]MigrationStatus, error) {
	if err := m.ensureTable(ctx); err != nil {
		return nil, err
	}
	migs, err := m.loadMigrations()
	if err != nil {
		return nil, err
	}
	applied, err := m.appliedVersions(ctx)
	if err != nil {
		return nil, err
	}
	res := make([]MigrationStatus, len(migs))
	for i, mig := range migs {
		res[i] = MigrationStatus{
			Version: mig.Version,
			Name:    mig.Name,
			Applied: applied[mig.Version],
		}
	}
	return res, nil
}
