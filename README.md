# ⚡ KilatGo

A lightweight, high-performance Go web framework inspired by **KilatJS**, featuring:

- **Zero external dependencies** in the core package (`net/http` + `sync.Pool`)
- **O(1) per-method static route map** + **per-method segment trie** for dynamic `:param` and `[param]` routes
- **Lazy query parsing** with zero-allocation fast lookup
- **Middleware pipeline** (`app.Use(...)` and per-route middlewares)
- **HTML-first & JSON helpers** (`c.HTML`, `c.JSON`, `c.Text`, `c.BindJSON`)

## Quick Start

```go
package main

import (
    "net/http"
    "github.com/Haslab-dev/kilatgo"
)

func main() {
    app := kilatgo.New()
    app.GET("/", func(c *kilatgo.Ctx) error {
        return c.Text(http.StatusOK, "Hi")
    })
    app.Listen(":3000")
}
```

## Run Tests

```bash
go test -v ./...
```

## Run Benchmarks (KilatGo vs Fiber vs Gin)

```bash
cd benchmarks
go mod tidy
./run_bench.sh
```
