package db

import (
	"fmt"
	"net/http"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

// BindModel returns a KilatGo middleware that resolves a route parameter (paramName)
// against the given table's "id" column, storing the resulting row as map[string]any
// in c.Set(paramName, row). Returns an RFC 7807 404 ProblemDetail if not found.
func BindModel(database *DB, table, paramName string) kilatgo.Middleware {
	return func(c *kilatgo.Ctx) error {
		if database == nil {
			return c.Problem(kilatgo.NewProblem(http.StatusInternalServerError, "Internal Server Error", "database is nil"))
		}
		id := c.Param(paramName)
		if id == "" {
			return c.Problem(kilatgo.NewProblem(http.StatusNotFound, "Not Found", fmt.Sprintf("missing route parameter %q", paramName)))
		}

		qb := database.Table(table).
			Where(database.Dialect().QuoteIdent("id")+" = ?", id).
			Limit(1)
		query, args, err := qb.Build()
		if err != nil {
			return err
		}

		rows, err := database.Query(c.Context(), query, args...)
		if err != nil {
			return err
		}
		defer rows.Close()

		if !rows.Next() {
			if rerr := rows.Err(); rerr != nil {
				return rerr
			}
			return c.Problem(kilatgo.NewProblem(http.StatusNotFound, "Not Found", fmt.Sprintf("%s %q not found", table, id)))
		}

		cols, err := rows.Columns()
		if err != nil {
			return err
		}

		rawVals := make([]any, len(cols))
		scanPtrs := make([]any, len(cols))
		for i := range rawVals {
			scanPtrs[i] = &rawVals[i]
		}
		if err := rows.Scan(scanPtrs...); err != nil {
			return err
		}

		record := make(map[string]any, len(cols))
		for i, col := range cols {
			if b, ok := rawVals[i].([]byte); ok {
				record[col] = string(b)
			} else {
				record[col] = rawVals[i]
			}
		}

		c.Set(paramName, record)
		return c.Next()
	}
}
