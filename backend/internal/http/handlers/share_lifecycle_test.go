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

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

type fakeShareLifecycle struct {
	share sessions.Share
	items []sessions.Item
	err   error

	gotID         string
	gotAdditional time.Duration
	gotLifetime   *time.Duration
	gotDelete     bool
	gotListItems  bool
}

func (f *fakeShareLifecycle) Get(_ context.Context, id string) (sessions.Share, error) {
	f.gotID = id
	return f.share, f.err
}

func (f *fakeShareLifecycle) Close(_ context.Context, id string) (sessions.Share, error) {
	f.gotID = id
	return f.share, f.err
}

func (f *fakeShareLifecycle) Revoke(_ context.Context, id string) (sessions.Share, error) {
	f.gotID = id
	return f.share, f.err
}

func (f *fakeShareLifecycle) Extend(_ context.Context, id string, additional time.Duration) (sessions.Share, error) {
	f.gotID = id
	f.gotAdditional = additional
	return f.share, f.err
}

func (f *fakeShareLifecycle) Update(_ context.Context, id string, input shares.UpdateInput) (sessions.Share, error) {
	f.gotID = id
	f.gotLifetime = input.Lifetime
	return f.share, f.err
}

func (f *fakeShareLifecycle) Delete(_ context.Context, id string) (sessions.Share, error) {
	f.gotID = id
	f.gotDelete = true
	return f.share, f.err
}

func (f *fakeShareLifecycle) ListItems(_ context.Context, id string) ([]sessions.Item, error) {
	f.gotID = id
	f.gotListItems = true
	return f.items, f.err
}

func shareRequest(method, target, body string) *http.Request {
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	routeContext := chi.NewRouteContext()
	routeContext.URLParams.Add("id", "shr_test")
	return request.WithContext(context.WithValue(request.Context(), chi.RouteCtxKey, routeContext))
}

func decodeShare(t *testing.T, recorder *httptest.ResponseRecorder) shareResponse {
	t.Helper()

	var response shareEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	return response.Share
}

func testShare() sessions.Share {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	expires := now.Add(2 * time.Hour)
	maxExpires := now.Add(24 * time.Hour)
	return sessions.Share{
		ID:             "shr_test",
		Status:         sessions.StatusActive,
		Version:        3,
		CreatedAt:      now,
		UpdatedAt:      now,
		UploadDeadline: now.Add(time.Hour),
		ActivatedAt:    &now,
		ExpiresAt:      &expires,
		MaxExpiresAt:   &maxExpires,
	}
}

func TestGetShareHandler(t *testing.T) {
	service := &fakeShareLifecycle{share: testShare()}
	recorder := httptest.NewRecorder()
	GetShare(service)(recorder, shareRequest(http.MethodGet, "/v1/shares/shr_test", ""))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if service.gotID != "shr_test" {
		t.Errorf("service id = %q, want shr_test", service.gotID)
	}
	share := decodeShare(t, recorder)
	if share.ID != "shr_test" {
		t.Errorf("share id = %q, want shr_test", share.ID)
	}
	if share.Status != string(sessions.StatusActive) {
		t.Errorf("share status = %q, want ACTIVE", share.Status)
	}
	if share.ExpiresAt == nil {
		t.Error("share expires_at is nil")
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control = %q, want no-store", got)
	}
}

func TestCloseShareHandler(t *testing.T) {
	share := testShare()
	share.Status = sessions.StatusClosed
	service := &fakeShareLifecycle{share: share}

	recorder := httptest.NewRecorder()
	CloseShare(service)(recorder, shareRequest(http.MethodPost, "/v1/shares/shr_test/close", ""))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if got := decodeShare(t, recorder); got.Status != string(sessions.StatusClosed) {
		t.Errorf("share status = %q, want CLOSED", got.Status)
	}
}

func TestRevokeShareHandler(t *testing.T) {
	share := testShare()
	share.Status = sessions.StatusRevoked
	service := &fakeShareLifecycle{share: share}

	recorder := httptest.NewRecorder()
	RevokeShare(service)(recorder, shareRequest(http.MethodPost, "/v1/shares/shr_test/revoke", ""))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if got := decodeShare(t, recorder); got.Status != string(sessions.StatusRevoked) {
		t.Errorf("share status = %q, want REVOKED", got.Status)
	}
}

