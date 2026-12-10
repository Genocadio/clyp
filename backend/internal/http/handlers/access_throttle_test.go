package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/http/middleware"
)

type throttledClaimer struct {
	err    error
	client string
}

func (c *throttledClaimer) Claim(_ context.Context, _, _, client string) (accessservice.Grant, error) {
	c.client = client
	return accessservice.Grant{}, c.err
}

func TestClaimAccessMapsThrottledError(t *testing.T) {
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/access/claim", strings.NewReader(`{"code":"12345678"}`))
	request.Header.Set("Content-Type", "application/json")

	ClaimAccess(&throttledClaimer{err: &accessservice.ThrottledError{RetryAfter: 3 * time.Second}})(recorder, request)

	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusTooManyRequests)
	}
	if got := recorder.Header().Get("Retry-After"); got != "3" {
		t.Errorf("Retry-After = %q, want %q", got, "3")
	}
	if body := recorder.Body.String(); !strings.Contains(body, "rate_limited") {
		t.Errorf("body = %s, want a rate_limited error", body)
	}
}

func TestClaimAccessPassesClientAddress(t *testing.T) {
	claimer := &throttledClaimer{}
	throttle := middleware.NewThrottle(abuse.NewLimiter(nil), false)
	handler := throttle.PerIP("test", abuse.Policy{Limit: 5, Window: time.Minute})(ClaimAccess(claimer))

	request := httptest.NewRequest(http.MethodPost, "/v1/access/claim", strings.NewReader(`{"code":"12345678"}`))
	request.Header.Set("Content-Type", "application/json")
	request.RemoteAddr = "203.0.113.44:5555"
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)

	// The per-code budget is keyed by client, so the handler must forward the
	// address the throttling middleware resolved rather than an empty string.
	if claimer.client != "203.0.113.44" {
		t.Errorf("Claim client = %q, want %q", claimer.client, "203.0.113.44")
	}
}
