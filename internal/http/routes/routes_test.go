package routes

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/http/handlers"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/metrics"
)

func TestShareMetadataRoutesRequireExpectedPermissions(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		target     string
		permission capabilities.Permission
	}{
		{name: "get share", method: http.MethodGet, target: "/v1/shares/shr_test", permission: capabilities.PermissionView},
		{name: "list items", method: http.MethodGet, target: "/v1/shares/shr_test/items", permission: capabilities.PermissionView},
		{name: "patch share", method: http.MethodPatch, target: "/v1/shares/shr_test", permission: capabilities.PermissionEdit},
		{name: "delete share", method: http.MethodDelete, target: "/v1/shares/shr_test", permission: capabilities.PermissionDelete},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPermission capabilities.Permission
			called := false

			auth := func(permission capabilities.Permission) func(http.Handler) http.Handler {
				return func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						gotPermission = permission
						next.ServeHTTP(w, r)
					})
				}
			}

			handler := func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}

			router := New(Deps{
				Logger:         slog.New(slog.NewTextHandler(io.Discard, nil)),
				ManagementAuth: auth,
				GetShare:       handler,
				UpdateShare:    handler,
				DeleteShare:    handler,
				ListShareItems: handler,
			})

			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.target, http.NoBody))

			if !called {
				t.Fatalf("%s %s did not reach the handler", tt.method, tt.target)
			}
			if gotPermission != tt.permission {
				t.Errorf("permission = %q, want %q", gotPermission, tt.permission)
			}
		})
	}
}

func TestOperationalEndpointsAreMountedAndInstrumented(t *testing.T) {
	registry := metrics.New()
	router := New(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Health: handlers.Health(),
		Ready: handlers.Ready(nil, 0,
			handlers.Check{Name: "database", Probe: func(context.Context) error { return nil }},
			handlers.Check{Name: "storage", Probe: func(context.Context) error { return nil }},
		),
		Metrics:    registry.Handler().ServeHTTP,
		Instrument: middleware.RequestMetrics(registry),
		CreateShare: func(http.ResponseWriter, *http.Request) {
			panic("test handler panic")
		},
	})

	for _, path := range []string{"/healthz", "/readyz"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", path, response.Code, http.StatusOK)
		}
	}

	panicResponse := httptest.NewRecorder()
	router.ServeHTTP(panicResponse, httptest.NewRequest(http.MethodPost, "/v1/shares", nil))
	if panicResponse.Code != http.StatusInternalServerError {
		t.Fatalf("panicking handler status = %d, want %d", panicResponse.Code, http.StatusInternalServerError)
	}

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, want := range []string{`route="/healthz"`, `route="/readyz"`, `route="/v1/shares",status="500"`} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("/metrics output does not contain %q:\n%s", want, response.Body.String())
		}
	}
}
