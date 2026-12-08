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
