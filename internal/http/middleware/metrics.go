package middleware

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"clyp.app/backend/internal/metrics"
)

// RequestMetrics records request counts, in-flight requests, and response
// durations. Requests are labelled by the matched route pattern rather than the
// raw path so untrusted URLs cannot grow the label set without bound.
func RequestMetrics(registry *metrics.Registry) func(http.Handler) http.Handler {
	if registry == nil {
		return func(next http.Handler) http.Handler { return next }
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			registry.RequestStarted()
			defer registry.RequestFinished()

			start := time.Now()
			ww := chimw.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r)

			route := "unmatched"
			if rctx := chi.RouteContext(r.Context()); rctx != nil {
				if pattern := rctx.RoutePattern(); pattern != "" {
					route = pattern
				}
			}

			status := ww.Status()
			if status == 0 {
				status = http.StatusOK
			}
			registry.ObserveRequest(r.Method, route, status, time.Since(start))
		})
	}
}
