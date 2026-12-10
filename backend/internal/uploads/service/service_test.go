package service_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"clyp.app/backend/internal/capabilities"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/downloads"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/storage/filesystem"
	transferservice "clyp.app/backend/internal/transfers"
	"clyp.app/backend/internal/uploads"
	"clyp.app/backend/internal/uploads/service"
)

type fixture struct {
	store   *sqlitedb.Store
	storage *filesystem.Storage
	shares  *shares.Service
	uploads *service.Service
	now     time.Time
}

func newFixture(t *testing.T) *fixture {
	t.Helper()

	return newFixtureWith(t, service.Limits{
		DefaultLifetime:      2 * time.Hour,
		MaxLifetime:          24 * time.Hour,
		MaxFileSize:          1 << 20,
		MaxShareSize:         1 << 20,
		MaxFilesPerShare:     3,
		MaxConcurrentUploads: 2,
	})
}

func newFixtureWith(t *testing.T, limits service.Limits) *fixture {
	t.Helper()

	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	objectStorage, err := filesystem.New(filepath.Join(t.TempDir(), "data"))
	if err != nil {
		t.Fatalf("filesystem.New() error = %v", err)
	}

	f := &fixture{
		store:   store,
		storage: objectStorage,
		now:     time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC),
	}
	clock := func() time.Time { return f.now }

	f.shares = shares.NewService(store, shares.Limits{
		DefaultLifetime: 2 * time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
	}, clock)
	f.uploads = service.NewService(store, objectStorage, limits, clock)
	return f
}

func (f *fixture) createShare(t *testing.T, lifetime time.Duration) shares.CreateResult {
	t.Helper()

	result, err := f.shares.Create(context.Background(), shares.CreateInput{Lifetime: lifetime})
	if err != nil {
		t.Fatalf("shares.Create() error = %v", err)
	}
	return result
}

func (f *fixture) write(t *testing.T, uploadID string, offset int64, content string) uploads.Upload {
	t.Helper()

	updated, err := f.uploads.WriteChunk(context.Background(), uploadID, offset, bytes.NewBufferString(content), int64(len(content)))
	if err != nil {
		t.Fatalf("WriteChunk() error = %v", err)
	}
	return updated
}

