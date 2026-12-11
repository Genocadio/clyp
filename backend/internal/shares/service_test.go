package shares_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/uploads"
)

type fakeObjectStorage struct {
	deleted []string
	aborted []string
	err     error
}

func (f *fakeObjectStorage) Delete(_ context.Context, key string) error {
	if f.err != nil {
		return f.err
	}
	f.deleted = append(f.deleted, key)
	return nil
}

func (f *fakeObjectStorage) AbortUpload(_ context.Context, upload storage.UploadHandle) error {
	if f.err != nil {
		return f.err
	}
	f.aborted = append(f.aborted, upload.ID)
	return nil
}

func newService(t *testing.T, now time.Time, options ...shares.Option) (*shares.Service, dbpkg.Store) {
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

	service := shares.NewService(store, shares.Limits{
		DefaultLifetime: 2 * time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
	}, func() time.Time { return now }, options...)

	return service, store
}

func TestCreateShare(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)

	result, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if result.Share.ID == "" {
		t.Error("Create().Share.ID is empty")
	}
	if result.Share.Status != sessions.StatusCreated {
		t.Errorf("Share.Status = %q, want CREATED", result.Share.Status)
	}
	if result.ManagementToken == "" {
		t.Fatal("Create().ManagementToken is empty")
	}
	if result.ManagementToken[:len(capabilities.TokenPrefix)] != capabilities.TokenPrefix {
		t.Errorf("ManagementToken = %q, want %q prefix", result.ManagementToken, capabilities.TokenPrefix)
	}

	capability, err := store.Capabilities().GetByTokenHash(context.Background(), capabilities.HashToken(result.ManagementToken))
	if err != nil {
		t.Fatalf("GetByTokenHash() error = %v", err)
	}
	if capability.ShareID != result.Share.ID {
		t.Errorf("capability ShareID = %q, want %q", capability.ShareID, result.Share.ID)
	}
	if capability.Kind != capabilities.KindManagement {
		t.Errorf("capability Kind = %q, want %q", capability.Kind, capabilities.KindManagement)
	}
	if !result.ManagementTokenExpiresAt.Equal(capability.ExpiresAt) {
		t.Errorf("ManagementTokenExpiresAt = %s, want %s", result.ManagementTokenExpiresAt, capability.ExpiresAt)
	}
	payload := fmt.Sprintf(
		"clyp-management-recovery-v1\n%s\n%s\n%s",
		result.Share.ID,
		result.ManagementToken,
		capability.ExpiresAt.UTC().Format(time.RFC3339Nano),
	)
	wantHash := sha256.Sum256([]byte(payload))
	if result.RecoveryHash != hex.EncodeToString(wantHash[:]) {
		t.Errorf("RecoveryHash = %q, want %q", result.RecoveryHash, hex.EncodeToString(wantHash[:]))
	}
	if !capability.Has(capabilities.PermissionManage) {
		t.Error("management capability does not grant manage")
	}
	if !capability.Has(capabilities.PermissionClose) {
		t.Error("management capability does not grant close")
	}
}

func TestCreateShareRejectsLifetimeAboveMaximum(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, _ := newService(t, now)

	_, err := service.Create(context.Background(), shares.CreateInput{Lifetime: 25 * time.Hour})
	if !errors.Is(err, shares.ErrInvalidLifetime) {
		t.Errorf("Create() error = %v, want ErrInvalidLifetime", err)
	}
}

func TestCreateShareAcceptsMaximumLifetime(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, _ := newService(t, now)

	if _, err := service.Create(context.Background(), shares.CreateInput{Lifetime: 24 * time.Hour}); err != nil {
		t.Errorf("Create(max lifetime) error = %v", err)
	}
}

