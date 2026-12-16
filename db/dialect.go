package db

import (
	"fmt"
	"strings"
)

// Dialect represents a supported SQL database dialect.
type Dialect int

const (
	SQLite Dialect = iota
	Postgres
	MySQL
)

// String returns the dialect name.
func (d Dialect) String() string {
	switch d {
	case SQLite:
		return "sqlite"
	case Postgres:
		return "postgres"
	case MySQL:
		return "mysql"
	default:
		return "unknown"
	}
}

// Placeholder returns the parameter placeholder for 1-based parameter index n.
func (d Dialect) Placeholder(n int) string {
	if d == Postgres {
		return fmt.Sprintf("$%d", n)
	}
	return "?"
}

// QuoteIdent quotes a SQL identifier (supporting dotted table.column names).
func (d Dialect) QuoteIdent(ident string) string {
	ident = strings.TrimSpace(ident)
	if ident == "" || ident == "*" {
		return ident
	}
	if strings.Contains(ident, ".") {
		parts := strings.Split(ident, ".")
		for i, p := range parts {
			if p != "*" {
				parts[i] = d.quoteSingle(p)
			}
		}
		return strings.Join(parts, ".")
	}
	return d.quoteSingle(ident)
}

func (d Dialect) quoteSingle(s string) string {
	s = strings.TrimSpace(s)
	if d == MySQL {
		s = strings.ReplaceAll(s, "`", "``")
		return "`" + s + "`"
	}
	s = strings.ReplaceAll(s, `"`, `""`)
	return `"` + s + `"`
}

// UpsertClause formats a dialect-specific upsert conflict resolution clause.
func (d Dialect) UpsertClause(conflictCols []string, updateCols []string) string {
	if d == MySQL {
		if len(updateCols) == 0 {
			if len(conflictCols) == 0 {
				return ""
			}
			c := d.QuoteIdent(conflictCols[0])
			return fmt.Sprintf("ON DUPLICATE KEY UPDATE %s = %s", c, c)
		}
		sets := make([]string, len(updateCols))
		for i, col := range updateCols {
			q := d.QuoteIdent(col)
			sets[i] = fmt.Sprintf("%s = VALUES(%s)", q, q)
		}
		return "ON DUPLICATE KEY UPDATE " + strings.Join(sets, ", ")
	}

	// SQLite and Postgres share ON CONFLICT (...) DO UPDATE SET / DO NOTHING.
	quotedConflicts := make([]string, len(conflictCols))
	for i, col := range conflictCols {
		quotedConflicts[i] = d.QuoteIdent(col)
	}
	target := "(" + strings.Join(quotedConflicts, ", ") + ")"
	if len(updateCols) == 0 {
		return "ON CONFLICT " + target + " DO NOTHING"
	}
	sets := make([]string, len(updateCols))
	for i, col := range updateCols {
		q := d.QuoteIdent(col)
		sets[i] = fmt.Sprintf("%s = EXCLUDED.%s", q, q)
	}
	return "ON CONFLICT " + target + " DO UPDATE SET " + strings.Join(sets, ", ")
}

// rewritePlaceholders converts '?' placeholders in an expression to dialect-specific placeholders
// starting at startIdx (1-based), returning the rewritten expression and next parameter index.
func (d Dialect) rewritePlaceholders(expr string, startIdx int) (string, int) {
	if d != Postgres || !strings.Contains(expr, "?") {
		count := strings.Count(expr, "?")
		return expr, startIdx + count
	}
	var b strings.Builder
	b.Grow(len(expr) + 8)
	idx := startIdx
	inSingleQuote := false
	for i := 0; i < len(expr); i++ {
		ch := expr[i]
		if ch == '\'' {
			inSingleQuote = !inSingleQuote
			b.WriteByte(ch)
			continue
		}
		if ch == '?' && !inSingleQuote {
			b.WriteString(d.Placeholder(idx))
			idx++
		} else {
			b.WriteByte(ch)
		}
	}
	return b.String(), idx
}