func TestCreateFallbackReusesOneUploadAndMovesReservation(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	share := f.createShare(t, time.Hour)
	expectedVersion := share.Share.Version
	if err := share.Share.BeginUploading(f.now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Share.Activate(f.now, time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := f.store.Shares().Update(ctx, share.Share, expectedVersion); err != nil {
		t.Fatalf("Shares().Update() error = %v", err)
	}

	owner, err := capabilities.Issue(
		share.Share.ID, capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite},
		f.now.Add(-time.Minute), *share.Share.ExpiresAt, nil,
	)
	if err != nil {
		t.Fatalf("Issue(owner) error = %v", err)
	}
	recipient, err := capabilities.Issue(
		share.Share.ID, capabilities.KindRecipient,
		[]capabilities.Permission{capabilities.PermissionDownload},
		f.now.Add(-time.Minute), *share.Share.ExpiresAt, nil,
	)
	if err != nil {
		t.Fatalf("Issue(recipient) error = %v", err)
	}
	if err := f.store.Capabilities().Create(ctx, owner.Capability); err != nil {
		t.Fatalf("Create(owner) error = %v", err)
	}
	if err := f.store.Capabilities().Create(ctx, recipient.Capability); err != nil {
		t.Fatalf("Create(recipient) error = %v", err)
	}

	session, err := transferservice.NewSession(
		share.Share.ID, transferservice.RouteHybrid, f.now, f.now.Add(5*time.Minute),
		sessions.FileMetadata{
			Name: "fallback.bin", ContentType: "application/octet-stream", Size: 5,
			SHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		},
	)
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	session.OwnerCapabilityID = owner.Capability.ID
	session.RecipientCapabilityID = recipient.Capability.ID
	session.State = transferservice.StateFallback
	session.UpdatedAt = f.now

	reservations := downloadservice.NewService(f.store, f.storage, downloadservice.Limits{
		MaxConcurrent: 5,
		LeaseLifetime: time.Minute,
	}, func() time.Time { return f.now })
	transferService := transferservice.NewService(
		f.store, transferservice.Limits{}, func() time.Time { return f.now }, reservations,
	)
	if err := transferService.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if _, created, err := reservations.ReserveDirect(
		ctx, share.Share.ID, session.ID, recipient.Capability.ID, session.ExpiresAt,
	); err != nil || !created {
		t.Fatalf("ReserveDirect() created=%v error=%v", created, err)
	}

	originalNow := f.now
	f.now = originalNow.Add(3 * time.Minute)
	if _, err := f.uploads.CreateFallback(ctx, share.Share.ID, session.ID, owner.Capability.ID, service.CreateInput{
		Name: "fallback.bin", Size: 5, ContentType: "application/octet-stream",
	}); !errors.Is(err, service.ErrFallbackDeadlineExceeded) {
		t.Fatalf("CreateFallback(after fallback deadline) error = %v, want ErrFallbackDeadlineExceeded", err)
	}
	f.now = originalNow

	first, err := f.uploads.CreateFallback(ctx, share.Share.ID, session.ID, owner.Capability.ID, service.CreateInput{
		Name: "fallback.bin", Size: 5, ContentType: "application/octet-stream",
	})
	if err != nil {
		t.Fatalf("CreateFallback() error = %v", err)
	}
	second, err := f.uploads.CreateFallback(ctx, share.Share.ID, session.ID, owner.Capability.ID, service.CreateInput{
		Name: "fallback.bin", Size: 5, ContentType: "application/octet-stream",
	})
	if err != nil {
		t.Fatalf("CreateFallback(retry) error = %v", err)
	}
	if first.ID != second.ID {
		t.Fatalf("fallback upload retry ID = %q, want %q", second.ID, first.ID)
	}

	reservation, err := f.store.Downloads().GetByTransferID(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetByTransferID() error = %v", err)
	}
	if reservation.Route != downloads.RouteServer || reservation.Status != downloads.StatusActive ||
		reservation.TransferID != session.ID {
		t.Fatalf("fallback reservation = %+v", reservation)
	}
	persisted, err := f.store.Transfers().GetSessionByID(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetSessionByID() error = %v", err)
	}
	if persisted.FallbackUploadID != first.ID {
		t.Fatalf("FallbackUploadID = %q, want %q", persisted.FallbackUploadID, first.ID)
	}
}

func TestCreateUpload(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)

	upload, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{
		Name:        "report.pdf",
		Size:        11,
		ContentType: "application/pdf",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if upload.ID == "" || upload.Status != uploads.StatusInProgress {
		t.Fatalf("Create() = %+v, want in-progress upload", upload)
	}
	if upload.Offset != 0 || upload.Size != 11 {
		t.Errorf("Create() offset/size = %d/%d, want 0/11", upload.Offset, upload.Size)
	}
	if upload.StorageKey == "" || upload.StorageKey == "report.pdf" {
		t.Errorf("StorageKey = %q, want generated key", upload.StorageKey)
	}

	got, err := f.uploads.Get(context.Background(), upload.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.Name != "report.pdf" || got.ContentType != "application/pdf" {
		t.Errorf("Get() = %+v, want stored metadata", got)
	}

	stored, err := f.store.Uploads().GetByID(context.Background(), upload.ID)
	if err != nil {
		t.Fatalf("repository GetByID() error = %v", err)
	}
	if stored.ShareID != share.Share.ID {
		t.Errorf("stored ShareID = %q, want %q", stored.ShareID, share.Share.ID)
	}
}

func TestCreateUploadRejectsInvalidMetadata(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	ctx := context.Background()

	if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "  ", Size: 1}); !errors.Is(err, service.ErrInvalidName) {
		t.Errorf("Create(empty name) error = %v, want ErrInvalidName", err)
	}
	if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "a", Size: -1}); !errors.Is(err, service.ErrInvalidSize) {
		t.Errorf("Create(negative size) error = %v, want ErrInvalidSize", err)
	}
	if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "a", Size: 1 << 21}); !errors.Is(err, service.ErrFileTooLarge) {
		t.Errorf("Create(too large) error = %v, want ErrFileTooLarge", err)
	}
}

