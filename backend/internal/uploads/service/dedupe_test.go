package service_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/uploads/service"
)

const duplicateHash = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

func (f *fixture) upload(t *testing.T, shareID, name, content string, hash string) service.CompleteResult {
	t.Helper()
	ctx := context.Background()
	created, err := f.uploads.Create(ctx, shareID, service.CreateInput{
		Name:        name,
		Size:        int64(len(content)),
		ContentType: "text/plain",
	})
	if err != nil {
		t.Fatalf("Create(%s) error = %v", name, err)
	}
	f.write(t, created.ID, 0, content)
	completed, err := f.uploads.CompleteWithHash(ctx, created.ID, hash)
	if err != nil {
		t.Fatalf("CompleteWithHash(%s) error = %v", name, err)
	}
	return completed
}

func TestDuplicateFileInOneShareSharesStoredObject(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	first := f.createShare(t, time.Hour)

	one := f.upload(t, first.Share.ID, "a.txt", "same bytes", duplicateHash)
	two := f.upload(t, first.Share.ID, "b.txt", "same bytes", duplicateHash)

	if one.Item.StorageKey != two.Item.StorageKey {
		t.Errorf("StorageKey = %q for the duplicate, want %q", two.Item.StorageKey, one.Item.StorageKey)
	}
	if one.Item.SHA256 != duplicateHash || two.Item.SHA256 != duplicateHash {
		t.Errorf("item SHA256 = %q and %q, want %q", one.Item.SHA256, two.Item.SHA256, duplicateHash)
	}
	if _, err := f.storage.Stat(ctx, one.Item.StorageKey); err != nil {
		t.Errorf("Stat(shared object) error = %v, want nil", err)
	}
	if _, err := f.storage.Stat(ctx, two.Upload.StorageKey); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat(duplicate object) error = %v, want ErrNotFound", err)
	}

	// The same content in another share is stored separately.
	second := f.createShare(t, time.Hour)
	other := f.upload(t, second.Share.ID, "a.txt", "same bytes", duplicateHash)
	if other.Item.StorageKey == one.Item.StorageKey {
		t.Error("storage object was shared across two shares; dedupe must stay within one share")
	}

	// Deleting one duplicate item keeps the object the other item still uses.
	if err := f.shares.DeleteItem(ctx, first.Share.ID, one.Item.ID); err != nil {
		t.Fatalf("DeleteItem() error = %v", err)
	}
	if _, err := f.storage.Stat(ctx, two.Item.StorageKey); err != nil {
		t.Errorf("Stat(object after sibling delete) error = %v, want nil", err)
	}
	if err := f.shares.DeleteItem(ctx, first.Share.ID, two.Item.ID); err != nil {
		t.Fatalf("DeleteItem(last) error = %v", err)
	}
	if _, err := f.storage.Stat(ctx, two.Item.StorageKey); !errors.Is(err, storage.ErrNotFound) {
		t.Errorf("Stat(object after last delete) error = %v, want ErrNotFound", err)
	}
}

func TestCompleteWithHashRejectsMalformedHash(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	share := f.createShare(t, time.Hour)
	created, err := f.uploads.Create(ctx, share.Share.ID, service.CreateInput{Name: "a.txt", Size: 1, ContentType: "text/plain"})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	f.write(t, created.ID, 0, "x")
	if _, err := f.uploads.CompleteWithHash(ctx, created.ID, "not-a-hash"); !errors.Is(err, service.ErrInvalidHash) {
		t.Fatalf("CompleteWithHash(bad hash) error = %v, want ErrInvalidHash", err)
	}
	if _, err := f.uploads.CompleteWithHash(ctx, created.ID, strings.Repeat("z", 64)); !errors.Is(err, service.ErrInvalidHash) {
		t.Fatalf("CompleteWithHash(non-hex hash) error = %v, want ErrInvalidHash", err)
	}
}