func TestExtendShareHandler(t *testing.T) {
	share := testShare()
	service := &fakeShareLifecycle{share: share}

	recorder := httptest.NewRecorder()
	request := shareRequest(http.MethodPost, "/v1/shares/shr_test/extend", `{"additional_seconds":1800}`)
	ExtendShare(service)(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if service.gotAdditional != 30*time.Minute {
		t.Errorf("service additional = %v, want 30m", service.gotAdditional)
	}
}

func TestExtendShareHandlerRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: `{`},
		{name: "unknown field", body: `{"seconds":60}`},
		{name: "missing seconds", body: `{}`},
		{name: "zero seconds", body: `{"additional_seconds":0}`},
		{name: "negative seconds", body: `{"additional_seconds":-1}`},
		{name: "overflow seconds", body: `{"additional_seconds":9223372036854775807}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeShareLifecycle{share: testShare()}
			recorder := httptest.NewRecorder()
			request := shareRequest(http.MethodPost, "/v1/shares/shr_test/extend", tt.body)
			ExtendShare(service)(recorder, request)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
			if service.gotAdditional != 0 {
				t.Errorf("service was called with %v despite invalid input", service.gotAdditional)
			}
		})
	}
}

func TestUpdateShareHandler(t *testing.T) {
	share := testShare()
	share.Status = sessions.StatusCreated
	service := &fakeShareLifecycle{share: share}

	recorder := httptest.NewRecorder()
	request := shareRequest(http.MethodPatch, "/v1/shares/shr_test", `{"lifetime_seconds":1800}`)
	UpdateShare(service)(recorder, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if service.gotLifetime == nil || *service.gotLifetime != 30*time.Minute {
		t.Errorf("service lifetime = %v, want 30m", service.gotLifetime)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control = %q, want no-store", got)
	}
}

func TestUpdateShareHandlerRejectsBadInput(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: `{`},
		{name: "unknown field", body: `{"seconds":60}`},
		{name: "missing lifetime", body: `{}`},
		{name: "zero lifetime", body: `{"lifetime_seconds":0}`},
		{name: "negative lifetime", body: `{"lifetime_seconds":-1}`},
		{name: "overflow lifetime", body: `{"lifetime_seconds":9223372036854775807}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeShareLifecycle{share: testShare()}
			recorder := httptest.NewRecorder()
			request := shareRequest(http.MethodPatch, "/v1/shares/shr_test", tt.body)
			UpdateShare(service)(recorder, request)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
			if service.gotLifetime != nil {
				t.Errorf("service was called with %v despite invalid input", *service.gotLifetime)
			}
		})
	}
}

func TestDeleteShareHandler(t *testing.T) {
	share := testShare()
	share.Status = sessions.StatusDeleted
	service := &fakeShareLifecycle{share: share}

	recorder := httptest.NewRecorder()
	DeleteShare(service)(recorder, shareRequest(http.MethodDelete, "/v1/shares/shr_test", ""))

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
	if !service.gotDelete {
		t.Error("service Delete() was not called")
	}
	if recorder.Body.Len() != 0 {
		t.Errorf("body = %q, want empty", recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control = %q, want no-store", got)
	}
}

func TestListShareItemsHandler(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service := &fakeShareLifecycle{
		share: testShare(),
		items: []sessions.Item{
			{ID: "itm_one", ShareID: "shr_test", Kind: sessions.ItemKindText, Name: "note.txt", ContentType: "text/plain", Size: 5, CreatedAt: now},
		},
	}

	recorder := httptest.NewRecorder()
	ListShareItems(service)(recorder, shareRequest(http.MethodGet, "/v1/shares/shr_test/items", ""))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if !service.gotListItems {
		t.Error("service ListItems() was not called")
	}

	var response itemsEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	if len(response.Items) != 1 || response.Items[0].ID != "itm_one" {
		t.Errorf("items = %+v, want one item", response.Items)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("cache control = %q, want no-store", got)
	}
}

func TestListShareItemsHandlerReturnsEmptyList(t *testing.T) {
	service := &fakeShareLifecycle{share: testShare()}

	recorder := httptest.NewRecorder()
	ListShareItems(service)(recorder, shareRequest(http.MethodGet, "/v1/shares/shr_test/items", ""))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if got := strings.TrimSpace(recorder.Body.String()); got != `{"items":[]}` {
		t.Errorf("body = %s, want empty items array", got)
	}
}

func TestShareLifecycleErrorMapping(t *testing.T) {
	tests := []struct {
		name   string
		err    error
		status int
	}{
		{name: "not found", err: sessions.ErrNotFound, status: http.StatusNotFound},
		{name: "conflict", err: sessions.ErrConflict, status: http.StatusConflict},
		{name: "invalid transition", err: sessions.ErrInvalidTransition, status: http.StatusConflict},
		{name: "content unavailable", err: shares.ErrContentUnavailable, status: http.StatusGone},
		{name: "invalid share", err: sessions.ErrInvalidShare, status: http.StatusBadRequest},
		{name: "invalid lifetime", err: shares.ErrInvalidLifetime, status: http.StatusBadRequest},
		{name: "invalid extension", err: shares.ErrInvalidExtension, status: http.StatusBadRequest},
		{name: "internal", err: errors.New("db down"), status: http.StatusInternalServerError},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			service := &fakeShareLifecycle{err: tt.err}
			recorder := httptest.NewRecorder()
			GetShare(service)(recorder, shareRequest(http.MethodGet, "/v1/shares/shr_test", ""))

			if recorder.Code != tt.status {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, tt.status, recorder.Body.String())
			}
			if tt.status == http.StatusInternalServerError && strings.Contains(recorder.Body.String(), "db down") {
				t.Errorf("response leaked internal error: %s", recorder.Body.String())
			}
		})
	}
}
