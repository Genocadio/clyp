package routes_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestResolveIsRateLimited(t *testing.T) {
	server := newStack(t)

	// Unknown codes are throttled identically, so code enumeration is bounded
	// even when no share exists.
	for attempt := 1; attempt <= 5; attempt++ {
		status, _ := callJSON(t, server, http.MethodPost, "/v1/access/resolve", "", map[string]any{"code": "00000000"})
		if status != http.StatusNotFound {
			t.Fatalf("attempt %d status = %d, want %d", attempt, status, http.StatusNotFound)
		}
	}

	request, err := http.NewRequest(http.MethodPost, server.URL+"/v1/access/resolve", strings.NewReader(`{"code":"00000000"}`))
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	request.Header.Set("Content-Type", "application/json")

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("POST resolve: %v", err)
	}
	defer response.Body.Close()

	if response.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("throttled status = %d, want %d", response.StatusCode, http.StatusTooManyRequests)
	}
	if got := response.Header.Get("Retry-After"); got == "" {
		t.Error("Retry-After header is missing")
	}
	if got := response.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var payload map[string]any
	if err := json.NewDecoder(response.Body).Decode(&payload); err != nil {
		t.Fatalf("decode error body: %v", err)
	}
	errorBody, ok := payload["error"].(map[string]any)
	if !ok {
		t.Fatalf("body = %v, want an error object", payload)
	}
	if code, _ := errorBody["code"].(string); code != "rate_limited" {
		t.Errorf("error code = %q, want %q", code, "rate_limited")
	}
}
