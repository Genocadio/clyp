package routes_test

import (
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/http/routes"
)

func TestCreateShareRouteHonorsPerIPThrottle(t *testing.T) {
	throttle := middleware.NewThrottle(abuse.NewLimiter(nil), false)
	handler := routes.New(routes.Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		CreateShare: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusCreated)
		},
		CreateShareThrottle: throttle.PerIP("shares.create", abuse.Policy{Limit: 2, Window: time.Minute}),
	})

	for i := 0; i < 2; i++ {
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/v1/shares", nil)
		req.RemoteAddr = "203.0.113.10:5000"
		handler.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("attempt %d: status = %d, want 201", i+1, rec.Code)
		}
	}

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/v1/shares", nil)
	req.RemoteAddr = "203.0.113.10:5001"
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("attempt 3: status = %d, want 429", rec.Code)
	}
}
