package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

type fakeCreateShare struct {
	result shares.CreateResult
	err    error
	got    shares.CreateInput
}

func (f *fakeCreateShare) Create(_ context.Context, input shares.CreateInput) (shares.CreateResult, error) {
	f.got = input
	return f.result, f.err
}

func TestCreateShareHandler(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service := &fakeCreateShare{
		result: shares.CreateResult{
			Share: sessions.Share{
				ID:             "shr_test",
				Status:         sessions.StatusCreated,
				CreatedAt:      now,
				UploadDeadline: now.Add(time.Hour),
			},
			ManagementToken:          "clyp_token",
			ManagementTokenExpiresAt: now.Add(25 * time.Hour),
			RecoveryHash:             strings.Repeat("a", 64),
		},
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/shares", strings.NewReader(`{"lifetime_seconds":7200}`))
	CreateShare(service)(recorder, request)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}
	if service.got.Lifetime != 2*time.Hour {
		t.Errorf("service lifetime = %v, want 2h", service.got.Lifetime)
	}

	var response createShareResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	if response.Share.ID != "shr_test" {
		t.Errorf("share id = %q, want shr_test", response.Share.ID)
	}
	if response.Share.Status != string(sessions.StatusCreated) {
		t.Errorf("share status = %q, want CREATED", response.Share.Status)
	}
	if response.ManagementToken != "clyp_token" {
		t.Errorf("management token = %q, want clyp_token", response.ManagementToken)
	}
	if !response.ManagementTokenExpiresAt.Equal(now.Add(25 * time.Hour)) {
		t.Errorf("management token expiry = %s, want %s", response.ManagementTokenExpiresAt, now.Add(25*time.Hour))
	}
	if response.RecoveryHash != strings.Repeat("a", 64) {
		t.Errorf("recovery hash = %q", response.RecoveryHash)
	}
	if got := recorder.Header().Get("Content-Type"); !strings.HasPrefix(got, "application/json") {
		t.Errorf("content type = %q, want application/json", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control = %q, want no-store", got)
	}
}

func TestCreateShareHandlerEmptyBody(t *testing.T) {
	service := &fakeCreateShare{result: shares.CreateResult{Share: sessions.Share{ID: "shr_test"}}}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, "/v1/shares", http.NoBody)
	CreateShare(service)(recorder, request)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}
	if service.got.Lifetime != 0 {
		t.Errorf("service lifetime = %v, want 0 (default)", service.got.Lifetime)
	}
}

func TestCreateShareHandlerRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: `{`},
		{name: "unknown field", body: `{"nope":true}`},
		{name: "zero lifetime", body: `{"lifetime_seconds":0}`},
		{name: "negative lifetime", body: `{"lifetime_seconds":-1}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeCreateShare{}
			recorder := httptest.NewRecorder()
			request := httptest.NewRequest(http.MethodPost, "/v1/shares", strings.NewReader(tt.body))
			CreateShare(service)(recorder, request)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
		})
	}
}

func TestCreateShareHandlerMapsServiceErrors(t *testing.T) {
	t.Run("invalid lifetime", func(t *testing.T) {
		service := &fakeCreateShare{err: shares.ErrInvalidLifetime}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/shares", http.NoBody)
		CreateShare(service)(recorder, request)

		if recorder.Code != http.StatusBadRequest {
			t.Errorf("status = %d, want %d", recorder.Code, http.StatusBadRequest)
		}
	})

	t.Run("internal error", func(t *testing.T) {
		service := &fakeCreateShare{err: errors.New("db down")}
		recorder := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodPost, "/v1/shares", http.NoBody)
		CreateShare(service)(recorder, request)

		if recorder.Code != http.StatusInternalServerError {
			t.Errorf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
		}
		if strings.Contains(recorder.Body.String(), "db down") {
			t.Errorf("response leaked internal error: %s", recorder.Body.String())
		}
	})
}
