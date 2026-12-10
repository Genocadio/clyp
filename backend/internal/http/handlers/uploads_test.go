package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/uploads"
	"clyp.app/backend/internal/uploads/service"
)

type fakeUploadCreator struct {
	upload uploads.Upload
	err    error
	gotID  string
	got    service.CreateInput
}

func (f *fakeUploadCreator) Create(_ context.Context, shareID string, input service.CreateInput) (uploads.Upload, error) {
	f.gotID = shareID
	f.got = input
	return f.upload, f.err
}

type fakeUploadLookup struct {
	upload uploads.Upload
	err    error
}

func (f *fakeUploadLookup) Get(_ context.Context, _ string) (uploads.Upload, error) {
	return f.upload, f.err
}

type fakeUploadWriter struct {
	upload uploads.Upload
	err    error
	gotID  string
	gotOff int64
	gotLen int64
	got    string
}

func (f *fakeUploadWriter) WriteChunk(_ context.Context, id string, offset int64, reader io.Reader, size int64) (uploads.Upload, error) {
	f.gotID = id
	f.gotOff = offset
	f.gotLen = size
	body, _ := io.ReadAll(reader)
	f.got = string(body)
	return f.upload, f.err
}

type fakeUploadCompleter struct {
	result service.CompleteResult
	err    error
	gotID  string
}

func (f *fakeUploadCompleter) Complete(_ context.Context, id string) (service.CompleteResult, error) {
	f.gotID = id
	return f.result, f.err
}

type fakeUploadAborter struct {
	upload uploads.Upload
	err    error
	gotID  string
}

func (f *fakeUploadAborter) Abort(_ context.Context, id string) (uploads.Upload, error) {
	f.gotID = id
	return f.upload, f.err
}

type fakeUploadAuth struct {
	share      sessions.Share
	capability capabilities.Capability
	err        error
}

func (f *fakeUploadAuth) Authenticate(_ context.Context, _ string) (sessions.Share, capabilities.Capability, error) {
	return f.share, f.capability, f.err
}

func uploadTestAuth(permissions ...capabilities.Permission) *fakeUploadAuth {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	expires := now.Add(time.Hour)

	share := sessions.Share{
		ID:             "shr_test",
		Status:         sessions.StatusUploading,
		Version:        2,
		CreatedAt:      now,
		UpdatedAt:      now,
		UploadDeadline: now.Add(time.Minute),
	}
	return &fakeUploadAuth{
		share: share,
		capability: capabilities.Capability{
			ID:          "cap_test",
			ShareID:     share.ID,
			Kind:        capabilities.KindManagement,
			Permissions: permissions,
			CreatedAt:   now,
			ExpiresAt:   expires,
		},
	}
}

