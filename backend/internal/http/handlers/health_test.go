package handlers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestHealthIsLivenessAndReadyChecksDependencies(t *testing.T) {
	liveness := httptest.NewRecorder()
	Health()(liveness, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	if liveness.Code != http.StatusOK {
		t.Fatalf("liveness status = %d, want %d", liveness.Code, http.StatusOK)
	}

	storageChecked := false
	readiness := httptest.NewRecorder()
	Ready(slog.New(slog.NewTextHandler(io.Discard, nil)), 0,
		Check{Name: "database", Probe: func(context.Context) error { return errors.New("connection detail") }},
		Check{Name: "storage", Probe: func(context.Context) error {
			storageChecked = true
			return nil
		}},
	)(readiness, httptest.NewRequest(http.MethodGet, "/readyz", nil))

	if readiness.Code != http.StatusServiceUnavailable {
		t.Fatalf("readiness status = %d, want %d", readiness.Code, http.StatusServiceUnavailable)
	}
	if !storageChecked {
		t.Fatal("readiness did not run the storage check after database failure")
	}
	body := readiness.Body.String()
	for _, want := range []string{`"status":"unavailable"`, `"database":"unavailable"`, `"storage":"ok"`} {
		if !strings.Contains(body, want) {
			t.Errorf("readiness body %q does not contain %q", body, want)
		}
	}
	if strings.Contains(body, "connection detail") {
		t.Errorf("readiness response exposed probe error: %q", body)
	}
}