func TestWriteChunkAdvancesOffset(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	upload, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{Name: "a.txt", Size: 10})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := f.uploads.WriteChunk(context.Background(), upload.ID, 1, bytes.NewBufferString("hello"), 5); !errors.Is(err, service.ErrOffsetMismatch) {
		t.Errorf("WriteChunk(wrong offset) error = %v, want ErrOffsetMismatch", err)
	}

	upload = f.write(t, upload.ID, 0, "hello")
	if upload.Offset != 5 {
		t.Errorf("Offset = %d, want 5", upload.Offset)
	}

	if _, err := f.uploads.WriteChunk(context.Background(), upload.ID, 5, bytes.NewBufferString("world!!"), 7); !errors.Is(err, service.ErrChunkTooLarge) {
		t.Errorf("WriteChunk(too large) error = %v, want ErrChunkTooLarge", err)
	}

	upload = f.write(t, upload.ID, 5, "world")
	if upload.Offset != 10 {
		t.Errorf("Offset = %d, want 10", upload.Offset)
	}

	got, err := f.uploads.Get(context.Background(), upload.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	if got.Offset != 10 {
		t.Errorf("Get().Offset = %d, want 10", got.Offset)
	}
}

func TestCompleteUploadActivatesShare(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 30*time.Minute)
	upload, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{
		Name:        "hello.txt",
		Size:        11,
		ContentType: "text/plain",
	})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	f.write(t, upload.ID, 0, "hello world")

	result, err := f.uploads.Complete(context.Background(), upload.ID)
	if err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if result.Upload.Status != uploads.StatusCompleted {
		t.Errorf("Upload.Status = %q, want COMPLETED", result.Upload.Status)
	}
	if result.Item.Kind != sessions.ItemKindFile || result.Item.Size != 11 || result.Item.Name != "hello.txt" {
		t.Errorf("Item = %+v, want finalized file item", result.Item)
	}
	if result.Share.Status != sessions.StatusActive {
		t.Errorf("Share.Status = %q, want ACTIVE", result.Share.Status)
	}
	wantExpiry := f.now.Add(30 * time.Minute)
	if result.Share.ExpiresAt == nil || !result.Share.ExpiresAt.Equal(wantExpiry) {
		t.Errorf("Share.ExpiresAt = %v, want %v", result.Share.ExpiresAt, wantExpiry)
	}

	reader, err := f.storage.Get(context.Background(), result.Item.StorageKey)
	if err != nil {
		t.Fatalf("storage.Get() error = %v", err)
	}
	defer reader.Close()
	content, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("ReadAll() error = %v", err)
	}
	if string(content) != "hello world" {
		t.Errorf("stored content = %q, want %q", content, "hello world")
	}

	again, err := f.uploads.Complete(context.Background(), upload.ID)
	if err != nil {
		t.Fatalf("Complete(repeated) error = %v", err)
	}
	if again.Item.ID != result.Item.ID {
		t.Errorf("Complete(repeated) item = %q, want %q", again.Item.ID, result.Item.ID)
	}
}

func TestConcurrentCompletionsActivateShareOnce(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 30*time.Minute)
	ctx := context.Background()

	const count = 2
	uploadsToComplete := make([]uploads.Upload, 0, count)
	for i := 0; i < count; i++ {
		upload, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{
			Name: "file",
			Size: 5,
		})
		if err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
		f.write(t, upload.ID, 0, "hello")
		uploadsToComplete = append(uploadsToComplete, upload)
	}

	errs := make(chan error, count)
	start := make(chan struct{})
	for _, upload := range uploadsToComplete {
		upload := upload
		go func() {
			<-start
			_, err := f.uploads.Complete(ctx, upload.ID)
			errs <- err
		}()
	}
	close(start)

	for i := 0; i < count; i++ {
		if err := <-errs; err != nil {
			t.Errorf("Complete() error = %v", err)
		}
	}

	items, err := f.store.Items().ListByShare(ctx, share.Share.ID)
	if err != nil {
		t.Fatalf("ListByShare() error = %v", err)
	}
	if len(items) != count {
		t.Errorf("len(items) = %d, want %d", len(items), count)
	}

	current, err := f.store.Shares().GetByID(ctx, share.Share.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if current.Status != sessions.StatusActive {
		t.Errorf("Share.Status = %q, want ACTIVE", current.Status)
	}
}

