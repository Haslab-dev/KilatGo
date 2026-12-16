package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

type whereClause struct {
	cond string
	args []any
}

// QueryBuilder constructs dialect-aware SQL queries fluently.
type QueryBuilder struct {
	db      *DB
	dialect Dialect
	table   string
	cols    []string
	wheres  []whereClause
	orders  []string
	limit   int
	offset  int
	hasLim  bool
	hasOff  bool
}

// Table creates a new QueryBuilder for the given table and optional dialect (defaults to SQLite).
func Table(name string, dialect ...Dialect) *QueryBuilder {
	d := SQLite
	if len(dialect) > 0 {
		d = dialect[0]
	}
	return &QueryBuilder{
		dialect: d,
		table:   name,
	}
}

// Dialect sets the dialect on the QueryBuilder.
func (q *QueryBuilder) Dialect(d Dialect) *QueryBuilder {
	q.dialect = d
	return q
}

// Select specifies the columns to retrieve.
func (q *QueryBuilder) Select(cols ...string) *QueryBuilder {
	q.cols = append(q.cols, cols...)
	return q
}

// Where appends a WHERE condition (using '?' placeholders, automatically rewritten for Postgres).
func (q *QueryBuilder) Where(cond string, args ...any) *QueryBuilder {
	q.wheres = append(q.wheres, whereClause{cond: cond, args: args})
	return q
}

// OrderBy appends an ORDER BY expression (e.g. "created_at DESC").
func (q *QueryBuilder) OrderBy(expr string) *QueryBuilder {
	if strings.TrimSpace(expr) != "" {
		q.orders = append(q.orders, expr)
	}
	return q
}

// Limit sets the maximum number of rows to return.
func (q *QueryBuilder) Limit(n int) *QueryBuilder {
	q.limit = n
	q.hasLim = true
	return q
}

// Offset sets the row offset.
func (q *QueryBuilder) Offset(n int) *QueryBuilder {
	q.offset = n
	q.hasOff = true
	return q
}

// CursorAfter adds a keyset pagination condition (col > cursor) and orders by col ASC if no order is set.
func (q *QueryBuilder) CursorAfter(col string, cursor any) *QueryBuilder {
	q.wheres = append(q.wheres, whereClause{
		cond: q.dialect.QuoteIdent(col) + " > ?",
		args: []any{cursor},
	})
	if len(q.orders) == 0 {
		q.orders = append(q.orders, q.dialect.QuoteIdent(col)+" ASC")
	}
	return q
}

func (q *QueryBuilder) buildWhere(startIdx int) (string, []any, int) {
	if len(q.wheres) == 0 {
		return "", nil, startIdx
	}
	parts := make([]string, len(q.wheres))
	var args []any
	idx := startIdx
	for i, w := range q.wheres {
		rewritten, nextIdx := q.dialect.rewritePlaceholders(w.cond, idx)
		parts[i] = "(" + rewritten + ")"
		args = append(args, w.args...)
		idx = nextIdx
	}
	return " WHERE " + strings.Join(parts, " AND "), args, idx
}

// Build constructs the SELECT SQL query and bound arguments.
func (q *QueryBuilder) Build() (string, []any, error) {
	if strings.TrimSpace(q.table) == "" {
		return "", nil, errors.New("kilatdb: table name is required")
	}
	var b strings.Builder
	b.WriteString("SELECT ")
	if len(q.cols) == 0 {
		b.WriteByte('*')
	} else {
		quoted := make([]string, len(q.cols))
		for i, c := range q.cols {
			quoted[i] = q.dialect.QuoteIdent(c)
		}
		b.WriteString(strings.Join(quoted, ", "))
	}
	b.WriteString(" FROM ")
	b.WriteString(q.dialect.QuoteIdent(q.table))

	whereSQL, args, _ := q.buildWhere(1)
	b.WriteString(whereSQL)

	if len(q.orders) > 0 {
		b.WriteString(" ORDER BY ")
		b.WriteString(strings.Join(q.orders, ", "))
	}
	if q.hasLim {
		b.WriteString(fmt.Sprintf(" LIMIT %d", q.limit))
	}
	if q.hasOff {
		b.WriteString(fmt.Sprintf(" OFFSET %d", q.offset))
	}
	return b.String(), args, nil
}

