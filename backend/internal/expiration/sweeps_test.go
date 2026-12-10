package expiration_test

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"clyp.app/backend/internal/access"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/expiration"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/storage/filesystem"
	"clyp.app/backend/internal/uploads"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

func newActiveShare(t *testing.T, store dbpkg.Store, now time.Time) sessions.Share {
	t.Helper()

	share, err := sessions.NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now, 2*time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Create(context.Background(), share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}
	return share
}

// finalize writes a complete object through the storage contract so the sweep
// sees a real file in the object area.
func finalize(t *testing.T, objects *filesystem.Storage, key string, data []byte) {
	t.Helper()
	ctx := context.Background()

	upload, err := objects.BeginUpload(ctx, key, storage.UploadOptions{Size: int64(len(data))})
	if err != nil {
		t.Fatalf("BeginUpload(%q) error = %v", key, err)
	}
	if _, err := objects.WriteChunk(ctx, upload, 0, bytes.NewReader(data), int64(len(data))); err != nil {
		t.Fatalf("WriteChunk(%q) error = %v", key, err)
	}
	if _, err := objects.CompleteUpload(ctx, upload); err != nil {
		t.Fatalf("CompleteUpload(%q) error = %v", key, err)
	}
}

func TestSweepAbortsAbandonedUploads(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	objects, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatalf("filesystem.New() error = %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)

	objectStore := func() time.Time { return now }
	shareService := shares.NewService(store, shares.Limits{
		DefaultLifetime: 2 * time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
	}, objectStore, shares.WithObjectStorage(objects))
	created, err := shareService.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	uploadService := uploadservice.NewService(store, objects, uploadservice.Limits{
		DefaultLifetime:      2 * time.Hour,
		MaxLifetime:          24 * time.Hour,
		MaxFileSize:          1 << 20,
		MaxShareSize:         1 << 30,
		MaxFilesPerShare:     2,
		MaxConcurrentUploads: 8,
	}, objectStore)

	first, err := uploadService.Create(ctx, created.Share.ID, uploadservice.CreateInput{Name: "a.bin", Size: 4})
	if err != nil {
		t.Fatalf("Create(first upload) error = %v", err)
	}
	second, err := uploadService.Create(ctx, created.Share.ID, uploadservice.CreateInput{Name: "b.bin", Size: 4})
	if err != nil {
		t.Fatalf("Create(second upload) error = %v", err)
	}
	// Abandoned uploads hold quota from creation, so the share is full.
	if _, err := uploadService.Create(ctx, created.Share.ID, uploadservice.CreateInput{Name: "c.bin", Size: 4}); !errors.Is(err, uploadservice.ErrTooManyFiles) {
		t.Fatalf("Create(third upload) error = %v, want ErrTooManyFiles", err)
	}

	// Sweep inside the share's upload window so the pending-share sweep does not
	// cancel the share; the uploads themselves are past their abandon deadline.
	later := now.Add(30 * time.Minute)
	runner := expiration.NewRunner(store, func() time.Time { return later },
		expiration.WithObjectStorage(objects),
		expiration.WithAbandonedAfter(15*time.Minute),
	)
	stats, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stats.AbortedUploads != 2 {
		t.Errorf("AbortedUploads = %d, want 2", stats.AbortedUploads)
	}

	for _, upload := range []uploads.Upload{first, second} {
		stored, err := store.Uploads().GetByID(ctx, upload.ID)
		if err != nil {
			t.Fatalf("GetByID(%q) error = %v", upload.ID, err)
		}
		if stored.Status != uploads.StatusAborted {
			t.Errorf("upload %q status = %q, want ABORTED", upload.ID, stored.Status)
		}
		if _, err := objects.ResumeUpload(ctx, upload.ID); !errors.Is(err, storage.ErrUploadNotFound) {
			t.Errorf("ResumeUpload(%q) error = %v, want the temporary data removed", upload.ID, err)
		}
	}

	// Aborting releases the quota the uploads held. The probe upload is created at
	// the sweep time so it is not itself stale.
	freshUploads := uploadservice.NewService(store, objects, uploadservice.Limits{
		DefaultLifetime:      2 * time.Hour,
		MaxLifetime:          24 * time.Hour,
		MaxFileSize:          1 << 20,
		MaxShareSize:         1 << 30,
		MaxFilesPerShare:     2,
		MaxConcurrentUploads: 8,
	}, func() time.Time { return later })
	if _, err := freshUploads.Create(ctx, created.Share.ID, uploadservice.CreateInput{Name: "c.bin", Size: 4}); err != nil {
		t.Errorf("Create() after sweep error = %v, want quota released", err)
	}

	repeat, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run(again) error = %v", err)
	}
	if repeat != (expiration.Stats{}) {
		t.Errorf("Run(again) stats = %+v, want no changes", repeat)
	}
}

