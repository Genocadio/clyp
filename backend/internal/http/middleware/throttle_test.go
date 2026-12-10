package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
)

func TestPerIPThrottleLimitsByClient(t *testing.T) {
	throttle := NewThrottle(abuse.NewLimiter(nil), false)
	handler := throttle.PerIP("test", abuse.Policy{Limit: 2, Window: time.Minute})(http.HandlerFunc(
		func(w http.ResponseWriter, r *http.Request) {
			if ClientIPFromContext(r.Context()) == "" {
				t.Error("client address missing from the request context")
			}
			w.WriteHeader(http.StatusNoContent)
		},
	))

	call := func(remoteAddr string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/access/resolve", nil)
		request.RemoteAddr = remoteAddr
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	for attempt := 1; attempt <= 2; attempt++ {
		if recorder := call("203.0.113.7:5555"); recorder.Code != http.StatusNoContent {
			t.Fatalf("attempt %d status = %d, want %d", attempt, recorder.Code, http.StatusNoContent)
		}
	}

	blocked := call("203.0.113.7:5555")
	if blocked.Code != http.StatusTooManyRequests {
		t.Fatalf("throttled status = %d, want %d", blocked.Code, http.StatusTooManyRequests)
	}
	if blocked.Header().Get("Retry-After") == "" {
		t.Error("Retry-After header is missing")
	}
	if got := blocked.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	// Another client address keeps its own budget.
	if other := call("198.51.100.9:5555"); other.Code != http.StatusNoContent {
		t.Errorf("other client status = %d, want %d", other.Code, http.StatusNoContent)
	}
}

func TestClientIPHonorsForwardedHeadersOnlyWhenTrusted(t *testing.T) {
	direct := NewThrottle(abuse.NewLimiter(nil), false)
	trusted := NewThrottle(abuse.NewLimiter(nil), true)

	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.RemoteAddr = "203.0.113.9:5555"
	request.Header.Set("X-Forwarded-For", "198.51.100.7, 192.0.2.4")

	if got := direct.clientIP(request); got != "203.0.113.9" {
		t.Errorf("untrusted clientIP = %q, want the connection address", got)
	}
	if got := trusted.clientIP(request); got != "192.0.2.4" {
		t.Errorf("trusted clientIP = %q, want the proxy-appended address", got)
	}

	request.Header.Del("X-Forwarded-For")
	request.Header.Set("X-Real-IP", "192.0.2.9")
	if got := trusted.clientIP(request); got != "192.0.2.9" {
		t.Errorf("X-Real-IP clientIP = %q, want 192.0.2.9", got)
	}
}