func TestDeleteItemRemovesObjectAndMetadata(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	objectStorage := &fakeObjectStorage{}
	service, store := newService(t, now, shares.WithObjectStorage(objectStorage))
	created, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activateShare(t, store, created.Share, now)
	item, err := sessions.NewFileItem(active.ID, "report.pdf", "application/pdf", "shares/test/report.pdf", 1024, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	if err := store.Items().Create(context.Background(), item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}

	if err := service.DeleteItem(context.Background(), active.ID, item.ID); err != nil {
		t.Fatalf("DeleteItem() error = %v", err)
	}
	if len(objectStorage.deleted) != 1 || objectStorage.deleted[0] != item.StorageKey {
		t.Errorf("deleted objects = %v, want [%q]", objectStorage.deleted, item.StorageKey)
	}
	if _, err := store.Items().GetByID(context.Background(), item.ID); !errors.Is(err, sessions.ErrItemNotFound) {
		t.Errorf("Items().GetByID() after deletion error = %v, want ErrItemNotFound", err)
	}
}

func TestDeleteItemRejectsItemsFromAnotherShare(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)
	owner, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create(owner) error = %v", err)
	}
	other, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create(other) error = %v", err)
	}
	active := activateShare(t, store, owner.Share, now)
	otherActive := activateShare(t, store, other.Share, now)
	item, err := sessions.NewTextItem(active.ID, "note.txt", "hello", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if err := store.Items().Create(context.Background(), item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}

	if err := service.DeleteItem(context.Background(), otherActive.ID, item.ID); !errors.Is(err, sessions.ErrItemNotFound) {
		t.Errorf("DeleteItem(other share) error = %v, want ErrItemNotFound", err)
	}
	if _, err := store.Items().GetByID(context.Background(), item.ID); err != nil {
		t.Errorf("item after rejected delete error = %v, want nil", err)
	}
}

func activateShare(t *testing.T, store dbpkg.Store, share sessions.Share, now time.Time) sessions.Share {
	t.Helper()

	expectedVersion := share.Version
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now, 2*time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Update(context.Background(), share, expectedVersion); err != nil {
		t.Fatalf("Shares().Update() error = %v", err)
	}
	return share
}

func TestUpdateShareMetadata(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)

	result, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	lifetime := 30 * time.Minute
	updated, err := service.Update(context.Background(), result.Share.ID, shares.UpdateInput{Lifetime: &lifetime})
	if err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	if updated.RequestedLifetime != lifetime {
		t.Errorf("RequestedLifetime = %v, want %v", updated.RequestedLifetime, lifetime)
	}
	if updated.Version != result.Share.Version+1 {
		t.Errorf("Version = %d, want %d", updated.Version, result.Share.Version+1)
	}

	persisted, err := store.Shares().GetByID(context.Background(), result.Share.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if persisted.RequestedLifetime != lifetime {
		t.Errorf("persisted RequestedLifetime = %v, want %v", persisted.RequestedLifetime, lifetime)
	}
}

func TestUpdateShareMetadataRejectsInvalidLifetime(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)

	result, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	tooLong := 25 * time.Hour
	zero := time.Duration(0)
	for name, lifetime := range map[string]time.Duration{
		"zero":     zero,
		"negative": -time.Minute,
		"too long": tooLong,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := service.Update(context.Background(), result.Share.ID, shares.UpdateInput{Lifetime: &lifetime})
			if !errors.Is(err, shares.ErrInvalidLifetime) {
				t.Errorf("Update() error = %v, want ErrInvalidLifetime", err)
			}
		})
	}

	if _, err := service.Update(context.Background(), result.Share.ID, shares.UpdateInput{}); !errors.Is(err, shares.ErrInvalidLifetime) {
		t.Errorf("Update(no fields) error = %v, want ErrInvalidLifetime", err)
	}

	active := activateShare(t, store, result.Share, now)
	validLifetime := 30 * time.Minute
	if _, err := service.Update(context.Background(), active.ID, shares.UpdateInput{Lifetime: &validLifetime}); !errors.Is(err, sessions.ErrInvalidTransition) {
		t.Errorf("Update(active) error = %v, want ErrInvalidTransition", err)
	}
}

func TestListShareItems(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)

	result, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	if _, err := service.ListItems(context.Background(), result.Share.ID); !errors.Is(err, shares.ErrContentUnavailable) {
		t.Errorf("ListItems(pending) error = %v, want ErrContentUnavailable", err)
	}

	active := activateShare(t, store, result.Share, now)
	item, err := sessions.NewTextItem(active.ID, "note.txt", "hello", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if err := store.Items().Create(context.Background(), item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}

	items, err := service.ListItems(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("ListItems() error = %v", err)
	}
	if len(items) != 1 || items[0].ID != item.ID {
		t.Fatalf("ListItems() = %+v, want item %q", items, item.ID)
	}
}