func uploadTestUpload() uploads.Upload {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	return uploads.Upload{
		ID:          "upl_test",
		ShareID:     "shr_test",
		Name:        "report.pdf",
		ContentType: "application/pdf",
		Size:        10,
		Offset:      3,
		StorageKey:  "shr_test/obj_test",
		Status:      uploads.StatusInProgress,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func serveUpload(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()

	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	return recorder
}

func uploadContextRouter(auth *fakeUploadAuth, lookup *fakeUploadLookup, permission capabilities.Permission, method, pattern string, handler http.HandlerFunc) http.Handler {
	router := chi.NewRouter()
	router.With(middleware.RequireUpload(auth, lookup, permission)).Method(method, pattern, handler)
	return router
}

func TestCreateUploadHandler(t *testing.T) {
	creator := &fakeUploadCreator{upload: uploadTestUpload()}
	auth := uploadTestAuth(capabilities.PermissionEdit)

	router := chi.NewRouter()
	router.With(middleware.RequireManagement(auth, capabilities.PermissionEdit)).
		Post("/v1/shares/{id}/uploads", CreateUpload(creator))

	request := httptest.NewRequest(http.MethodPost, "/v1/shares/shr_test/uploads", strings.NewReader(`{"name":"report.pdf","size":10,"content_type":"application/pdf"}`))
	request.Header.Set("Authorization", "Bearer clyp_token")
	recorder := serveUpload(t, router, request)

	if recorder.Code != http.StatusCreated {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusCreated, recorder.Body.String())
	}
	if creator.gotID != "shr_test" {
		t.Errorf("creator share id = %q, want shr_test", creator.gotID)
	}
	if creator.got.Name != "report.pdf" || creator.got.Size != 10 || creator.got.ContentType != "application/pdf" {
		t.Errorf("creator input = %+v", creator.got)
	}
	if got := recorder.Header().Get("Location"); got != "/v1/uploads/upl_test" {
		t.Errorf("Location = %q, want /v1/uploads/upl_test", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var response createUploadResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	if response.Upload.ID != "upl_test" || response.Location != "/v1/uploads/upl_test" {
		t.Errorf("response = %+v", response)
	}
}

func TestCreateUploadHandlerRejectsInvalidInput(t *testing.T) {
	tests := []struct {
		name string
		body string
	}{
		{name: "invalid json", body: `{`},
		{name: "unknown field", body: `{"size":10,"nope":true}`},
		{name: "missing size", body: `{"name":"a"}`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			creator := &fakeUploadCreator{}
			auth := uploadTestAuth(capabilities.PermissionEdit)
			router := chi.NewRouter()
			router.With(middleware.RequireManagement(auth, capabilities.PermissionEdit)).
				Post("/v1/shares/{id}/uploads", CreateUpload(creator))

			request := httptest.NewRequest(http.MethodPost, "/v1/shares/shr_test/uploads", strings.NewReader(tt.body))
			request.Header.Set("Authorization", "Bearer clyp_token")
			recorder := serveUpload(t, router, request)

			if recorder.Code != http.StatusBadRequest {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, http.StatusBadRequest, recorder.Body.String())
			}
		})
	}
}

func TestCreateUploadHandlerMapsServiceErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
		code string
	}{
		{name: "file too large", err: service.ErrFileTooLarge, want: http.StatusRequestEntityTooLarge, code: "file_too_large"},
		{name: "quota", err: service.ErrShareQuotaExceeded, want: http.StatusRequestEntityTooLarge, code: "share_quota_exceeded"},
		{name: "too many files", err: service.ErrTooManyFiles, want: http.StatusConflict, code: "file_limit_reached"},
		{name: "too many uploads", err: service.ErrTooManyConcurrentUploads, want: http.StatusTooManyRequests, code: "too_many_uploads"},
		{name: "closed share", err: service.ErrShareClosed, want: http.StatusGone, code: "share_closed"},
		{name: "window closed", err: service.ErrUploadWindowClosed, want: http.StatusGone, code: "upload_window_closed"},
		{name: "not found", err: sessions.ErrNotFound, want: http.StatusNotFound, code: "not_found"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			creator := &fakeUploadCreator{err: tt.err}
			auth := uploadTestAuth(capabilities.PermissionEdit)
			router := chi.NewRouter()
			router.With(middleware.RequireManagement(auth, capabilities.PermissionEdit)).
				Post("/v1/shares/{id}/uploads", CreateUpload(creator))

			request := httptest.NewRequest(http.MethodPost, "/v1/shares/shr_test/uploads", strings.NewReader(`{"name":"a","size":10}`))
			request.Header.Set("Authorization", "Bearer clyp_token")
			recorder := serveUpload(t, router, request)

			if recorder.Code != tt.want {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, tt.want, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), tt.code) {
				t.Errorf("body = %s, want code %q", recorder.Body.String(), tt.code)
			}
			if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
				t.Errorf("Cache-Control = %q, want no-store", got)
			}
		})
	}
}

func TestGetUploadHandler(t *testing.T) {
	auth := uploadTestAuth(capabilities.PermissionView)
	lookup := &fakeUploadLookup{upload: uploadTestUpload()}
	router := uploadContextRouter(auth, lookup, capabilities.PermissionView, http.MethodGet, "/v1/uploads/{id}", GetUpload())

	request := httptest.NewRequest(http.MethodGet, "/v1/uploads/upl_test", http.NoBody)
	request.Header.Set("Authorization", "Bearer clyp_token")
	recorder := serveUpload(t, router, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var response uploadEnvelope
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	if response.Upload.ID != "upl_test" || response.Upload.Offset != 3 || response.Upload.Size != 10 {
		t.Errorf("response = %+v", response)
	}
}

func TestWriteUploadChunkHandler(t *testing.T) {
	auth := uploadTestAuth(capabilities.PermissionEdit)
	lookup := &fakeUploadLookup{upload: uploadTestUpload()}
	writer := &fakeUploadWriter{upload: func() uploads.Upload {
		upload := uploadTestUpload()
		upload.Offset = 8
		return upload
	}()}
	router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodPatch, "/v1/uploads/{id}", WriteUploadChunk(writer))

	request := httptest.NewRequest(http.MethodPatch, "/v1/uploads/upl_test", bytes.NewBufferString("hello"))
	request.Header.Set("Authorization", "Bearer clyp_token")
	request.Header.Set("Upload-Offset", "3")
	recorder := serveUpload(t, router, request)

	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusNoContent, recorder.Body.String())
	}
	if writer.gotID != "upl_test" || writer.gotOff != 3 || writer.gotLen != 5 || writer.got != "hello" {
		t.Errorf("writer call = id %q off %d len %d body %q", writer.gotID, writer.gotOff, writer.gotLen, writer.got)
	}
	if got := recorder.Header().Get("Upload-Offset"); got != "8" {
		t.Errorf("Upload-Offset = %q, want 8", got)
	}
	if got := recorder.Header().Get("Upload-Length"); got != "10" {
		t.Errorf("Upload-Length = %q, want 10", got)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
}

