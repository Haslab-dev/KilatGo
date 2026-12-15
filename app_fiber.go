package kilatgo

import (
	"context"
	"net/http"
	"net/http/httptest"
	"time"
)

// Add registers a route for multiple HTTP methods at once (Fiber v3 parity).
func (a *App) Add(methods []string, path string, handler Handler, middlewares ...Middleware) *App {
	for _, m := range methods {
		a.register(m, path, handler, middlewares...)
	}
	return a
}

// Route mounts a scoped Group inline with a callback (Fiber parity).
func (a *App) Route(prefix string, fn func(router *Group), middlewares ...Middleware) *App {
	g := a.Group(prefix, middlewares...)
	if fn != nil {
		fn(g)
	}
	return a
}

// HandlersCount returns the number of registered routes.
func (a *App) HandlersCount() uint32 {
	return uint32(len(a.routes))
}

// Stack returns registered routes grouped by method (Fiber parity).
func (a *App) Stack() map[string][]RouteInfo {
	stack := make(map[string][]RouteInfo)
	for _, r := range a.routes {
		stack[r.Method] = append(stack[r.Method], r)
	}
	return stack
}

// ShutdownWithTimeout gracefully shuts down the server within timeout d.
func (a *App) ShutdownWithTimeout(d time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	defer cancel()
	return a.Shutdown(ctx)
}

// Test executes an *http.Request directly against the App in memory without opening a socket (Fiber parity).
func (a *App) Test(req *http.Request, msTimeout ...int) (*http.Response, error) {
	timeout := 1000
	if len(msTimeout) > 0 {
		timeout = msTimeout[0]
	}
	if timeout > 0 {
		ctx, cancel := context.WithTimeout(req.Context(), time.Duration(timeout)*time.Millisecond)
		defer cancel()
		req = req.WithContext(ctx)
	}
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	return rec.Result(), nil
}