func TestDeleteShareRemovesContent(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	objects := &fakeObjectStorage{}
	service, store := newService(t, now, shares.WithObjectStorage(objects))

	result, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activateShare(t, store, result.Share, now)

	fileItem, err := sessions.NewFileItem(active.ID, "report.pdf", "application/pdf", active.ID+"/obj_file", 9, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	textItem, err := sessions.NewTextItem(active.ID, "note.txt", "hello", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	for _, item := range []sessions.Item{fileItem, textItem} {
		if err := store.Items().Create(context.Background(), item); err != nil {
			t.Fatalf("Items().Create() error = %v", err)
		}
	}

	uploadID, err := id.New("upl")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	inProgress := uploads.Upload{
		ID:          uploadID,
		ShareID:     active.ID,
		Name:        "pending.bin",
		ContentType: "application/octet-stream",
		Size:        4,
		StorageKey:  active.ID + "/obj_pending",
		Status:      uploads.StatusInProgress,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := store.Uploads().Create(context.Background(), inProgress); err != nil {
		t.Fatalf("Uploads().Create() error = %v", err)
	}

	completedID, err := id.New("upl")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	completed := now
	completedUpload := uploads.Upload{
		ID:          completedID,
		ShareID:     active.ID,
		Name:        fileItem.Name,
		ContentType: fileItem.ContentType,
		Size:        fileItem.Size,
		Offset:      fileItem.Size,
		StorageKey:  fileItem.StorageKey,
		Status:      uploads.StatusCompleted,
		ItemID:      fileItem.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
		CompletedAt: &completed,
	}
	if err := store.Uploads().Create(context.Background(), completedUpload); err != nil {
		t.Fatalf("Uploads().Create(completed) error = %v", err)
	}

	deleted, err := service.Delete(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	if deleted.Status != sessions.StatusDeleted {
		t.Errorf("Delete() status = %q, want DELETED", deleted.Status)
	}
	if deleted.TerminatedAt == nil {
		t.Error("Delete() TerminatedAt is nil")
	}
	if deleted.Accessible(now) {
		t.Error("Delete() share is still accessible")
	}

	if len(objects.deleted) != 1 || objects.deleted[0] != fileItem.StorageKey {
		t.Errorf("deleted objects = %v, want [%q]", objects.deleted, fileItem.StorageKey)
	}
	if len(objects.aborted) != 1 || objects.aborted[0] != inProgress.ID {
		t.Errorf("aborted uploads = %v, want [%q]", objects.aborted, inProgress.ID)
	}

	items, err := store.Items().ListByShare(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("ListByShare(items) error = %v", err)
	}
	if len(items) != 0 {
		t.Errorf("items after delete = %d, want 0", len(items))
	}
	uploadSessions, err := store.Uploads().ListByShare(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("ListByShare(uploads) error = %v", err)
	}
	if len(uploadSessions) != 0 {
		t.Errorf("uploads after delete = %d, want 0", len(uploadSessions))
	}
	if _, err := service.ListItems(context.Background(), active.ID); !errors.Is(err, shares.ErrContentUnavailable) {
		t.Errorf("ListItems(deleted) error = %v, want ErrContentUnavailable", err)
	}

	version := deleted.Version
	again, err := service.Delete(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("Delete(repeated) error = %v", err)
	}
	if again.Status != sessions.StatusDeleted {
		t.Errorf("Delete(repeated) status = %q, want DELETED", again.Status)
	}
	if again.Version != version {
		t.Errorf("Delete(repeated) version = %d, want %d", again.Version, version)
	}
}

func TestDeleteShareRemovesAllShareRows(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	ctx := context.Background()
	service, store := newService(t, now, shares.WithObjectStorage(&fakeObjectStorage{}))

	created, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activateShare(t, store, created.Share, now)

	management, err := store.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(created.ManagementToken))
	if err != nil {
		t.Fatalf("Capabilities().GetByTokenHash() error = %v", err)
	}

	fileItem, err := sessions.NewFileItem(active.ID, "report.pdf", "application/pdf", active.ID+"/obj_file", 9, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	textItem, err := sessions.NewTextItem(active.ID, "note.txt", "hello", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	for _, item := range []sessions.Item{fileItem, textItem} {
		if err := store.Items().Create(ctx, item); err != nil {
			t.Fatalf("Items().Create() error = %v", err)
		}
	}

	uploadID, err := id.New("upl")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	completed := now
	if err := store.Uploads().Create(ctx, uploads.Upload{
		ID:          uploadID,
		ShareID:     active.ID,
		Name:        fileItem.Name,
		ContentType: fileItem.ContentType,
		Size:        fileItem.Size,
		Offset:      fileItem.Size,
		StorageKey:  fileItem.StorageKey,
		Status:      uploads.StatusCompleted,
		ItemID:      fileItem.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
		CompletedAt: &completed,
	}); err != nil {
		t.Fatalf("Uploads().Create() error = %v", err)
	}

	codeID, err := id.New("ac")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	if err := store.Access().CreateCode(ctx, access.Code{
		ID:         codeID,
		ShareID:    active.ID,
		KeyVersion: 1,
		LookupHash: "lookup-" + codeID,
		CreatedAt:  now,
		ExpiresAt:  now.Add(10 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateCode() error = %v", err)
	}

	requestID, err := id.New("req")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	if err := store.Access().CreateRequest(ctx, access.Request{
		ID:        requestID,
		ShareID:   active.ID,
		CodeID:    codeID,
		Status:    access.RequestPending,
		CreatedAt: now,
		ExpiresAt: now.Add(5 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateRequest() error = %v", err)
	}

	leaseID, err := id.New("dl")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	if err := store.Downloads().Create(ctx, downloads.Lease{
		ID:           leaseID,
		ShareID:      active.ID,
		ItemID:       fileItem.ID,
		CapabilityID: management.ID,
		Status:       downloads.StatusActive,
		CreatedAt:    now,
		ExpiresAt:    now.Add(time.Minute),
	}); err != nil {
		t.Fatalf("Downloads().Create() error = %v", err)
	}

	// A second share proves the purge stays scoped to the deleted share.
	other, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create(other) error = %v", err)
	}
	otherActive := activateShare(t, store, other.Share, now)
	otherItem, err := sessions.NewTextItem(otherActive.ID, "keep.txt", "keep", now)
	if err != nil {
		t.Fatalf("NewTextItem(other) error = %v", err)
	}
	if err := store.Items().Create(ctx, otherItem); err != nil {
		t.Fatalf("Items().Create(other) error = %v", err)
	}
	otherCodeID, err := id.New("ac")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	if err := store.Access().CreateCode(ctx, access.Code{
		ID:         otherCodeID,
		ShareID:    otherActive.ID,
		KeyVersion: 1,
		LookupHash: "lookup-" + otherCodeID,
		CreatedAt:  now,
		ExpiresAt:  now.Add(10 * time.Minute),
	}); err != nil {
		t.Fatalf("CreateCode(other) error = %v", err)
	}

	if _, err := service.Delete(ctx, active.ID); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}

	items, err := store.Items().ListByShare(ctx, active.ID)
	if err != nil {
		t.Fatalf("ListByShare(items) error = %v", err)
	}
	if len(items) != 0 {
		t.Errorf("items after delete = %d, want 0", len(items))
	}
	uploadSessions, err := store.Uploads().ListByShare(ctx, active.ID)
	if err != nil {
		t.Fatalf("ListByShare(uploads) error = %v", err)
	}
	if len(uploadSessions) != 0 {
		t.Errorf("uploads after delete = %d, want 0", len(uploadSessions))
	}
	if _, err := store.Downloads().GetByID(ctx, leaseID); !errors.Is(err, downloads.ErrNotFound) {
		t.Errorf("GetByID(lease) error = %v, want ErrNotFound", err)
	}
	if _, err := store.Access().GetRequestByID(ctx, requestID); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("GetRequestByID() error = %v, want ErrNotFound", err)
	}
	if _, err := store.Access().GetCodeByID(ctx, codeID); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("GetCodeByID() error = %v, want ErrNotFound", err)
	}
	if _, _, err := service.Authenticate(ctx, created.ManagementToken); !errors.Is(err, shares.ErrUnauthenticated) {
		t.Errorf("Authenticate(deleted share) error = %v, want ErrUnauthenticated", err)
	}

	persisted, err := store.Shares().GetByID(ctx, active.ID)
	if err != nil {
		t.Fatalf("GetByID(share) error = %v", err)
	}
	if persisted.Status != sessions.StatusDeleted {
		t.Errorf("share status after delete = %q, want DELETED", persisted.Status)
	}

	otherItems, err := store.Items().ListByShare(ctx, otherActive.ID)
	if err != nil {
		t.Fatalf("ListByShare(other items) error = %v", err)
	}
	if len(otherItems) != 1 {
		t.Errorf("other share items = %d, want 1", len(otherItems))
	}
	if _, err := store.Access().GetCodeByID(ctx, otherCodeID); err != nil {
		t.Errorf("other share code after delete error = %v, want retained", err)
	}
	if _, _, err := service.Authenticate(ctx, other.ManagementToken); err != nil {
		t.Errorf("Authenticate(other share) error = %v, want retained", err)
	}
}

func TestDeleteShareRetriesAfterStorageFailure(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	objects := &fakeObjectStorage{err: errors.New("storage unavailable")}
	service, store := newService(t, now, shares.WithObjectStorage(objects))

	result, err := service.Create(context.Background(), shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activateShare(t, store, result.Share, now)

	item, err := sessions.NewFileItem(active.ID, "report.pdf", "application/pdf", active.ID+"/obj_file", 9, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	if err := store.Items().Create(context.Background(), item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}

	if _, err := service.Delete(context.Background(), active.ID); err == nil {
		t.Fatal("Delete() error = nil, want storage failure")
	}

	persisted, err := store.Shares().GetByID(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if persisted.Status != sessions.StatusDeleted {
		t.Errorf("status after failed cleanup = %q, want DELETED", persisted.Status)
	}
	if _, err := store.Items().GetByID(context.Background(), item.ID); err != nil {
		t.Errorf("item after failed cleanup error = %v, want retained for retry", err)
	}

	objects.err = nil
	if _, err := service.Delete(context.Background(), active.ID); err != nil {
		t.Fatalf("Delete(retry) error = %v", err)
	}
	if _, err := store.Items().GetByID(context.Background(), item.ID); !errors.Is(err, sessions.ErrItemNotFound) {
		t.Errorf("GetByID() after retry error = %v, want ErrItemNotFound", err)
	}
}

func TestDetachWithoutRecoveryCapsExpiryAndExtendsOnActivity(t *testing.T) {
	current := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		_ = store.Close()
	})
	service := shares.NewService(store, shares.Limits{
		DefaultLifetime: 2 * time.Hour,
		MaxLifetime:     24 * time.Hour,
		UploadWindow:    time.Hour,
	}, func() time.Time { return current })

	result, err := service.Create(context.Background(), shares.CreateInput{Lifetime: 2 * time.Hour})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activateShare(t, store, result.Share, current)
	originalExpires := *active.ExpiresAt

	detached, err := service.Detach(context.Background(), active.ID, false)
	if err != nil {
		t.Fatalf("Detach() error = %v", err)
	}
	wantCapped := current.Add(shares.IdleDetachLifetime)
	if detached.ExpiresAt == nil || !detached.ExpiresAt.Equal(wantCapped) {
		t.Fatalf("detached ExpiresAt = %v, want %v", detached.ExpiresAt, wantCapped)
	}

	// Simulate recipient activity 10 minutes later: should bump idle expiry by 10 minutes.
	current = current.Add(10 * time.Minute)
	service.TouchActivity(context.Background(), active.ID)
	touched, err := service.Get(context.Background(), active.ID)
	if err != nil {
		t.Fatalf("Get() error = %v", err)
	}
	wantBumped := current.Add(shares.IdleDetachLifetime)
	if touched.ExpiresAt == nil || !touched.ExpiresAt.Equal(wantBumped) {
		t.Fatalf("touched ExpiresAt = %v, want %v", touched.ExpiresAt, wantBumped)
	}
	if !touched.ExpiresAt.Before(originalExpires) {
		t.Fatalf("touched ExpiresAt %v should remain bounded by original %v", touched.ExpiresAt, originalExpires)
	}
}

func TestDetachWithRecoveryPreservesFullLifetime(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)

	result, err := service.Create(context.Background(), shares.CreateInput{Lifetime: 2 * time.Hour})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activateShare(t, store, result.Share, now)
	originalExpires := *active.ExpiresAt

	bundle, err := service.IssueRecovery(context.Background(), active.ID, result.ManagementToken, result.ManagementTokenExpiresAt)
	if err != nil {
		t.Fatalf("IssueRecovery() error = %v", err)
	}
	if bundle.RecoveryHash == "" {
		t.Fatal("IssueRecovery() returned empty RecoveryHash")
	}

	detached, err := service.Detach(context.Background(), active.ID, false)
	if err != nil {
		t.Fatalf("Detach() error = %v", err)
	}
	if detached.ExpiresAt == nil || !detached.ExpiresAt.Equal(originalExpires) {
		t.Fatalf("detached ExpiresAt = %v, want original %v", detached.ExpiresAt, originalExpires)
	}
}
