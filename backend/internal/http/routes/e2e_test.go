package routes_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/capabilities"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/http/handlers"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/http/routes"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage/filesystem"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

// newStack wires the same services and routes as cmd/clyp against a temporary
// SQLite database and filesystem, so the test exercises real authorization,
// persistence, and storage rather than fakes.
func newStack(t *testing.T) *httptest.Server {
	t.Helper()

	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("sqlitedb.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	objectStorage, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatalf("filesystem.New() error = %v", err)
	}

	shareService := shares.NewService(store, shares.Limits{
		DefaultLifetime: time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
		PINParams:       access.DefaultPINParams(),
	}, nil, shares.WithObjectStorage(objectStorage))

	uploadService := uploadservice.NewService(store, objectStorage, uploadservice.Limits{
		DefaultLifetime:      time.Hour,
		MaxLifetime:          24 * time.Hour,
		MaxFileSize:          250 << 20,
		MaxShareSize:         500 << 20,
		MaxFilesPerShare:     20,
		MaxConcurrentUploads: 3,
	}, nil)

	codeManager, err := access.NewCodeManager(6, 1, map[int][]byte{1: bytes.Repeat([]byte{0x2b}, 32)})
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}

	accessService := accessservice.NewService(store, codeManager, accessservice.Limits{
		CodeLifetime:       10 * time.Minute,
		PendingLifetime:    5 * time.Minute,
		CapabilityLifetime: 30 * time.Minute,
	}, nil)

	downloadService := downloadservice.NewService(store, objectStorage, downloadservice.Limits{
		MaxConcurrent: 5,
		LeaseLifetime: 5 * time.Minute,
	}, nil)

	throttle := middleware.NewThrottle(abuse.NewLimiter(nil), false)

	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := routes.New(routes.Deps{
		Logger:      logger,
		Health:      handlers.Health(),
		CreateShare: handlers.CreateShare(shareService),
		ManagementAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireManagement(shareService, permission)
		},
		GetShare:         handlers.GetShare(shareService),
		CloseShare:       handlers.CloseShare(shareService),
		RevokeShare:      handlers.RevokeShare(shareService),
		ExtendShare:      handlers.ExtendShare(shareService),
		UpdateShare:      handlers.UpdateShare(shareService),
		DeleteShare:      handlers.DeleteShare(shareService),
		ListShareItems:   handlers.ListShareItems(shareService),
		DeleteShareItem:  handlers.DeleteShareItem(shareService),
		CreateTextItem:   handlers.CreateTextItem(uploadService),
		CreateUpload:     handlers.CreateUpload(uploadService),
		GetUpload:        handlers.GetUpload(),
		WriteUploadChunk: handlers.WriteUploadChunk(uploadService),
		CompleteUpload:   handlers.CompleteUpload(uploadService),
		AbortUpload:      handlers.AbortUpload(uploadService),
		UploadAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireUpload(shareService, uploadService, permission)
		},

		IssueAccessCode:      handlers.IssueAccessCode(accessService),
		ResolveAccessCode:    handlers.ResolveAccessCode(accessService),
		CreateAccessRequest:  handlers.CreateAccessRequest(accessService),
		ApproveAccessRequest: handlers.ApproveAccessRequest(accessService),
		RejectAccessRequest:  handlers.RejectAccessRequest(accessService),
		ClaimAccess:          handlers.ClaimAccess(accessService),

		ResolveThrottle: throttle.PerIP("access.resolve", abuse.Policy{Limit: 5, Window: time.Minute}),
		RequestThrottle: throttle.PerIP("access.requests", abuse.Policy{Limit: 5, Window: time.Minute}),
		ClaimThrottle:   throttle.PerIP("access.claim", abuse.Policy{Limit: 20, Window: time.Minute}),
		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireRecipient(shareService, permission)
		},
		ClaimDownload:    handlers.ClaimDownload(downloadService),
		GetDownload:      handlers.GetDownload(downloadService),
		CompleteDownload: handlers.CompleteDownload(downloadService),
		ReleaseDownload:  handlers.ReleaseDownload(downloadService),
	})

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func callJSON(t *testing.T, server *httptest.Server, method, path, token string, body any) (int, map[string]any) {
	t.Helper()

	var payload io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("marshal request body: %v", err)
		}
		payload = bytes.NewReader(encoded)
	}

	request, err := http.NewRequest(method, server.URL+path, payload)
	if err != nil {
		t.Fatalf("NewRequest() error = %v", err)
	}
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}

	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()

	var decoded map[string]any
	_ = json.NewDecoder(response.Body).Decode(&decoded)
	return response.StatusCode, decoded
}

func objectField(t *testing.T, payload map[string]any, key string) map[string]any {
	t.Helper()

	value, ok := payload[key].(map[string]any)
	if !ok {
		t.Fatalf("payload[%q] = %#v, want an object", key, payload[key])
	}
	return value
}

