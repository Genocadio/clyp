package middleware

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/metrics"
)

func TestRequestMetricsUsesMatchedRouteAndStatus(t *testing.T) {
	registry := metrics.New()
	router := chi.NewRouter()
	router.Use(RequestMetrics(registry))
	router.Get("/v1/shares/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	})

	router.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/shares/shr_private-id", nil))

	var output bytes.Buffer
	if err := registry.Render(&output); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if !strings.Contains(output.String(), `clyp_http_requests_total{method="GET",route="/v1/shares/{id}",status="404"} 1`) {
		t.Errorf("metrics did not record the matched route and status:\n%s", output.String())
	}
	if strings.Contains(output.String(), "shr_private-id") {
		t.Errorf("metrics exposed a raw path parameter:\n%s", output.String())
	}
}

func TestRequestMetricsUsesDeclaredRouteOnPlainMux(t *testing.T) {
	registry := metrics.New()
	mux := http.NewServeMux()
	mux.Handle("/metrics", Route("/metrics", registry.Handler()))
	mux.Handle("/healthz", Route("/healthz", http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})))

	handler := RequestMetrics(registry)(mux)
	for _, path := range []string{"/healthz", "/healthz", "/nope/secret-id"} {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, path, nil))
	}

	var output bytes.Buffer
	if err := registry.Render(&output); err != nil {
		t.Fatalf("Render() error = %v", err)
	}
	if !strings.Contains(output.String(), `route="/healthz",status="200"} 2`) {
		t.Errorf("metrics did not record the declared route:\n%s", output.String())
	}
	if !strings.Contains(output.String(), `route="unmatched",status="404"} 1`) {
		t.Errorf("unmatched request was not labelled as unmatched:\n%s", output.String())
	}
	if strings.Contains(output.String(), "secret-id") {
		t.Errorf("metrics exposed a raw path:\n%s", output.String())
	}
}