func TestWriteUploadChunkHandlerRejectsBadRequests(t *testing.T) {
	auth := uploadTestAuth(capabilities.PermissionEdit)
	lookup := &fakeUploadLookup{upload: uploadTestUpload()}
	writer := &fakeUploadWriter{upload: uploadTestUpload()}
	router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodPatch, "/v1/uploads/{id}", WriteUploadChunk(writer))

	tests := []struct {
		name     string
		offset   string
		body     string
		length   int64
		want     int
		wantCode string
	}{
		{name: "missing offset", body: "hello", length: 5, want: http.StatusBadRequest, wantCode: "invalid_offset"},
		{name: "invalid offset", offset: "abc", body: "hello", length: 5, want: http.StatusBadRequest, wantCode: "invalid_offset"},
		{name: "negative offset", offset: "-1", body: "hello", length: 5, want: http.StatusBadRequest, wantCode: "invalid_offset"},
		{name: "missing length", offset: "3", body: "hello", length: -1, want: http.StatusLengthRequired, wantCode: "length_required"},
		{name: "chunk too large", offset: "9", body: "hello", length: 5, want: http.StatusRequestEntityTooLarge, wantCode: "chunk_too_large"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPatch, "/v1/uploads/upl_test", strings.NewReader(tt.body))
			request.Header.Set("Authorization", "Bearer clyp_token")
			if tt.offset != "" {
				request.Header.Set("Upload-Offset", tt.offset)
			}
			request.ContentLength = tt.length
			recorder := serveUpload(t, router, request)

			if recorder.Code != tt.want {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, tt.want, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), tt.wantCode) {
				t.Errorf("body = %s, want code %q", recorder.Body.String(), tt.wantCode)
			}
		})
	}
}

func TestWriteUploadChunkHandlerMapsOffsetMismatch(t *testing.T) {
	auth := uploadTestAuth(capabilities.PermissionEdit)
	lookup := &fakeUploadLookup{upload: uploadTestUpload()}
	writer := &fakeUploadWriter{err: service.ErrOffsetMismatch}
	router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodPatch, "/v1/uploads/{id}", WriteUploadChunk(writer))

	request := httptest.NewRequest(http.MethodPatch, "/v1/uploads/upl_test", strings.NewReader("hello"))
	request.Header.Set("Authorization", "Bearer clyp_token")
	request.Header.Set("Upload-Offset", "3")
	recorder := serveUpload(t, router, request)

	if recorder.Code != http.StatusConflict {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusConflict, recorder.Body.String())
	}
	if got := recorder.Header().Get("Upload-Offset"); got != "3" {
		t.Errorf("Upload-Offset = %q, want 3", got)
	}
}

