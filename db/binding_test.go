package db

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	kilatgo "github.com/Haslab-dev/KilatGo"
)

type bindMemRows struct {
	cols []string
	data [][]driver.Value
	idx  int
}

func (r *bindMemRows) Columns() []string { return r.cols }
func (r *bindMemRows) Close() error      { return nil }
func (r *bindMemRows) Next(dest []driver.Value) error {
	if r.idx >= len(r.data) {
		return io.EOF
	}
	copy(dest, r.data[r.idx])
	r.idx++
	return nil
}

type bindMemConn struct {
	records map[string][]driver.Value
}

func (c *bindMemConn) Prepare(string) (driver.Stmt, error) { return nil, nil }
func (c *bindMemConn) Close() error                  { return nil }
func (c *bindMemConn) Begin() (driver.Tx, error)     { return nil, nil }
func (c *bindMemConn) QueryContext(_ context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	if strings.Contains(query, `"users"`) && len(args) > 0 {
		idStr, _ := args[0].Value.(string)
		if row, ok := c.records[idStr]; ok {
			return &bindMemRows{
				cols: []string{"id", "name", "email"},
				data: [][]driver.Value{row},
			}, nil
		}
	}
	return &bindMemRows{cols: []string{"id", "name", "email"}}, nil
}

type bindMemConnector struct{ conn *bindMemConn }

func (c *bindMemConnector) Connect(context.Context) (driver.Conn, error) { return c.conn, nil }
func (c *bindMemConnector) Driver() driver.Driver                        { return nil }

func TestBindModel(t *testing.T) {
	sqlDB := sql.OpenDB(&bindMemConnector{
		conn: &bindMemConn{
			records: map[string][]driver.Value{
				"42": {"42", "Alice", "alice@example.com"},
			},
		},
	})
	defer sqlDB.Close()

	database := New(sqlDB, SQLite)
	app := kilatgo.New()
	app.Get("/users/:user", func(c *kilatgo.Ctx) error {
		u, ok := c.Get("user")
		if !ok {
			return c.SendStatus(500)
		}
		return c.JSON(200, u)
	}, BindModel(database, "users", "user"))

	// 200 Found
	resp, err := app.Test(httptest.NewRequest("GET", "/users/42", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var got map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
		t.Fatal(err)
	}
	if got["name"] != "Alice" {
		t.Fatalf("expected Alice, got %+v", got)
	}

	// 404 Not Found -> RFC 7807
	resp404, err := app.Test(httptest.NewRequest("GET", "/users/999", nil))
	if err != nil {
		t.Fatal(err)
	}
	defer resp404.Body.Close()
	if resp404.StatusCode != 404 {
		t.Fatalf("expected 404, got %d", resp404.StatusCode)
	}
	if ct := resp404.Header.Get("Content-Type"); ct != "application/problem+json" {
		t.Fatalf("expected application/problem+json, got %q", ct)
	}
}
