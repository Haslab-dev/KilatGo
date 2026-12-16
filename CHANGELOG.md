# Changelog — KilatGo

## [0.6.0] - 2026-12-16

### Added
- **Laravel-Style Web Routing (`routing_laravel.go`, `db/binding.go`)**:
  - Fluent `*Route` builder (`Get`..`Delete` / `RouteBuilder`): `.Name()`, `.WhereNumber()`, `.WhereAlpha()`, `.WhereUuid()`, `.WhereIn()`, `.Where()` (fast-path ASCII validation, `404` on mismatch).
  - Named URL & Signed URL generation: `App.URL(name, params)`, `App.SignedURL(name, params, ttl, secret...)`, and `SignedMiddleware(secret)` (`403` RFC 7807 on invalid/expired).
  - Boot-time optional parameter expansion (`:id?` / `{id?}`), `Resource` (7 routes) / `APIResource` (5 routes), `Domain(hostPattern, fn)`, `MethodOverride()` (`_method` / `X-HTTP-Method-Override`), `Redirect()`, `View()`, `Routes()` inspection, and `db.BindModel()`.
- **`KilatView` Templating Engine (`github.com/Haslab-dev/KilatGo/view`)**:
  - Pluggable `kilatgo.ViewEngine` interface + `c.Render(status, name, data)`.
  - Zero-dep Lexer/AST/Renderer supporting `{{ expr }}` (auto-XSS + `??` fallback), `{!! expr !!}`, `@if/@elseif/@else/@endif`, `@for/@empty/@endfor` (`loop.index`/`first`/`last`), `@extends/@section/@endsection/@yield/@include`, `{{-- --}}`, `route()`, `signed_route()`, `csrf_field()`, `method_field()`, path traversal guard, circular `@extends` detection, and dev reload.

## [0.5.0] - 2026-12-16

### Added
- **`KilatDB` (`github.com/Haslab-dev/KilatGo/db`)**: Micro-ORM & multi-dialect `QueryBuilder` (`SQLite`, `Postgres`, `MySQL`, cursor pagination, soft delete), `Tx` auto-rollback + `Savepoint`, shared `Migrator` (`_kilat_migrations`), persistent `SQLStore` (`kilatgo.Store`), and slow-query logger.
- **Auth & Identity (`github.com/Haslab-dev/KilatGo/auth`)**: `OAuth2Config` + `GeneratePKCE` (`Google`, `GitHub`, `Microsoft`, `Keycloak`), `JWKSVerifier` (RS256 + `Store` cache), RBAC (`RequireRole`, `RequirePermission`), and `RefreshTokenManager` with reuse detection.
- **Unified Object Storage (`github.com/Haslab-dev/KilatGo/storage`)**: `Storage` interface (`LocalStorage` + `S3Storage` with pure-Go AWS SigV4 signing & presigned URLs for S3/R2/MinIO).
- **WebSocket Rooms (`github.com/Haslab-dev/KilatGo/rooms`)**: `Hub` (`Join`, `Leave`, `Broadcast`, `Presence`, `WebSocketHandler`).
- **Security Fuzzing (`iot/fuzz_test.go`)**: Native Go `FuzzDecodeCBOR`, `FuzzUnmarshalCoAP`, `FuzzDecodeMQTT`, `FuzzWSFrame` + malformed packet hardening tests.

## [0.4.0] - 2026-12-16

### Added
- **Unified `Store` Interface**: `kilatgo.Store` (`Get`, `Set`, `Delete`, `Incr`) + `kilatgo.MemoryStore` with TTL expiration, wired into `RateLimitConfig`, `IdempotencyConfig`, and `CacheConfig`.
- **Background Jobs, Cron & Webhooks (`github.com/Haslab-dev/KilatGo/jobs`)**: `Queue` (worker pool, exponential backoff retry, DLQ, graceful shutdown), `Cron` (`Every` + 5-field `Schedule`), and HMAC-SHA256 `SignWebhook` / `VerifyWebhook` (anti-replay) / `WebhookMiddleware` / `DeliverWebhook`.
- **Model Context Protocol (`github.com/Haslab-dev/KilatGo/mcp`)**: `mcp.NewServer` (`Tool`, `Resource`, `Prompt`, `Mount`) serving JSON-RPC 2.0 `POST` + `GET` SSE.
- **IoT & Edge Security**: RFC 6455 MQTT over WebSockets (`Broker.WebSocketHandler`, `BridgeWebSocket`, `DialWebSocket`) + mTLS (`App.ListenMTLS`, `Broker.ListenTLS`, `iot.NewMTLSConfig`).
- **CBOR-RPC (`iot/rpc.go`)**: `RPCServer` & `RPCClient` over HTTP `POST application/cbor`.

## [0.3.0] - 2026-12-15