func stringField(t *testing.T, payload map[string]any, key string) string {
	t.Helper()

	value, ok := payload[key].(string)
	if !ok || value == "" {
		t.Fatalf("payload[%q] = %#v, want a non-empty string", key, payload[key])
	}
	return value
}

func TestAccessAndDownloadFlow(t *testing.T) {
	server := newStack(t)
	content := "hello world"

	// 1. Create a share and its one-time management capability.
	status, created := callJSON(t, server, http.MethodPost, "/v1/shares", "", map[string]any{
		"lifetime_seconds": 3600,
	})
	if status != http.StatusCreated {
		t.Fatalf("create share status = %d, want %d", status, http.StatusCreated)
	}
	shareID := stringField(t, objectField(t, created, "share"), "id")
	managementToken := stringField(t, created, "management_token")

	// 2. Upload content and complete it, which activates the share.
	status, upload := callJSON(t, server, http.MethodPost, "/v1/shares/"+shareID+"/uploads", managementToken, map[string]any{
		"name":         "note.txt",
		"size":         len(content),
		"content_type": "text/plain",
	})
	if status != http.StatusCreated {
		t.Fatalf("create upload status = %d, want %d", status, http.StatusCreated)
	}
	uploadID := stringField(t, objectField(t, upload, "upload"), "id")

	chunkRequest, err := http.NewRequest(http.MethodPatch, server.URL+"/v1/uploads/"+uploadID, strings.NewReader(content))
	if err != nil {
		t.Fatalf("NewRequest(patch) error = %v", err)
	}
	chunkRequest.Header.Set("Authorization", "Bearer "+managementToken)
	chunkRequest.Header.Set("Upload-Offset", "0")
	chunkResponse, err := server.Client().Do(chunkRequest)
	if err != nil {
		t.Fatalf("PATCH upload: %v", err)
	}
	chunkResponse.Body.Close()
	if chunkResponse.StatusCode != http.StatusNoContent {
		t.Fatalf("write chunk status = %d, want %d", chunkResponse.StatusCode, http.StatusNoContent)
	}

	status, completed := callJSON(t, server, http.MethodPost, "/v1/uploads/"+uploadID+"/complete", managementToken, nil)
	if status != http.StatusOK {
		t.Fatalf("complete upload status = %d, want %d", status, http.StatusOK)
	}
	itemID := stringField(t, objectField(t, completed, "item"), "id")
	if shareStatus := stringField(t, objectField(t, completed, "share"), "status"); shareStatus != "ACTIVE" {
		t.Fatalf("share status after completion = %q, want ACTIVE", shareStatus)
	}

	// 3. Issue a numeric code; only its keyed hash is stored.
	status, issued := callJSON(t, server, http.MethodPost, "/v1/access/codes", managementToken, nil)
	if status != http.StatusCreated {
		t.Fatalf("issue code status = %d, want %d", status, http.StatusCreated)
	}
	code := stringField(t, issued, "code")
	if len(code) != 6 {
		t.Fatalf("code = %q, want 6 digits", code)
	}

	// 4. Resolving is read-only, so it is safe for link scanners to hit twice.
	for i := 0; i < 2; i++ {
		status, resolved := callJSON(t, server, http.MethodPost, "/v1/access/resolve", "", map[string]any{"code": code})
		if status != http.StatusOK {
			t.Fatalf("resolve status = %d, want %d", status, http.StatusOK)
		}
		if resolved["requires_approval"] != true {
			t.Fatalf("requires_approval = %#v, want true", resolved["requires_approval"])
		}
	}

	// 5. Claiming before approval must not issue a capability.
	status, _ = callJSON(t, server, http.MethodPost, "/v1/access/claim", "", map[string]any{"code": code})
	if status != http.StatusForbidden {
		t.Fatalf("claim without approval status = %d, want %d", status, http.StatusForbidden)
	}

	// 6. Recipient requests access; the sender approves it.
	status, requested := callJSON(t, server, http.MethodPost, "/v1/access/requests", "", map[string]any{"code": code})
	if status != http.StatusCreated {
		t.Fatalf("create access request status = %d, want %d", status, http.StatusCreated)
	}
	requestID := stringField(t, objectField(t, requested, "request"), "id")

	status, _ = callJSON(t, server, http.MethodPost, "/v1/access/claim", "", map[string]any{"code": code})
	if status != http.StatusAccepted {
		t.Fatalf("claim while pending status = %d, want %d", status, http.StatusAccepted)
	}

	status, approved := callJSON(t, server, http.MethodPost, "/v1/access/requests/"+requestID+"/approve", managementToken, nil)
	if status != http.StatusOK {
		t.Fatalf("approve status = %d, want %d", status, http.StatusOK)
	}
	if requestStatus := stringField(t, objectField(t, approved, "request"), "status"); requestStatus != "APPROVED" {
		t.Fatalf("request status = %q, want APPROVED", requestStatus)
	}

	// 7. An approval request id is not usable by another share.
	status, _ = callJSON(t, server, http.MethodPost, "/v1/access/requests/"+requestID+"/approve", "", nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("unauthenticated approve status = %d, want %d", status, http.StatusUnauthorized)
	}

	// 8. Claim exchanges the approved code for a recipient capability.
	status, claimed := callJSON(t, server, http.MethodPost, "/v1/access/claim", "", map[string]any{"code": code})
	if status != http.StatusOK {
		t.Fatalf("claim status = %d, want %d", status, http.StatusOK)
	}
	recipientToken := stringField(t, claimed, "capability_token")

	// A management token must not work on recipient routes.
	status, _ = callJSON(t, server, http.MethodPost, "/v1/items/"+itemID+"/download-claims", managementToken, nil)
	if status != http.StatusUnauthorized {
		t.Fatalf("management token on download claim status = %d, want %d", status, http.StatusUnauthorized)
	}

	// 9. Reserve one logical download.
	status, leasePayload := callJSON(t, server, http.MethodPost, "/v1/items/"+itemID+"/download-claims", recipientToken, nil)
	if status != http.StatusCreated {
		t.Fatalf("claim download status = %d, want %d", status, http.StatusCreated)
	}
	leaseID := stringField(t, objectField(t, leasePayload, "lease"), "id")

	// 10. Stream a range under that lease.
	rangeRequest, err := http.NewRequest(http.MethodGet, server.URL+"/v1/downloads/"+leaseID, nil)
	if err != nil {
		t.Fatalf("NewRequest(download) error = %v", err)
	}
	rangeRequest.Header.Set("Authorization", "Bearer "+recipientToken)
	rangeRequest.Header.Set("Range", "bytes=6-10")
	rangeResponse, err := server.Client().Do(rangeRequest)
	if err != nil {
		t.Fatalf("GET download: %v", err)
	}
	body, err := io.ReadAll(rangeResponse.Body)
	rangeResponse.Body.Close()
	if err != nil {
		t.Fatalf("read download body: %v", err)
	}
	if rangeResponse.StatusCode != http.StatusPartialContent {
		t.Fatalf("range status = %d, want %d", rangeResponse.StatusCode, http.StatusPartialContent)
	}
	if string(body) != "world" {
		t.Errorf("range body = %q, want %q", string(body), "world")
	}
	if got := rangeResponse.Header.Get("Content-Range"); got != "bytes 6-10/11" {
		t.Errorf("Content-Range = %q, want %q", got, "bytes 6-10/11")
	}
	if got := rangeResponse.Header.Get("Cache-Control"); got != "no-store" {
		t.Errorf("Cache-Control = %q, want no-store", got)
	}
	if got := rangeResponse.Header.Get("Content-Disposition"); !strings.HasPrefix(got, "attachment") {
		t.Errorf("Content-Disposition = %q, want an attachment disposition", got)
	}

	// 11. Completing the lease records the download.
	status, finished := callJSON(t, server, http.MethodPost, "/v1/downloads/"+leaseID+"/complete", recipientToken, nil)
	if status != http.StatusOK {
		t.Fatalf("complete download status = %d, want %d", status, http.StatusOK)
	}
	if leaseStatus := stringField(t, objectField(t, finished, "lease"), "status"); leaseStatus != "COMPLETED" {
		t.Fatalf("lease status = %q, want COMPLETED", leaseStatus)
	}

	// 12. A repeated approval cannot be replayed into a second capability.
	status, _ = callJSON(t, server, http.MethodPost, "/v1/access/claim", "", map[string]any{"code": code})
	if status != http.StatusForbidden {
		t.Fatalf("replayed claim status = %d, want %d", status, http.StatusForbidden)
	}

	// 13. The owner can delete one item without deleting the share.
	status, _ = callJSON(t, server, http.MethodDelete, "/v1/shares/"+shareID+"/items/"+itemID, managementToken, nil)
	if status != http.StatusNoContent {
		t.Fatalf("delete item status = %d, want %d", status, http.StatusNoContent)
	}
	status, itemList := callJSON(t, server, http.MethodGet, "/v1/shares/"+shareID+"/items", managementToken, nil)
	if status != http.StatusOK {
		t.Fatalf("list items after delete status = %d, want %d", status, http.StatusOK)
	}
	items, ok := itemList["items"].([]any)
	if !ok || len(items) != 0 {
		t.Fatalf("items after delete = %#v, want empty list", itemList["items"])
	}
	status, _ = callJSON(t, server, http.MethodPost, "/v1/items/"+itemID+"/download-claims", recipientToken, nil)
	if status != http.StatusNotFound {
		t.Fatalf("claim deleted item status = %d, want %d", status, http.StatusNotFound)
	}
}