func TestSweepDeletesExpiredCodes(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)
	share := newActiveShare(t, store, now)

	expired := access.Code{
		ID:         "cod_expired",
		ShareID:    share.ID,
		KeyVersion: 1,
		LookupHash: "hash-expired",
		CreatedAt:  now.Add(-20 * time.Minute),
		ExpiresAt:  now.Add(-10 * time.Minute),
	}
	active := access.Code{
		ID:         "cod_active",
		ShareID:    share.ID,
		KeyVersion: 1,
		LookupHash: "hash-active",
		CreatedAt:  now,
		ExpiresAt:  now.Add(10 * time.Minute),
	}
	for _, code := range []access.Code{expired, active} {
		if err := store.Access().CreateCode(ctx, code); err != nil {
			t.Fatalf("CreateCode(%q) error = %v", code.ID, err)
		}
	}
	request := access.Request{
		ID:        "req_open",
		ShareID:   share.ID,
		CodeID:    expired.ID,
		Status:    access.RequestPending,
		CreatedAt: now.Add(-5 * time.Minute),
		ExpiresAt: now.Add(5 * time.Minute),
	}
	if err := store.Access().CreateRequest(ctx, request); err != nil {
		t.Fatalf("CreateRequest() error = %v", err)
	}

	runner := expiration.NewRunner(store, func() time.Time { return now })
	stats, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stats.DeletedCodes != 1 {
		t.Errorf("DeletedCodes = %d, want 1", stats.DeletedCodes)
	}
	if _, err := store.Access().GetCodeByID(ctx, expired.ID); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("GetCodeByID(expired) error = %v, want ErrNotFound", err)
	}
	if _, err := store.Access().GetRequestByID(ctx, request.ID); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("GetRequestByID() error = %v, want the request to cascade", err)
	}
	if _, err := store.Access().GetCodeByID(ctx, active.ID); err != nil {
		t.Errorf("GetCodeByID(active) error = %v, want the code retained", err)
	}

	repeat, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run(again) error = %v", err)
	}
	if repeat != (expiration.Stats{}) {
		t.Errorf("Run(again) stats = %+v, want no changes", repeat)
	}
}

