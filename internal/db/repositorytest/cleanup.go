package repositorytest

import (
	"context"
	"errors"
	"testing"
	"time"

	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/sessions"
)

// testCleanupQueries covers the lookups the cleanup worker depends on, so both
// storage engines agree on which rows a sweep sees.
func testCleanupQueries(t *testing.T, newRepository Factory) {
	t.Run("abandoned uploads and storage keys", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		fresh := newUpload(t, share.ID, "fresh.bin", 4, now)
		if err := repo.Uploads().Create(ctx, fresh); err != nil {
			t.Fatalf("Create(fresh) error = %v", err)
		}
		stale := newUpload(t, share.ID, "stale.bin", 4, now.Add(-2*time.Hour))
		if err := repo.Uploads().Create(ctx, stale); err != nil {
			t.Fatalf("Create(stale) error = %v", err)
		}
		aborted := newUpload(t, share.ID, "aborted.bin", 4, now.Add(-2*time.Hour))
		if err := repo.Uploads().Create(ctx, aborted); err != nil {
			t.Fatalf("Create(aborted) error = %v", err)
		}
		if err := repo.Uploads().Abort(ctx, aborted.ID, now.Add(-90*time.Minute)); err != nil {
			t.Fatalf("Abort() error = %v", err)
		}

		abandoned, err := repo.Uploads().ListAbandoned(ctx, now.Add(-time.Hour), 10)
		if err != nil {
			t.Fatalf("ListAbandoned() error = %v", err)
		}
		if len(abandoned) != 1 || abandoned[0].ID != stale.ID {
			t.Fatalf("ListAbandoned() = %+v, want only the stale upload", abandoned)
		}

		keys, err := repo.Uploads().ListStorageKeys(ctx)
		if err != nil {
			t.Fatalf("ListStorageKeys() error = %v", err)
		}
		present := make(map[string]bool, len(keys))
		for _, key := range keys {
			present[key] = true
		}
		if !present[fresh.StorageKey] || !present[stale.StorageKey] {
			t.Errorf("ListStorageKeys() = %v, want live upload keys present", keys)
		}
		if present[aborted.StorageKey] {
			t.Errorf("ListStorageKeys() = %v, want aborted uploads excluded", keys)
		}
	})

	t.Run("deletion pending shares", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		item, err := sessions.NewTextItem(share.ID, "note.txt", "hello", now)
		if err != nil {
			t.Fatalf("NewTextItem() error = %v", err)
		}
		if err := repo.Items().Create(ctx, item); err != nil {
			t.Fatalf("Items().Create() error = %v", err)
		}

		expectedVersion := share.Version
		if err := share.Delete(now); err != nil {
			t.Fatalf("Delete() error = %v", err)
		}
		if err := repo.Shares().Update(ctx, share, expectedVersion); err != nil {
			t.Fatalf("Shares().Update() error = %v", err)
		}

		pending, err := repo.Shares().ListDeletionPending(ctx, 10)
		if err != nil {
			t.Fatalf("ListDeletionPending() error = %v", err)
		}
		if len(pending) != 1 || pending[0].ID != share.ID {
			t.Fatalf("ListDeletionPending() = %+v, want the deleted share with leftover rows", pending)
		}

		if err := repo.Items().DeleteByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteByShare() error = %v", err)
		}
		pending, err = repo.Shares().ListDeletionPending(ctx, 10)
		if err != nil {
			t.Fatalf("ListDeletionPending(after purge) error = %v", err)
		}
		if len(pending) != 0 {
			t.Errorf("ListDeletionPending(after purge) = %+v, want empty", pending)
		}
	})

	t.Run("delete single code", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		code := access.Code{
			ID:         "cod_delete",
			ShareID:    share.ID,
			KeyVersion: 1,
			LookupHash: "hash-delete",
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}
		if err := repo.Access().CreateCode(ctx, code); err != nil {
			t.Fatalf("CreateCode() error = %v", err)
		}
		if err := repo.Access().DeleteCode(ctx, code.ID); err != nil {
			t.Fatalf("DeleteCode() error = %v", err)
		}
		if _, err := repo.Access().GetCodeByID(ctx, code.ID); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("GetCodeByID() error = %v, want ErrNotFound", err)
		}
		if err := repo.Access().DeleteCode(ctx, code.ID); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("DeleteCode(repeated) error = %v, want ErrNotFound", err)
		}
	})
}
