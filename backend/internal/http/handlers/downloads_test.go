package handlers

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
)

type downloadReaderStub struct {
	item sessions.Item
	data []byte
	// presign is the direct URL the stub hands out. Empty means the backend
	// cannot sign one and the handler must stream the bytes.
	presign string
}

func (s downloadReaderStub) Presign(context.Context, sessions.Item, time.Duration, string) (string, bool, error) {
	if s.presign == "" {
		return "", false, nil
	}
	return s.presign, true, nil
}

func (s downloadReaderStub) ItemForLease(context.Context, string, string) (sessions.Item, error) {
	return s.item, nil
}

func (s downloadReaderStub) Open(_ context.Context, item sessions.Item, offset, length int64) (io.ReadCloser, int64, error) {
	if offset < 0 || offset > item.Size {
		return nil, 0, nil
	}
	remaining := item.Size - offset
	if length < 0 || length > remaining {
		length = remaining
	}
	return io.NopCloser(bytes.NewReader(s.data[offset : offset+length])), length, nil
}

func newDownloadRouter(t *testing.T, stub downloadReaderStub) http.Handler {
	t.Helper()
	auth := recipientAuthenticatorStub{
		share:      sessions.Share{ID: stub.item.ShareID},
		capability: capabilities.Capability{Permissions: []capabilities.Permission{capabilities.PermissionDownload}},
	}
	router := chi.NewRouter()
	router.Group(func(r chi.Router) {
		r.Use(middleware.RequireRecipient(auth, capabilities.PermissionDownload))
		r.Get("/v1/downloads/{leaseID}", GetDownload(stub))
	})
	return router
}

func getDownload(t *testing.T, router http.Handler, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/v1/downloads/dlr_1", nil)
	request.Header.Set("Authorization", "Bearer recipient-token")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	return response
}

func TestGetDownloadSetsETagAndServesRanges(t *testing.T) {
	payload := []byte("0123456789abcdef")
	stub := downloadReaderStub{
		item: sessions.Item{ID: "itm_1", ShareID: "shr_1", Kind: sessions.ItemKindFile, Size: int64(len(payload)), StorageKey: "obj_1"},
		data: payload,
	}
	router := newDownloadRouter(t, stub)

	full := getDownload(t, router, nil)
	if full.Code != http.StatusOK {
		t.Fatalf("full status = %d, want 200", full.Code)
	}
	etag := full.Header().Get("ETag")
	if etag == "" {
		t.Fatal("ETag is empty")
	}
	if !bytes.Equal(full.Body.Bytes(), payload) {
		t.Fatalf("full body = %q, want %q", full.Body.Bytes(), payload)
	}

	partial := getDownload(t, router, map[string]string{
		"Range":    "bytes=2-5",
		"If-Range": etag,
	})
	if partial.Code != http.StatusPartialContent {
		t.Fatalf("matching If-Range status = %d, want 206", partial.Code)
	}
	if !bytes.Equal(partial.Body.Bytes(), payload[2:6]) {
		t.Fatalf("range body = %q, want %q", partial.Body.Bytes(), payload[2:6])
	}
}

func TestGetDownloadRedirectsToPresignedURL(t *testing.T) {
	payload := []byte("0123456789abcdef")
	stub := downloadReaderStub{
		item:    sessions.Item{ID: "itm_1", ShareID: "shr_1", Kind: sessions.ItemKindFile, Size: int64(len(payload)), StorageKey: "obj_1"},
		data:    payload,
		presign: "http://minio.internal:9000/clyp/obj_1?X-Amz-Signature=abc",
	}
	router := newDownloadRouter(t, stub)

	response := getDownload(t, router, nil)
	if response.Code != http.StatusFound {
		t.Fatalf("status = %d, want 302", response.Code)
	}
	want := "http://example.com/s3/clyp/obj_1?X-Amz-Signature=abc"
	if location := response.Header().Get("Location"); location != want {
		t.Fatalf("Location = %q, want %q", location, want)
	}
	if bytes.Equal(response.Body.Bytes(), payload) {
		t.Fatal("the handler streamed the file instead of redirecting")
	}
}

func TestGetDownloadKeepsProxySchemeBehindTLSProxy(t *testing.T) {
	payload := []byte("0123456789abcdef")
	stub := downloadReaderStub{
		item:    sessions.Item{ID: "itm_1", ShareID: "shr_1", Kind: sessions.ItemKindFile, Size: int64(len(payload)), StorageKey: "obj_1"},
		data:    payload,
		presign: "http://minio.internal:9000/clyp/obj_1?X-Amz-Signature=abc",
	}
	router := newDownloadRouter(t, stub)

	response := getDownload(t, router, map[string]string{"X-Forwarded-Proto": "https"})
	want := "https://example.com/s3/clyp/obj_1?X-Amz-Signature=abc"
	if location := response.Header().Get("Location"); location != want {
		t.Fatalf("Location = %q, want %q", location, want)
	}
}

func TestGetDownloadIgnoresRangeWhenIfRangeIsStale(t *testing.T) {
	payload := []byte("0123456789abcdef")
	stub := downloadReaderStub{
		item: sessions.Item{ID: "itm_1", ShareID: "shr_1", Kind: sessions.ItemKindFile, Size: int64(len(payload)), StorageKey: "obj_1"},
		data: payload,
	}
	router := newDownloadRouter(t, stub)

	response := getDownload(t, router, map[string]string{
		"Range":    "bytes=2-5",
		"If-Range": `"stale-tag"`,
	})
	if response.Code != http.StatusOK {
		t.Fatalf("stale If-Range status = %d, want 200", response.Code)
	}
	if !bytes.Equal(response.Body.Bytes(), payload) {
		t.Fatalf("stale If-Range body = %q, want the whole file", response.Body.Bytes())
	}
}