func TestSweepDeletesOrphanedObjects(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	root := t.TempDir()
	objects, err := filesystem.New(root)
	if err != nil {
		t.Fatalf("filesystem.New() error = %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	share := newActiveShare(t, store, now)

	referencedKey := share.ID + "/keep"
	finalize(t, objects, referencedKey, []byte("keep"))
	finalize(t, objects, share.ID+"/orphan", []byte("orphan"))
	finalize(t, objects, share.ID+"/fresh", []byte("fresh"))

	// An in-progress upload session still references its key.
	if err := store.Uploads().Create(ctx, uploads.Upload{
		ID:          "upl_keep",
		ShareID:     share.ID,
		Name:        "keep.bin",
		ContentType: "application/octet-stream",
		Size:        4,
		StorageKey:  referencedKey,
		Status:      uploads.StatusInProgress,
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("Uploads().Create() error = %v", err)
	}

	// Age the referenced and orphaned objects past the grace window; leave the
	// freshly finalized one alone.
	old := time.Now().Add(-2 * time.Hour)
	for _, key := range []string{referencedKey, share.ID + "/orphan"} {
		path := filepath.Join(root, "objects", filepath.FromSlash(key))
		if err := os.Chtimes(path, old, old); err != nil {
			t.Fatalf("Chtimes(%q) error = %v", key, err)
		}
	}

	runner := expiration.NewRunner(store, time.Now,
		expiration.WithObjectStorage(objects),
		expiration.WithOrphanGrace(time.Hour),
	)
	stats, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stats.DeletedObjects != 1 {
		t.Errorf("DeletedObjects = %d, want 1", stats.DeletedObjects)
	}
	if _, err := objects.Stat(ctx, share.ID+"/orphan"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat(orphan) error = %v, want the object deleted", err)
	}
	if _, err := objects.Stat(ctx, referencedKey); err != nil {
		t.Errorf("Stat(referenced) error = %v, want the object retained", err)
	}
	if _, err := objects.Stat(ctx, share.ID+"/fresh"); err != nil {
		t.Errorf("Stat(fresh) error = %v, want the object retained inside the grace window", err)
	}

	repeat, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run(again) error = %v", err)
	}
	if repeat != (expiration.Stats{}) {
		t.Errorf("Run(again) stats = %+v, want no changes", repeat)
	}
}

func TestSweepRetriesFailedDeletions(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	objects, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatalf("filesystem.New() error = %v", err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)

	shareService := shares.NewService(store, shares.Limits{
		DefaultLifetime: 2 * time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
	}, func() time.Time { return now }, shares.WithObjectStorage(objects))
	created, err := shareService.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	active := created.Share
	expectedVersion := active.Version
	if err := active.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := active.Activate(now, 2*time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Update(ctx, active, expectedVersion); err != nil {
		t.Fatalf("Shares().Update() error = %v", err)
	}

	item, err := sessions.NewFileItem(active.ID, "doc.bin", "application/octet-stream", active.ID+"/doc", 3, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	if err := store.Items().Create(ctx, item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	finalize(t, objects, active.ID+"/doc", []byte("abc"))

	// Reproduce a purge that stopped after marking the share DELETED.
	deleted := active
	expectedVersion = deleted.Version
	if err := deleted.Delete(now); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if err := store.Shares().Update(ctx, deleted, expectedVersion); err != nil {
		t.Fatalf("Shares().Update(deleted) error = %v", err)
	}

	runner := expiration.NewRunner(store, func() time.Time { return now },
		expiration.WithObjectStorage(objects),
		expiration.WithPurger(shareService),
	)
	stats, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stats.RetriedDeletions != 1 {
		t.Errorf("RetriedDeletions = %d, want 1", stats.RetriedDeletions)
	}

	items, err := store.Items().ListByShare(ctx, active.ID)
	if err != nil {
		t.Fatalf("ListByShare() error = %v", err)
	}
	if len(items) != 0 {
		t.Errorf("items after retry = %d, want 0", len(items))
	}
	if _, err := objects.Stat(ctx, active.ID+"/doc"); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat(doc) error = %v, want the object deleted", err)
	}
	persisted, err := store.Shares().GetByID(ctx, active.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if persisted.Status != sessions.StatusDeleted {
		t.Errorf("share status = %q, want DELETED", persisted.Status)
	}

	repeat, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run(again) error = %v", err)
	}
	if repeat != (expiration.Stats{}) {
		t.Errorf("Run(again) stats = %+v, want no changes", repeat)
	}
}

func TestSweepPurgesExpiredShareObjects(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	objects, err := filesystem.New(t.TempDir())
	if err != nil {
		t.Fatalf("filesystem.New() error = %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	share := newActiveShare(t, store, now.Add(-3*time.Hour))

	key := share.ID + "/object"
	item, err := sessions.NewFileItem(share.ID, "doc.bin", "application/octet-stream", key, 3, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	if err := store.Items().Create(ctx, item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	finalize(t, objects, key, []byte("doc"))

	shareService := shares.NewService(store, shares.Limits{
		DefaultLifetime: 2 * time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
	}, func() time.Time { return now }, shares.WithObjectStorage(objects))
	runner := expiration.NewRunner(store, func() time.Time { return now },
		expiration.WithObjectStorage(objects),
		expiration.WithPurger(shareService),
	)

	stats, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}
	if stats.ExpiredShares != 1 || stats.PurgedExpiredShares != 1 {
		t.Fatalf("Run() stats = %+v, want one expired and purged share", stats)
	}
	if stats.RetriedDeletions != 0 {
		t.Errorf("RetriedDeletions = %d, want 0 for a first expiry purge", stats.RetriedDeletions)
	}
	if _, err := objects.Stat(ctx, key); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat(expired object) error = %v, want object deleted", err)
	}
	items, err := store.Items().ListByShare(ctx, share.ID)
	if err != nil {
		t.Fatalf("Items().ListByShare() error = %v", err)
	}
	if len(items) != 0 {
		t.Errorf("items after expiry purge = %d, want 0", len(items))
	}
	persisted, err := store.Shares().GetByID(ctx, share.ID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	if persisted.Status != sessions.StatusDeleted {
		t.Errorf("share status = %q, want DELETED", persisted.Status)
	}
}
