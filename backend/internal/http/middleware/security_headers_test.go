package middleware

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSecurityHeaders(t *testing.T) {
	handler := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/", nil))

	for name, want := range map[string]string{
		"X-Content-Type-Options": "nosniff",
		"X-Frame-Options":        "SAMEORIGIN",
		"Referrer-Policy":        "no-referrer",
		"Permissions-Policy":     "camera=(self), microphone=(), geolocation=()",
	} {
		if got := response.Header().Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}

	csp := response.Header().Get("Content-Security-Policy")
	for _, token := range []string{"default-src 'self'", "object-src 'none'", "frame-ancestors 'self'", "worker-src 'self'"} {
		if !strings.Contains(csp, token) {
			t.Errorf("Content-Security-Policy %q missing %q", csp, token)
		}
	}

	if hsts := response.Header().Get("Strict-Transport-Security"); hsts != "" {
		t.Errorf("expected no HSTS on plain HTTP request, got %q", hsts)
	}
}

func TestSecurityHeadersHSTSBehindHTTPSProxy(t *testing.T) {
	handler := SecurityHeaders(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("X-Forwarded-Proto", "https")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, req)

	want := "max-age=31536000; includeSubDomains"
	if got := response.Header().Get("Strict-Transport-Security"); got != want {
		t.Errorf("Strict-Transport-Security = %q, want %q", got, want)
	}
}
