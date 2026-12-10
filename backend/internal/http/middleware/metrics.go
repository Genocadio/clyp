package middleware

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"clyp.app/backend/internal/metrics"
)

// routeLabelKey carries a *string that a routed handler writes its pattern
// into. A matched pattern is only known after routing, and context values do
// not travel back up from the handler, so the recorder hands down a pointer.
type routeLabelKey struct{}

// Route labels requests served by a mux that cannot report its matched pattern,
// such as the worker's net/http ServeMux. pattern must be the registered route,
// never a request path, so the metric label set stays bounded.
func Route(pattern string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if label, ok := r.Context().Value(routeLabelKey{}).(*string); ok {
			*label = pattern
		}
		next.ServeHTTP(w, r)
	})
}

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

			explicit := ""
			ctx := context.WithValue(r.Context(), routeLabelKey{}, &explicit)
			next.ServeHTTP(ww, r.WithContext(ctx))

			route := "unmatched"
			switch {
			case explicit != "":
				route = explicit
			default:
				if rctx := chi.RouteContext(r.Context()); rctx != nil {
					if pattern := rctx.RoutePattern(); pattern != "" {
						route = pattern
					}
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