// Insert builds an INSERT INTO statement for the given columns and values.
func (q *QueryBuilder) Insert(cols []string, vals []any) (string, []any, error) {
	if strings.TrimSpace(q.table) == "" {
		return "", nil, errors.New("kilatdb: table name is required")
	}
	if len(cols) == 0 || len(cols) != len(vals) {
		return "", nil, errors.New("kilatdb: cols and vals must be non-empty and equal length")
	}
	quotedCols := make([]string, len(cols))
	placeholders := make([]string, len(cols))
	for i, c := range cols {
		quotedCols[i] = q.dialect.QuoteIdent(c)
		placeholders[i] = q.dialect.Placeholder(i + 1)
	}
	query := fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)",
		q.dialect.QuoteIdent(q.table),
		strings.Join(quotedCols, ", "),
		strings.Join(placeholders, ", "),
	)
	args := make([]any, len(vals))
	copy(args, vals)
	return query, args, nil
}

// Upsert builds a dialect-aware INSERT ... ON CONFLICT / ON DUPLICATE KEY UPDATE statement.
func (q *QueryBuilder) Upsert(cols []string, vals []any, conflictCols []string, updateCols []string) (string, []any, error) {
	base, args, err := q.Insert(cols, vals)
	if err != nil {
		return "", nil, err
	}
	clause := q.dialect.UpsertClause(conflictCols, updateCols)
	if clause != "" {
		return base + " " + clause, args, nil
	}
	return base, args, nil
}

// Update builds an UPDATE statement with deterministic column ordering and WHERE clauses.
func (q *QueryBuilder) Update(sets map[string]any) (string, []any, error) {
	if strings.TrimSpace(q.table) == "" {
		return "", nil, errors.New("kilatdb: table name is required")
	}
	if len(sets) == 0 {
		return "", nil, errors.New("kilatdb: update requires at least one column")
	}
	keys := make([]string, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	setParts := make([]string, len(keys))
	args := make([]any, 0, len(keys)+len(q.wheres))
	idx := 1
	for i, k := range keys {
		setParts[i] = fmt.Sprintf("%s = %s", q.dialect.QuoteIdent(k), q.dialect.Placeholder(idx))
		args = append(args, sets[k])
		idx++
	}

	whereSQL, whereArgs, _ := q.buildWhere(idx)
	args = append(args, whereArgs...)

	query := fmt.Sprintf("UPDATE %s SET %s%s",
		q.dialect.QuoteIdent(q.table),
		strings.Join(setParts, ", "),
		whereSQL,
	)
	return query, args, nil
}

// Delete builds a DELETE FROM statement using the configured WHERE clauses.
func (q *QueryBuilder) Delete() (string, []any, error) {
	if strings.TrimSpace(q.table) == "" {
		return "", nil, errors.New("kilatdb: table name is required")
	}
	whereSQL, args, _ := q.buildWhere(1)
	query := fmt.Sprintf("DELETE FROM %s%s", q.dialect.QuoteIdent(q.table), whereSQL)
	return query, args, nil
}

// SoftDelete builds an UPDATE statement setting deletedAtCol (default "deleted_at") to now UTC.
func (q *QueryBuilder) SoftDelete(deletedAtCol ...string) (string, []any, error) {
	col := "deleted_at"
	if len(deletedAtCol) > 0 && strings.TrimSpace(deletedAtCol[0]) != "" {
		col = deletedAtCol[0]
	}
	return q.Update(map[string]any{col: time.Now().UTC()})
}

// Query executes the built SELECT query on the bound DB.
func (q *QueryBuilder) Query(ctx context.Context) (*sql.Rows, error) {
	if q.db == nil {
		return nil, errors.New("kilatdb: query builder is not bound to a DB")
	}
	sqlStr, args, err := q.Build()
	if err != nil {
		return nil, err
	}
	return q.db.Query(ctx, sqlStr, args...)
}

// QueryRow executes the built SELECT query on the bound DB and returns a single row.
func (q *QueryBuilder) QueryRow(ctx context.Context) (*sql.Row, error) {
	if q.db == nil {
		return nil, errors.New("kilatdb: query builder is not bound to a DB")
	}
	sqlStr, args, err := q.Build()
	if err != nil {
		return nil, err
	}
	return q.db.QueryRow(ctx, sqlStr, args...), nil
}