func TestCompleteUploadHandler(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	completed := uploadTestUpload()
	completed.Status = uploads.StatusCompleted
	completed.Offset = completed.Size
	completed.ItemID = "itm_test"
	completed.CompletedAt = &now

	auth := uploadTestAuth(capabilities.PermissionEdit)
	lookup := &fakeUploadLookup{upload: uploadTestUpload()}
	completer := &fakeUploadCompleter{result: service.CompleteResult{
		Upload: completed,
		Item: sessions.Item{
			ID:          "itm_test",
			ShareID:     "shr_test",
			Kind:        sessions.ItemKindFile,
			Name:        "report.pdf",
			ContentType: "application/pdf",
			Size:        10,
			StorageKey:  "shr_test/obj_test",
			CreatedAt:   now,
		},
		Share: sessions.Share{
			ID:             "shr_test",
			Status:         sessions.StatusActive,
			Version:        3,
			CreatedAt:      now,
			UpdatedAt:      now,
			UploadDeadline: now.Add(time.Minute),
			ActivatedAt:    &now,
			ExpiresAt:      func() *time.Time { t := now.Add(time.Hour); return &t }(),
			MaxExpiresAt:   func() *time.Time { t := now.Add(2 * time.Hour); return &t }(),
		},
	}}
	router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodPost, "/v1/uploads/{id}/complete", CompleteUpload(completer))

	request := httptest.NewRequest(http.MethodPost, "/v1/uploads/upl_test/complete", http.NoBody)
	request.Header.Set("Authorization", "Bearer clyp_token")
	recorder := serveUpload(t, router, request)

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusOK, recorder.Body.String())
	}
	if completer.gotID != "upl_test" {
		t.Errorf("completer id = %q, want upl_test", completer.gotID)
	}
	if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}

	var response completeUploadResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode response error = %v", err)
	}
	if response.Upload.Status != string(uploads.StatusCompleted) {
		t.Errorf("upload status = %q, want COMPLETED", response.Upload.Status)
	}
	if response.Item.ID != "itm_test" || response.Share.Status != string(sessions.StatusActive) {
		t.Errorf("response = %+v", response)
	}
}

func TestCompletedUploadHandlerMapsErrors(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want int
		code string
	}{
		{name: "incomplete", err: service.ErrUploadIncomplete, want: http.StatusConflict, code: "upload_incomplete"},
		{name: "aborted", err: service.ErrUploadAborted, want: http.StatusConflict, code: "upload_aborted"},
		{name: "closed share", err: service.ErrShareClosed, want: http.StatusGone, code: "share_closed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := uploadTestAuth(capabilities.PermissionEdit)
			lookup := &fakeUploadLookup{upload: uploadTestUpload()}
			completer := &fakeUploadCompleter{err: tt.err}
			router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodPost, "/v1/uploads/{id}/complete", CompleteUpload(completer))

			request := httptest.NewRequest(http.MethodPost, "/v1/uploads/upl_test/complete", http.NoBody)
			request.Header.Set("Authorization", "Bearer clyp_token")
			recorder := serveUpload(t, router, request)

			if recorder.Code != tt.want {
				t.Errorf("status = %d, want %d; body = %s", recorder.Code, tt.want, recorder.Body.String())
			}
			if !strings.Contains(recorder.Body.String(), tt.code) {
				t.Errorf("body = %s, want code %q", recorder.Body.String(), tt.code)
			}
		})
	}
}

func TestAbortUploadHandler(t *testing.T) {
	t.Run("success", func(t *testing.T) {
		auth := uploadTestAuth(capabilities.PermissionEdit)
		lookup := &fakeUploadLookup{upload: uploadTestUpload()}
		aborter := &fakeUploadAborter{upload: uploadTestUpload()}
		router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodDelete, "/v1/uploads/{id}", AbortUpload(aborter))

		request := httptest.NewRequest(http.MethodDelete, "/v1/uploads/upl_test", http.NoBody)
		request.Header.Set("Authorization", "Bearer clyp_token")
		recorder := serveUpload(t, router, request)

		if recorder.Code != http.StatusNoContent {
			t.Fatalf("status = %d, want %d", recorder.Code, http.StatusNoContent)
		}
		if aborter.gotID != "upl_test" {
			t.Errorf("aborter id = %q, want upl_test", aborter.gotID)
		}
		if got := recorder.Header().Get("Cache-Control"); got != "no-store" {
			t.Errorf("Cache-Control = %q, want no-store", got)
		}
	})

	t.Run("completed upload", func(t *testing.T) {
		auth := uploadTestAuth(capabilities.PermissionEdit)
		lookup := &fakeUploadLookup{upload: uploadTestUpload()}
		aborter := &fakeUploadAborter{err: service.ErrUploadCompleted}
		router := uploadContextRouter(auth, lookup, capabilities.PermissionEdit, http.MethodDelete, "/v1/uploads/{id}", AbortUpload(aborter))

		request := httptest.NewRequest(http.MethodDelete, "/v1/uploads/upl_test", http.NoBody)
		request.Header.Set("Authorization", "Bearer clyp_token")
		recorder := serveUpload(t, router, request)

		if recorder.Code != http.StatusConflict {
			t.Fatalf("status = %d, want %d; body = %s", recorder.Code, http.StatusConflict, recorder.Body.String())
		}
		if !strings.Contains(recorder.Body.String(), "upload_completed") {
			t.Errorf("body = %s, want upload_completed", recorder.Body.String())
		}
	})
}