### Added
- **IoT Protocol Suite (`github.com/Haslab-dev/KilatGo/iot`)** — zero third-party dependencies:
  - **MQTT v3.1.1 Embedded Broker & Client**: Wire codec (`CONNECT`, `CONNACK`, `PUBLISH` QoS 0/1, `PUBACK`, `SUBSCRIBE`, `SUBACK`, `UNSUBSCRIBE`, `PINGREQ`, `DISCONNECT`), `+`/`#` topic wildcards, Retained Messages, Last Will & Testament (LWT), `OnAuth`, `Handle()` topic router, and `SSEHandler`/`BridgeHTTP` for live MQTT→SSE streaming.
  - **CoAP over UDP (RFC 7252)**: Packet codec + `CoAPServer` router (`Get`, `Post`, `Put`, `Delete` with `:param` matching and `Observe` notifications).
  - **CBOR Codec (RFC 8949)**: Pure Go `MarshalCBOR` / `UnmarshalCBOR`.
  - **IoT Gateway Helpers**: `ShadowStore` (desired/reported/delta with `$things/<id>/shadow/update/delta` MQTT sync) and `RegisterOTARoutes` (`/manifest.json` + Byte-Range `206` firmware downloads).

## [0.2.0] - 2026-12-15

### Added
- **Polyglot Observability**: `middleware.TraceContext()` (W3C `traceparent`/`tracestate`) and `middleware.StructuredLogger()` with automatic PII redaction (`RedactPII`).
- **Production Resilience**: `middleware.Idempotency()` (`Idempotency-Key` replay), `middleware.ConcurrencyLimiter()` (load shedding -> RFC 7807 `503` + `Retry-After`), and `middleware.NewCircuitBreaker()`.
- **Modern HTTP**: RFC 8594 `middleware.Deprecation()` (`Deprecation`, `Sunset`, `Link` successor-version) and RFC 9110 Byte-Range (`206 Partial Content` / `Accept-Ranges: bytes`) on `SendFile` & `Static`.

## [0.1.2] - 2026-12-15

### Added
- **`Config.Immutable` (Fiber Parity)**: Copies request path/query strings out of pooled scratch buffers when enabled for safe cross-goroutine storage.
- **RFC 7807 Problem Details**: `kilatgo.ProblemDetail`, `kilatgo.NewProblem()`, `c.Problem()` returning `application/problem+json` (also handled automatically by default `ErrorHandler`).
- **Zero-Dep HS256 JWT**: `middleware.JWT()`, `middleware.SignJWT()`, `middleware.VerifyJWT()` using Go stdlib `crypto/hmac` + `crypto/sha256`.
- **Prometheus Metrics**: `middleware.Metrics()` exposing `/metrics` in Prometheus text exposition format.
- **Built-in OpenAPI / Swagger**: `app.Swagger(title, version)` serving `/openapi.json` and `/docs`.

## [0.1.1] - 2026-12-15

### Fixed
- **Zero-Alloc `fasthttp_engine` Compatibility**: Fixed nil pointer dereference when `ctx.Request == nil` in `middleware.CORS()`, `middleware.Logger()`, `ctx.BodyParser()`, `ctx.OriginalURL()`, `ctx.Protocol()`, `ctx.Hostname()`, `ctx.IP()`, `ctx.Cookie()`, `ctx.SetCookie()`, `ctx.ClearCookie()`, `ctx.SendFile()`, `ctx.Download()`, `ctx.Redirect()`, and `app.Static()`.
- **Zero-Alloc Request Header Capture**: Always captures request headers into a pooled `hdrScratch` buffer in `fastMode` so `GetHeader`/`Cookie`/`BodyParser` work without global middlewares and without heap allocations.
- **Trie Backtracking Router**: Replaced greedy trie walk with backtracking recursive matching so sibling static/param/wildcard routes (e.g. `/:slug`, `/category/:name`, `/admin/*`) resolve accurately in all cases.

## [0.1.0] - 2026-12-15

### Added
- **Zero-Allocation Native HTTP/1.1 Engine** (`fasthttp_engine.go`): Direct TCP keep-alive loop with pooled contexts, pooled `bufio.Reader`, pooled `json.Encoder`, 1-second atomic `Date` header cache, and zero-alloc `unsafe.String` URL scratch buffer — reaching **139.9K req/s** with zero third-party dependencies.
- **Full Go Fiber v3 Parity**:
  - Unified `c.Bind().All / JSON / XML / Form / Query / URI / Params / Header / Cookie / Body`
  - Extended `Ctx` helpers (`Context`, `BaseURL`, `IPs`, `Secure`, `XHR`, `Subdomains`, `AllParams`, `Queries`, `FormValue`, `MultipartForm`, `Accepts*`, `Format`, `SendStreamWriter`, `Download`, `SendFile`)
  - Extended `App` helpers (`Add`, `Route`, `Group`, `Static`, `Test`, `Stack`, `HandlersCount`, `ShutdownWithTimeout`, `ListenStdlib`, `kilatgo.Map`, `kilatgo.NewError`)
- **Production Middlewares** (`middleware/`): `Recover`, `RequestID`, `CORS`, `Logger`, `LoggerWithConfig`, `RateLimit`, `Timeout`, `Compress`, `BasicAuth`, `KeyAuth`, `Helmet`, `CSRF`, `ETag`, `Cache`, `Healthcheck`, `Favicon`, and `net/http` `Adaptor`.
- **Documentation Site**: GitHub Pages landing page, installation guide, API reference, tutorial, and examples.
