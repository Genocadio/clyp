package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

type fakeManagementAuth struct {
	share      sessions.Share
	capability capabilities.Capability
	err        error
	gotToken   string
}

func (f *fakeManagementAuth) Authenticate(_ context.Context, token string) (sessions.Share, capabilities.Capability, error) {
	f.gotToken = token
	return f.share, f.capability, f.err
}

func managementRequest(auth *fakeManagementAuth, permission capabilities.Permission, target, token string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.With(RequireManagement(auth, permission)).Get("/shares/{id}", func(w http.ResponseWriter, r *http.Request) {
		management, ok := ManagementFromContext(r.Context())
		if !ok {
			http.Error(w, "missing management context", http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Share-ID", management.Share.ID)
		w.Header().Set("X-Capability-ID", management.Capability.ID)
		w.WriteHeader(http.StatusOK)
	})

	request := httptest.NewRequest(http.MethodGet, target, http.NoBody)
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	recorder := httptest.NewRecorder()
	router.ServeHTTP(recorder, request)
	return recorder
}

func validManagement() (*fakeManagementAuth, sessions.Share) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)

	share := sessions.Share{
		ID:             "shr_test",
		Status:         sessions.StatusActive,
		Version:        2,
		CreatedAt:      now,
		UpdatedAt:      now,
		UploadDeadline: now.Add(time.Minute),
		ActivatedAt:    &now,
		ExpiresAt:      &expires,
		MaxExpiresAt:   &expires,
	}
	capability := capabilities.Capability{
		ID:          "cap_test",
		ShareID:     share.ID,
		Kind:        capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionView, capabilities.PermissionClose},
		CreatedAt:   now,
		ExpiresAt:   expires,
	}
	return &fakeManagementAuth{share: share, capability: capability}, share
}

func TestRequireManagementSuccess(t *testing.T) {
	auth, _ := validManagement()

	recorder := managementRequest(auth, capabilities.PermissionView, "/shares/shr_test", "clyp_token")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if auth.gotToken != "clyp_token" {
		t.Errorf("authenticator token = %q, want clyp_token", auth.gotToken)
	}
	if got := recorder.Header().Get("X-Share-ID"); got != "shr_test" {
		t.Errorf("context share id = %q, want shr_test", got)
	}
	if got := recorder.Header().Get("X-Capability-ID"); got != "cap_test" {
		t.Errorf("context capability id = %q, want cap_test", got)
	}
}

func TestRequireManagementRejectsMissingToken(t *testing.T) {
	auth, _ := validManagement()

	recorder := managementRequest(auth, capabilities.PermissionView, "/shares/shr_test", "")

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
	if got := recorder.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
	if auth.gotToken != "" {
		t.Errorf("authenticator was called with %q despite missing token", auth.gotToken)
	}
}

func TestRequireManagementRejectsInvalidToken(t *testing.T) {
	auth, _ := validManagement()
	auth.err = shares.ErrUnauthenticated

	recorder := managementRequest(auth, capabilities.PermissionView, "/shares/shr_test", "clyp_unknown")

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
	if !strings.Contains(recorder.Body.String(), "unauthenticated") {
		t.Errorf("body = %s, want unauthenticated error code", recorder.Body.String())
	}
}

func TestRequireManagementRejectsInsufficientScope(t *testing.T) {
	auth, _ := validManagement()

	recorder := managementRequest(auth, capabilities.PermissionManage, "/shares/shr_test", "clyp_token")

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusForbidden)
	}
	if !strings.Contains(recorder.Body.String(), "insufficient_scope") {
		t.Errorf("body = %s, want insufficient_scope", recorder.Body.String())
	}
}

func TestRequireManagementHidesOtherShares(t *testing.T) {
	auth, _ := validManagement()

	recorder := managementRequest(auth, capabilities.PermissionView, "/shares/shr_other", "clyp_token")

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
}

func TestRequireManagementDoesNotLeakInternalErrors(t *testing.T) {
	auth, _ := validManagement()
	auth.err = errors.New("database exploded")

	recorder := managementRequest(auth, capabilities.PermissionView, "/shares/shr_test", "clyp_token")

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
	if strings.Contains(recorder.Body.String(), "database exploded") {
		t.Errorf("response leaked internal error: %s", recorder.Body.String())
	}
}

func TestBearerToken(t *testing.T) {
	tests := []struct {
		header string
		token  string
		ok     bool
	}{
		{header: "Bearer abc", token: "abc", ok: true},
		{header: "bearer abc", token: "abc", ok: true},
		{header: "Bearer   abc  ", token: "abc", ok: true},
		{header: "", ok: false},
		{header: "Bearer", ok: false},
		{header: "Bearer   ", ok: false},
		{header: "Basic abc", ok: false},
	}

	for _, tt := range tests {
		request := httptest.NewRequest(http.MethodGet, "/", http.NoBody)
		if tt.header != "" {
			request.Header.Set("Authorization", tt.header)
		}
		token, ok := bearerToken(request)
		if ok != tt.ok || token != tt.token {
			t.Errorf("bearerToken(%q) = (%q, %v), want (%q, %v)", tt.header, token, ok, tt.token, tt.ok)
		}
	}
}