func TestCompleteUploadRejectsIncomplete(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	upload, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{Name: "a.txt", Size: 10})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	f.write(t, upload.ID, 0, "hello")

	if _, err := f.uploads.Complete(context.Background(), upload.ID); !errors.Is(err, service.ErrUploadIncomplete) {
		t.Errorf("Complete(incomplete) error = %v, want ErrUploadIncomplete", err)
	}

	current, err := f.store.Shares().GetByID(context.Background(), share.Share.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if current.Status != sessions.StatusCreated {
		t.Errorf("Share.Status = %q, want CREATED", current.Status)
	}
}

func TestAbortUpload(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	upload, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{Name: "a.txt", Size: 4})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	aborted, err := f.uploads.Abort(context.Background(), upload.ID)
	if err != nil {
		t.Fatalf("Abort() error = %v", err)
	}
	if aborted.Status != uploads.StatusAborted {
		t.Errorf("Status = %q, want ABORTED", aborted.Status)
	}
	if _, err := f.storage.ResumeUpload(context.Background(), upload.ID); !errors.Is(err, storage.ErrUploadNotFound) {
		t.Errorf("ResumeUpload() after abort error = %v, want ErrUploadNotFound", err)
	}
	if _, err := f.uploads.Abort(context.Background(), upload.ID); err != nil {
		t.Errorf("Abort(repeated) error = %v, want nil", err)
	}
	if _, err := f.uploads.WriteChunk(context.Background(), upload.ID, 0, bytes.NewBufferString("x"), 1); !errors.Is(err, service.ErrUploadAborted) {
		t.Errorf("WriteChunk(aborted) error = %v, want ErrUploadAborted", err)
	}
	if _, err := f.uploads.Complete(context.Background(), upload.ID); !errors.Is(err, service.ErrUploadAborted) {
		t.Errorf("Complete(aborted) error = %v, want ErrUploadAborted", err)
	}
}

func TestUploadQuotasAndLimits(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	ctx := context.Background()

	for i := 0; i < 2; i++ {
		if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "in-progress", Size: 1}); err != nil {
			t.Fatalf("Create(%d) error = %v", i, err)
		}
	}
	if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "too many concurrent", Size: 1}); !errors.Is(err, service.ErrTooManyConcurrentUploads) {
		t.Errorf("Create(concurrent) error = %v, want ErrTooManyConcurrentUploads", err)
	}

	other := f.createShare(t, 0)
	if _, err := f.uploads.Create(ctx, other.Share.ID, service.CreateInput{Name: "a", Size: 1 << 20}); err != nil {
		t.Fatalf("Create(first large) error = %v", err)
	}
	if _, err := f.uploads.Create(ctx, other.Share.ID, service.CreateInput{Name: "b", Size: 1}); !errors.Is(err, service.ErrShareQuotaExceeded) {
		t.Errorf("Create(quota) error = %v, want ErrShareQuotaExceeded", err)
	}
}

func TestUploadWindowExpires(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	f.now = f.now.Add(2 * time.Hour)

	if _, err := f.uploads.Create(context.Background(), share.Share.ID, service.CreateInput{Name: "a", Size: 1}); !errors.Is(err, service.ErrUploadWindowClosed) {
		t.Errorf("Create(after window) error = %v, want ErrUploadWindowClosed", err)
	}
}

func TestUploadRejectsClosedShare(t *testing.T) {
	f := newFixture(t)
	share := f.createShare(t, 0)
	ctx := context.Background()

	if _, err := f.shares.Close(ctx, share.Share.ID); err == nil {
		t.Fatal("Close(pending share) error = nil, want invalid transition")
	}
	if err := f.store.Shares().Update(ctx, func() sessions.Share {
		s := share.Share
		s.Status = sessions.StatusRevoked
		return s
	}(), share.Share.Version); err != nil {
		t.Fatalf("Update(revoke) error = %v", err)
	}

	if _, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "a", Size: 1}); !errors.Is(err, service.ErrShareClosed) {
		t.Errorf("Create(revoked share) error = %v, want ErrShareClosed", err)
	}
}
