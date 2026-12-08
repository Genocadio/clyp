package middleware

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/uploads"
)

type fakeUploadReader struct {
	upload uploads.Upload
	err    error
	gotID  string
}

func (f *fakeUploadReader) Get(_ context.Context, id string) (uploads.Upload, error) {
	f.gotID = id
	return f.upload, f.err
}

func uploadRequest(auth *fakeManagementAuth, reader *fakeUploadReader, permission capabilities.Permission, target, token string) *httptest.ResponseRecorder {
	router := chi.NewRouter()
	router.With(RequireUpload(auth, reader, permission)).Get("/uploads/{id}", func(w http.ResponseWriter, r *http.Request) {
		uploadCtx, ok := UploadFromContext(r.Context())
		if !ok {
			http.Error(w, "missing upload context", http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Upload-ID", uploadCtx.Upload.ID)
		w.Header().Set("X-Share-ID", uploadCtx.Management.Share.ID)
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

func validUpload() uploads.Upload {
	return uploads.Upload{
		ID:          "upl_test",
		ShareID:     "shr_test",
		Name:        "report.pdf",
		ContentType: "application/pdf",
		Size:        10,
		Status:      uploads.StatusInProgress,
	}
}

func TestRequireUploadSuccess(t *testing.T) {
	auth, _ := validManagement()
	reader := &fakeUploadReader{upload: validUpload()}

	recorder := uploadRequest(auth, reader, capabilities.PermissionView, "/uploads/upl_test", "clyp_token")

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if reader.gotID != "upl_test" {
		t.Errorf("reader id = %q, want upl_test", reader.gotID)
	}
	if got := recorder.Header().Get("X-Upload-ID"); got != "upl_test" {
		t.Errorf("context upload id = %q, want upl_test", got)
	}
	if got := recorder.Header().Get("X-Share-ID"); got != "shr_test" {
		t.Errorf("context share id = %q, want shr_test", got)
	}
}

func TestRequireUploadRejectsMissingToken(t *testing.T) {
	auth, _ := validManagement()
	reader := &fakeUploadReader{upload: validUpload()}

	recorder := uploadRequest(auth, reader, capabilities.PermissionView, "/uploads/upl_test", "")

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
	if got := recorder.Header().Get("WWW-Authenticate"); got != "Bearer" {
		t.Errorf("WWW-Authenticate = %q, want Bearer", got)
	}
	if reader.gotID != "" {
		t.Errorf("reader was called with %q despite missing token", reader.gotID)
	}
}

func TestRequireUploadRejectsInvalidToken(t *testing.T) {
	auth, _ := validManagement()
	auth.err = shares.ErrUnauthenticated
	reader := &fakeUploadReader{upload: validUpload()}

	recorder := uploadRequest(auth, reader, capabilities.PermissionView, "/uploads/upl_test", "clyp_unknown")

	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusUnauthorized)
	}
	if reader.gotID != "" {
		t.Errorf("reader was called with %q despite invalid token", reader.gotID)
	}
}

func TestRequireUploadRejectsInsufficientScope(t *testing.T) {
	auth, _ := validManagement()
	reader := &fakeUploadReader{upload: validUpload()}

	recorder := uploadRequest(auth, reader, capabilities.PermissionManage, "/uploads/upl_test", "clyp_token")

	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusForbidden)
	}
	if !strings.Contains(recorder.Body.String(), "insufficient_scope") {
		t.Errorf("body = %s, want insufficient_scope", recorder.Body.String())
	}
}

func TestRequireUploadReturnsNotFoundForMissingUpload(t *testing.T) {
	auth, _ := validManagement()
	reader := &fakeUploadReader{err: uploads.ErrNotFound}

	recorder := uploadRequest(auth, reader, capabilities.PermissionView, "/uploads/upl_missing", "clyp_token")

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
}

func TestRequireUploadHidesOtherShares(t *testing.T) {
	auth, _ := validManagement()
	upload := validUpload()
	upload.ShareID = "shr_other"
	reader := &fakeUploadReader{upload: upload}

	recorder := uploadRequest(auth, reader, capabilities.PermissionView, "/uploads/upl_test", "clyp_token")

	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNotFound)
	}
}

func TestRequireUploadDoesNotLeakInternalErrors(t *testing.T) {
	auth, _ := validManagement()
	auth.err = errors.New("database exploded")
	reader := &fakeUploadReader{upload: validUpload()}

	recorder := uploadRequest(auth, reader, capabilities.PermissionView, "/uploads/upl_test", "clyp_token")

	if recorder.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want %d", recorder.Code, http.StatusInternalServerError)
	}
	if strings.Contains(recorder.Body.String(), "database exploded") {
		t.Errorf("response leaked internal error: %s", recorder.Body.String())
	}
}
