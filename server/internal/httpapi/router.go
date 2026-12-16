// Package httpapi wires the HTTP router: plain routes and the Connect RPC handlers.
package httpapi

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/shreyaspachpor/syncvault/server/internal/metrics"
)

// Check reports whether one dependency is reachable.
type Check func(context.Context) error

// NewRouter returns the server's root handler. rpcs maps a path prefix (a Connect service, or /s/ for public links) to its handler.
func NewRouter(log *slog.Logger, checks map[string]Check, rpcs map[string]http.Handler) http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.RequestID, withLogFields, middleware.Recoverer, requestLogger(log))
	// Prometheus scrape target; internal network only (the production proxy must not route it, CP10).
	r.Method(http.MethodGet, "/metrics", metrics.Handler())
	r.Get("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})
	r.Get("/readyz", func(w http.ResponseWriter, req *http.Request) {
		ctx, cancel := context.WithTimeout(req.Context(), 3*time.Second)
		defer cancel()
		res := make(map[string]string, len(checks))
		var mu sync.Mutex
		var wg sync.WaitGroup
		for name, check := range checks {
			wg.Go(func() {
				status := "ok"
				if err := check(ctx); err != nil {
					status = "fail"
					log.WarnContext(ctx, "readiness check failed", "check", name, "err", err)
				}
				mu.Lock()
				res[name] = status
				mu.Unlock()
			})
		}
		wg.Wait()
		code := http.StatusOK
		for _, s := range res {
			if s != "ok" {
				code = http.StatusServiceUnavailable
			}
		}
		writeJSON(w, code, res)
	})
	for path, h := range rpcs {
		r.Handle(path+"*", h)
	}
	return r
}

// requestLogger logs the route pattern, never the raw path: public-link tokens live in paths.
func requestLogger(log *slog.Logger) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)
			route := chi.RouteContext(r.Context()).RoutePattern()
			if route == "" {
				route = "unmatched"
			}
			log.InfoContext(r.Context(), "http request", "method", r.Method, "route", route,
				"status", ww.Status(), "duration_ms", time.Since(start).Milliseconds())
		})
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}
