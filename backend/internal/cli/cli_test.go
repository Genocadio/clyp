package cli

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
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
	"clyp.app/backend/internal/sharee2ee"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage/filesystem"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

func newTestServer(t *testing.T) *httptest.Server {
	t.Helper()

	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("sqlitedb.Open: %v", err)
	}
	t.Cleanup(func() { _ = store.Close() })

	objectStorage, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatalf("filesystem.New: %v", err)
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

	codeManager, err := access.NewCodeManager(6, 1, map[int][]byte{1: bytes.Repeat([]byte{0x4a}, 32)})
	if err != nil {
		t.Fatalf("NewCodeManager: %v", err)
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
		ResolveThrottle:      throttle.PerIP("access.resolve", abuse.Policy{Limit: 100, Window: time.Minute}),
		RequestThrottle:      throttle.PerIP("access.requests", abuse.Policy{Limit: 100, Window: time.Minute}),
		ClaimThrottle:        throttle.PerIP("access.claim", abuse.Policy{Limit: 100, Window: time.Minute}),
		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return middleware.RequireRecipient(shareService, permission)
		},
		ListRecipientItems: handlers.ListRecipientItems(shareService),
		ClaimDownload:      handlers.ClaimDownload(downloadService),
		GetDownload:        handlers.GetDownload(downloadService),
		CompleteDownload:   handlers.CompleteDownload(downloadService),
		ReleaseDownload:    handlers.ReleaseDownload(downloadService),
	})

	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func TestParseTargetAndSafeFilename(t *testing.T) {
	key, _ := sharee2ee.GenerateKey()

	t1, err := ParseTarget("https://server.nexxserve.dev/clyp/s/shr_abc123456789#code=123-4566&k="+key, "http://127.0.0.1:8080")
	if err != nil {
		t.Fatalf("ParseTarget subpath: %v", err)
	}
	if t1.Server != "https://server.nexxserve.dev/clyp" || t1.ShareID != "shr_abc123456789" || t1.Code != "1234566" || t1.Key != key {
		t.Fatalf("unexpected parsed target: %+v", t1)
	}

	t2, err := ParseTarget("123-4566", "http://127.0.0.1:8080/")
	if err != nil {
		t.Fatalf("ParseTarget bare code: %v", err)
	}
	if t2.Server != "http://127.0.0.1:8080" || t2.Code != "1234566" || t2.Key != "" {
		t.Fatalf("unexpected bare target: %+v", t2)
	}

	for in, want := range map[string]string{
		"../../etc/passwd":  "passwd",
		`C:\evil\notes.txt`: "notes.txt",
		"clean-name.pdf":    "clean-name.pdf",
		"..\x00":            "file",
		"   ":               "file",
	} {
		if got := safeFilename(in); got != want {
			t.Errorf("safeFilename(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSendAndGetE2EERoundTripWithPIN(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()

	// Create a multi-frame binary file (> 2 * 64 KiB) to exercise multi-frame CLYPENC1 streaming.
	srcDir := t.TempDir()
	srcFile := filepath.Join(srcDir, "quarterly-report.bin")
	payload := make([]byte, sharee2ee.FrameBytes*2+7777)
	for i := range payload {
		payload[i] = byte((i*41 + 17) & 0xff)
	}
	if err := os.WriteFile(srcFile, payload, 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var sendOut, sendErr bytes.Buffer
	err := RunSend(ctx, []string{
		"--server", server.URL,
		"--pin", "9021",
		"--text", "Top secret note body",
		"--text-name", "readme.txt",
		srcFile,
	}, &sendOut, &sendErr, server.Client())
	if err != nil {
		t.Fatalf("RunSend: %v\nstderr: %s", err, sendErr.String())
	}

	linkMatch := regexp.MustCompile(`Share link:\s+(\S+)`).FindStringSubmatch(sendOut.String())
	if linkMatch == nil {
		t.Fatalf("could not find Share link in output:\n%s", sendOut.String())
	}
	shareURL := linkMatch[1]
	if !strings.Contains(shareURL, "#code=") || !strings.Contains(shareURL, "&k=") {
		t.Fatalf("expected #code= and &k= in E2EE share link, got %q", shareURL)
	}

	// Verify wrong key fails cleanly.
	wrongKey, _ := sharee2ee.GenerateKey()
	var badOut, badErr bytes.Buffer
	if err := RunGet(ctx, []string{"--pin", "9021", "--key", wrongKey, "--out", t.TempDir(), shareURL}, &badOut, &badErr, server.Client()); err == nil {
		t.Fatalf("expected error with wrong decryption key")
	}

	// Verify missing PIN fails cleanly.
	if err := RunGet(ctx, []string{"--out", t.TempDir(), shareURL}, &badOut, &badErr, server.Client()); err == nil {
		t.Fatalf("expected error when PIN is omitted")
	}

	// Full receive with correct URL (#code= + #k=) and PIN.
	outDir := t.TempDir()
	var getOut, getErr bytes.Buffer
	if err := RunGet(ctx, []string{"--pin", "9021", "--out", outDir, shareURL}, &getOut, &getErr, server.Client()); err != nil {
		t.Fatalf("RunGet: %v\nstderr: %s", err, getErr.String())
	}

	gotFile, err := os.ReadFile(filepath.Join(outDir, "quarterly-report.bin"))
	if err != nil {
		t.Fatalf("ReadFile restored file: %v", err)
	}
	if !bytes.Equal(gotFile, payload) {
		t.Fatalf("restored binary payload mismatch (len %d != %d)", len(gotFile), len(payload))
	}

	gotNote, err := os.ReadFile(filepath.Join(outDir, "readme.txt"))
	if err != nil {
		t.Fatalf("ReadFile restored note: %v", err)
	}
	if string(gotNote) != "Top secret note body" {
		t.Fatalf("restored note = %q, want %q", string(gotNote), "Top secret note body")
	}
}

func TestSendPlainAndGetByCodeToStdout(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()

	srcFile := filepath.Join(t.TempDir(), "hello.txt")
	if err := os.WriteFile(srcFile, []byte("plain stdout payload\n"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	var sendOut, sendErr bytes.Buffer
	if err := RunSend(ctx, []string{"--server", server.URL, "--plain", srcFile}, &sendOut, &sendErr, server.Client()); err != nil {
		t.Fatalf("RunSend --plain: %v", err)
	}

	codeMatch := regexp.MustCompile(`Access code:\s+([0-9-]+)`).FindStringSubmatch(sendOut.String())
	if codeMatch == nil {
		t.Fatalf("could not find Access code in output:\n%s", sendOut.String())
	}
	code := codeMatch[1]

	var getOut, getErr bytes.Buffer
	if err := RunGet(ctx, []string{"--server", server.URL, "--stdout", code}, &getOut, &getErr, server.Client()); err != nil {
		t.Fatalf("RunGet --stdout: %v\nstderr: %s", err, getErr.String())
	}
	if getOut.String() != "plain stdout payload\n" {
		t.Fatalf("stdout = %q, want %q", getOut.String(), "plain stdout payload\n")
	}
}

func TestSendFromStdinE2EE(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()

	var sendOut, sendErr bytes.Buffer
	err := RunSendWithStdin(
		ctx,
		[]string{"--server", server.URL, "--name", "dump.sql", "-"},
		strings.NewReader("SELECT 42;\n"),
		&sendOut,
		&sendErr,
		server.Client(),
	)
	if err != nil {
		t.Fatalf("RunSendWithStdin: %v\nstderr: %s", err, sendErr.String())
	}
	linkMatch := regexp.MustCompile(`Share link:\s+(\S+)`).FindStringSubmatch(sendOut.String())
	if linkMatch == nil {
		t.Fatalf("missing Share link:\n%s", sendOut.String())
	}

	outDir := t.TempDir()
	var getOut, getErr bytes.Buffer
	if err := RunGet(ctx, []string{"--out", outDir, linkMatch[1]}, &getOut, &getErr, server.Client()); err != nil {
		t.Fatalf("RunGet: %v\nstderr: %s", err, getErr.String())
	}
	got, err := os.ReadFile(filepath.Join(outDir, "dump.sql"))
	if err != nil {
		t.Fatalf("ReadFile dump.sql: %v", err)
	}
	if string(got) != "SELECT 42;\n" {
		t.Fatalf("dump.sql = %q, want %q", string(got), "SELECT 42;\n")
	}
}

type flakyPatchTransport struct {
	base   http.RoundTripper
	failed bool
}

func (f *flakyPatchTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Method == http.MethodPatch && !f.failed {
		f.failed = true
		return &http.Response{
			StatusCode: http.StatusServiceUnavailable,
			Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"unavailable","message":"transient"}}`)),
			Header:     make(http.Header),
		}, nil
	}
	return f.base.RoundTrip(req)
}

func TestSendRetriesTransientChunkFailure(t *testing.T) {
	server := newTestServer(t)
	ctx := context.Background()

	srcFile := filepath.Join(t.TempDir(), "retry.txt")
	if err := os.WriteFile(srcFile, []byte("retry payload survives transient 503"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	flaky := &flakyPatchTransport{base: server.Client().Transport}
	flakyClient := &http.Client{Transport: flaky}

	var sendOut, sendErr bytes.Buffer
	if err := RunSend(ctx, []string{"--server", server.URL, srcFile}, &sendOut, &sendErr, flakyClient); err != nil {
		t.Fatalf("RunSend with transient 503: %v\nstderr: %s", err, sendErr.String())
	}
	if !flaky.failed {
		t.Fatalf("expected flakyPatchTransport to inject one 503 failure")
	}
	linkMatch := regexp.MustCompile(`Share link:\s+(\S+)`).FindStringSubmatch(sendOut.String())
	if linkMatch == nil {
		t.Fatalf("missing Share link:\n%s", sendOut.String())
	}

	var getOut, getErr bytes.Buffer
	if err := RunGet(ctx, []string{"--stdout", linkMatch[1]}, &getOut, &getErr, server.Client()); err != nil {
		t.Fatalf("RunGet: %v", err)
	}
	if getOut.String() != "retry payload survives transient 503" {
		t.Fatalf("got %q, want %q", getOut.String(), "retry payload survives transient 503")
	}
}

func TestSendAndGetInsecureSelfSignedTLS(t *testing.T) {
	plainServer := newTestServer(t)
	tlsServer := httptest.NewTLSServer(plainServer.Config.Handler)
	t.Cleanup(tlsServer.Close)
	ctx := context.Background()

	srcFile := filepath.Join(t.TempDir(), "lan.txt")
	if err := os.WriteFile(srcFile, []byte("over self-signed LAN TLS"), 0o600); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}

	// Without --insecure, the default client must reject the self-signed cert.
	var failOut, failErr bytes.Buffer
	if err := RunSend(ctx, []string{"--server", tlsServer.URL, srcFile}, &failOut, &failErr, nil); err == nil {
		t.Fatalf("expected TLS verification error without --insecure")
	}

	// With --insecure, both send and get succeed over self-signed HTTPS.
	var sendOut, sendErr bytes.Buffer
	if err := RunSend(ctx, []string{"--server", tlsServer.URL, "--insecure", srcFile}, &sendOut, &sendErr, nil); err != nil {
		t.Fatalf("RunSend --insecure: %v\nstderr: %s", err, sendErr.String())
	}
	linkMatch := regexp.MustCompile(`Share link:\s+(\S+)`).FindStringSubmatch(sendOut.String())
	if linkMatch == nil {
		t.Fatalf("missing Share link:\n%s", sendOut.String())
	}

	var getOut, getErr bytes.Buffer
	if err := RunGet(ctx, []string{"--insecure", "--stdout", linkMatch[1]}, &getOut, &getErr, nil); err != nil {
		t.Fatalf("RunGet --insecure: %v\nstderr: %s", err, getErr.String())
	}
	if getOut.String() != "over self-signed LAN TLS" {
		t.Fatalf("got %q, want %q", getOut.String(), "over self-signed LAN TLS")
	}
}
