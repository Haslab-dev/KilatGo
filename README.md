# ⚡ KilatGo (v0.6.0)

A zero-dependency, high-performance Go web framework and IoT protocol suite inspired by **KilatJS**, with full **Go Fiber v3 API parity**.

📖 **Documentation & Benchmarks:** [https://haslab-dev.github.io/KilatGo/](https://haslab-dev.github.io/KilatGo/)

## Highlights (v0.6.0)

- **Zero-dependency HTTP/1.1 engine** — custom zero-allocation TCP keep-alive loop (`sync.Pool` contexts, `bufio.Reader`, `json.Encoder`, and 1s atomic Date cache)
- **Full Go Fiber v3 parity** — unified `c.Bind().All/JSON/Query/URI/Header/Cookie/Form`, `Config.Immutable`, `app.Test()`, `app.Route()`, `kilatgo.Map`, and `kilatgo.NewError()`
- **O(1) per-method static route map** + **per-method segment trie** for `:param`, `[param]`, and `*wildcard` routes
- **RFC 7807 `ProblemDetail`** — `kilatgo.NewProblem(status, title, detail)` and `c.Problem(p)`
- **Built-in Observability & Docs** — Prometheus `/metrics` (`middleware.Metrics()`), OpenAPI `/openapi.json` & Swagger UI `/docs` (`app.Swagger(title, version)`), and `/livez` / `/readyz` (`middleware.Healthcheck()`)
- **Polyglot Resilience Middlewares** — `TraceContext` (W3C `traceparent`), `StructuredLogger` (PII redaction), `Idempotency`, `ConcurrencyLimiter`, `CircuitBreaker`, `Deprecation`, `JWT`, `RateLimiter`, `CORS`, `Helmet`, `CSRF`, `ETag`, `Cache`, `Timeout`, `Compress`, and `Recover`
- **HTTP Byte-Range `206 Partial Content`** — resumable file & firmware downloads via `c.SendFile()`
- **Opt-in IoT Protocol Suite (`github.com/Haslab-dev/KilatGo/iot`)** — zero-dependency embedded MQTT v3.1.1 broker + SSE bridge, CoAP over UDP server, RFC 8949 CBOR codec, Device Shadow store, and OTA firmware distribution

## Installation

```bash
go get github.com/Haslab-dev/KilatGo@v0.6.0
```

## Quick Start

```go
package main

import (
    "net/http"
    "time"
    kilat "github.com/Haslab-dev/KilatGo"
    "github.com/Haslab-dev/KilatGo/middleware"
)

func main() {
    app := kilat.New(kilat.Config{AppName: "KilatAPI", Immutable: true})
    app.Use(
        middleware.Recover(),
        middleware.TraceContext(),
        middleware.StructuredLogger(),
        middleware.Idempotency(),
        middleware.ConcurrencyLimiter(middleware.ConcurrencyLimiterConfig{MaxConcurrent: 128}),
        middleware.NewCircuitBreaker(5, 10*time.Second).Middleware(),
        middleware.Metrics(),
    )
    app.Swagger("KilatAPI", "0.6.0")

    app.GET("/", func(c *kilat.Ctx) error {
        return c.JSON(http.StatusOK, kilat.Map{"message": "Hello from KilatGo v0.6.0!"})
    })

    _ = app.Listen(":3000")
}
```

## IoT Protocol Suite (`github.com/Haslab-dev/KilatGo/iot`)

```go
package main

import (
    "log"
    kilat "github.com/Haslab-dev/KilatGo"
    "github.com/Haslab-dev/KilatGo/iot"
)

func main() {
    app := kilat.New()

    // Embedded MQTT v3.1.1 Broker + HTTP SSE Bridge
    broker := iot.NewBroker()
    broker.Handle("sensors/+/temp", func(msg iot.Message) {
        log.Printf("mqtt [%s]: %s", msg.Topic, msg.Payload)
    })
    app.GET("/events", broker.SSEHandler("sensors/#"))
    go func() { _ = broker.Listen(":1883") }()

    // CoAP over UDP + CBOR
    coap := iot.NewCoAP()
    coap.Get("/sensors/:id", func(c *iot.CoAPContext) {
        raw, _ := iot.MarshalCBOR(map[string]any{"id": c.Param("id"), "ok": true})
        _ = c.Reply(iot.CoAPContent, raw, iot.CoAPFormatCBOR)
    })
    go func() { _ = coap.Listen(":5683") }()

    // Device Shadow & OTA Firmware Routes (Byte-Range 206)
    shadows := iot.NewShadowStore(broker)
    _ = shadows.UpdateDesired("dev-1", map[string]any{"led": "on"})
    iot.RegisterOTARoutes(app, "/ota", "./firmware")

    _ = app.Listen(":3000")
}
```

## v0.4.0 Production, AI & Edge Security

- **Unified `Store` (`kilatgo.Store` / `NewMemoryStore`)** — thread-safe key-value storage with TTL expiration and atomic `Incr` for rate limiting, idempotency, and caching.
- **Background `jobs` (`github.com/Haslab-dev/KilatGo/jobs`)** — concurrent worker `Queue` (retries, backoff, DLQ), `Cron` scheduler (`Every` & 5-field cron `Schedule`), and HMAC-SHA256 `WebhookMiddleware` with replay-window protection.
- **AI `mcp` Server (`github.com/Haslab-dev/KilatGo/mcp`)** — zero-dependency Model Context Protocol server (`mcp.NewServer`) supporting Tools, Resources, Prompts, JSON-RPC 2.0 POST, and SSE transport via `srv.Mount(app, "/mcp")`.
- **MQTT-over-WebSocket & mTLS** — RFC 6455 MQTT WebSocket bridge via `broker.BridgeWebSocket(app, "/mqtt")` and mutual TLS server authentication via `app.ListenMTLS(addr, cert, key, clientCA)`.
- **CBOR-RPC (`iot.NewRPCServer`)** — compact RFC 8949 CBOR-encoded RPC dispatcher (`rpc.Register(method, fn)` and `rpc.Mount(app, "/rpc")`) for constrained edge devices.

## v0.5.0 Full-Stack Suite (KilatDB, OAuth2/RBAC, Storage, Rooms, Fuzzing)

- **KilatDB (`github.com/Haslab-dev/KilatGo/db`)** — zero-dependency `database/sql` toolkit with `QueryBuilder`, `Migrator` (versioned `_kilat_migrations` table), `Tx` transaction helper, and `SQLStore` (`kilatgo.Store` adapter).
- **Auth (`github.com/Haslab-dev/KilatGo/auth`)** — `OAuth2Config` with `GeneratePKCE()` (S256), `JWKSVerifier` for RS256/ES256 JWTs, `RequireRole` / `RequirePermission` RBAC middlewares, and `RefreshTokenManager` with rotation & reuse detection.
- **Object Storage (`github.com/Haslab-dev/KilatGo/storage`)** — unified `Storage` interface with `LocalStorage` (path-traversal safe) and `S3Storage` (pure-stdlib AWS SigV4 for S3/R2/MinIO).
- **Realtime Rooms (`github.com/Haslab-dev/KilatGo/rooms`)** — WebSocket `Hub` with room join/leave, targeted broadcast, and presence tracking.
- **IoT Protocol Fuzzing (`iot/fuzz_test.go`)** — native Go fuzz targets (`FuzzDecodeCBOR`, `FuzzUnmarshalCoAP`, `FuzzDecodeMQTT`, `FuzzWSFrame`) for edge parser hardening.

## v0.6.0 Laravel-Style Routing & KilatView

- **Fluent Route Builder & Named Routes** — `app.Get(...).Name("users.show")` with `app.URL(name, params)` reverse URL generation, optional params (`/posts/{slug?}`), and regex/built-in constraints (`WhereNumber`, `WhereAlpha`, `WhereUuid`, `WhereIn`, `Where`).
- **Signed URLs** — HMAC-SHA256 expiring links via `app.SignedURL(name, params, ttl, secret)` and verification via `kilatgo.SignedMiddleware(secret)`.
- **Resource & Subdomain Routing** — `app.Resource` / `app.APIResource` CRUD registration, `app.Domain("{tenant}.example.com", ...)` host routing, `MethodOverride()` (`_method` / `X-HTTP-Method-Override`), and `db.BindModel(kdb, "users", "id")` route-model binding.
- **KilatView (`github.com/Haslab-dev/KilatGo/view`)** — zero-dependency Blade-inspired HTML template engine (`view.New("./views")`, `Config{Views: engine}`, `c.Render(...)`) with `{{ }}` (HTML-escaped), `{!! !!}` (raw), `@if/@elseif/@else/@endif`, `@for/@endfor`, `@extends/@section/@yield/@include`, `route()`, `signed_route()`, and `csrf_field()`.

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
