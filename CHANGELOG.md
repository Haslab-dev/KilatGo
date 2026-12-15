# Changelog — KilatGo

## [0.1.0] - 2026-12-15

### Added
- **Zero-Allocation Native HTTP/1.1 Engine** (`fasthttp_engine.go`): Direct TCP keep-alive loop with pooled contexts, pooled `bufio.Reader`, pooled `json.Encoder`, 1-second atomic `Date` header cache, and zero-alloc `unsafe.String` URL scratch buffer — reaching **139.9K req/s** with zero third-party dependencies.
- **Full Go Fiber v3 Parity**:
  - Unified `c.Bind().All / JSON / XML / Form / Query / URI / Params / Header / Cookie / Body`
  - Extended `Ctx` helpers (`Context`, `BaseURL`, `IPs`, `Secure`, `XHR`, `Subdomains`, `AllParams`, `Queries`, `FormValue`, `MultipartForm`, `Accepts*`, `Format`, `SendStreamWriter`, `Download`, `SendFile`)
  - Extended `App` helpers (`Add`, `Route`, `Group`, `Static`, `Test`, `Stack`, `HandlersCount`, `ShutdownWithTimeout`, `ListenStdlib`, `kilatgo.Map`, `kilatgo.NewError`)
- **Production Middlewares** (`middleware/`): `Recover`, `RequestID`, `CORS`, `Logger`, `LoggerWithConfig`, `RateLimit`, `Timeout`, `Compress`, `BasicAuth`, `KeyAuth`, `Helmet`, `CSRF`, `ETag`, `Cache`, `Healthcheck`, `Favicon`, and `net/http` `Adaptor`.
- **Documentation Site**: GitHub Pages landing page, installation guide, API reference, tutorial, and examples.
