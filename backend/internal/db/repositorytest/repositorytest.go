// Package repositorytest provides the shared conformance suite for Clyp
// repository implementations. The same suite must run against PostgreSQL and
// SQLite.
package repositorytest

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/uploads"
)

// Factory creates a fresh isolated repository for a test. It must support
// transactions in addition to the read/write repositories.
type Factory func(t *testing.T) dbpkg.Store

// Run executes every repository conformance test.
func Run(t *testing.T, newRepository Factory) {
	t.Helper()

	t.Run("ShareRepository", func(t *testing.T) { testShareRepository(t, newRepository) })
	t.Run("ItemRepository", func(t *testing.T) { testItemRepository(t, newRepository) })
	t.Run("CapabilityRepository", func(t *testing.T) { testCapabilityRepository(t, newRepository) })
	t.Run("UploadRepository", func(t *testing.T) { testUploadRepository(t, newRepository) })
	t.Run("AccessRepository", func(t *testing.T) { testAccessRepository(t, newRepository) })
	t.Run("DownloadRepository", func(t *testing.T) { testDownloadRepository(t, newRepository) })
	t.Run("CleanupQueries", func(t *testing.T) { testCleanupQueries(t, newRepository) })
}

func testShareRepository(t *testing.T, newRepository Factory) {
	t.Run("create and get", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, err := sessions.NewShare(now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("NewShare() error = %v", err)
		}
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		got, err := repo.Shares().GetByID(ctx, share.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertShareEqual(t, got, share)

		if err := repo.Shares().Create(ctx, share); !errors.Is(err, sessions.ErrConflict) {
			t.Errorf("Create(duplicate) error = %v, want ErrConflict", err)
		}
	})

	t.Run("get missing", func(t *testing.T) {
		repo := newRepository(t)
		if _, err := repo.Shares().GetByID(context.Background(), "shr_missing"); !errors.Is(err, sessions.ErrNotFound) {
			t.Errorf("GetByID() error = %v, want ErrNotFound", err)
		}
	})

	t.Run("optimistic update", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, err := sessions.NewShare(now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("NewShare() error = %v", err)
		}
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		updated := share
		if err := updated.BeginUploading(now.Add(time.Minute)); err != nil {
			t.Fatalf("BeginUploading() error = %v", err)
		}
		if err := repo.Shares().Update(ctx, updated, share.Version); err != nil {
			t.Fatalf("Update() error = %v", err)
		}

		got, err := repo.Shares().GetByID(ctx, share.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertShareEqual(t, got, updated)

		stale := share
		if err := stale.BeginUploading(now.Add(2 * time.Minute)); err != nil {
			t.Fatalf("BeginUploading() error = %v", err)
		}
		if err := repo.Shares().Update(ctx, stale, share.Version); !errors.Is(err, sessions.ErrConflict) {
			t.Errorf("Update(stale) error = %v, want ErrConflict", err)
		}
	})

	t.Run("update missing", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, err := sessions.NewShare(now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("NewShare() error = %v", err)
		}
		if err := repo.Shares().Update(ctx, share, share.Version); !errors.Is(err, sessions.ErrNotFound) {
			t.Errorf("Update(missing) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("list expired", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		expiredOne := mustActiveShare(t, now.Add(-3*time.Hour), 30*time.Minute)
		expiredTwo := mustActiveShare(t, now.Add(-2*time.Hour), time.Hour)
		future := mustActiveShare(t, now, 2*time.Hour)
		pending := mustPendingShare(t, now)

		for _, share := range []sessions.Share{expiredTwo, expiredOne, future, pending} {
			if err := repo.Shares().Create(ctx, share); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
		}

		expired, err := repo.Shares().ListExpired(ctx, now, 10)
		if err != nil {
			t.Fatalf("ListExpired() error = %v", err)
		}
		if len(expired) != 2 {
			t.Fatalf("len(ListExpired()) = %d, want 2", len(expired))
		}
		if expired[0].ID != expiredOne.ID || expired[1].ID != expiredTwo.ID {
			t.Errorf("ListExpired() order = [%s %s], want [%s %s]", expired[0].ID, expired[1].ID, expiredOne.ID, expiredTwo.ID)
		}

		limited, err := repo.Shares().ListExpired(ctx, now, 1)
		if err != nil {
			t.Fatalf("ListExpired(limit) error = %v", err)
		}
		if len(limited) != 1 || limited[0].ID != expiredOne.ID {
			t.Errorf("ListExpired(limit) = %+v, want only %s", limited, expiredOne.ID)
		}
	})

	t.Run("transaction commit", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, err := sessions.NewShare(now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("NewShare() error = %v", err)
		}
		if err := repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
			return tx.Shares().Create(ctx, share)
		}); err != nil {
			t.Fatalf("WithinTx() error = %v", err)
		}

		if _, err := repo.Shares().GetByID(ctx, share.ID); err != nil {
			t.Errorf("GetByID() after commit error = %v", err)
		}
	})

	t.Run("transaction rollback", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, err := sessions.NewShare(now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("NewShare() error = %v", err)
		}
		sentinel := errors.New("rollback")
		err = repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
			if err := tx.Shares().Create(ctx, share); err != nil {
				return err
			}
			return sentinel
		})
		if !errors.Is(err, sentinel) {
			t.Fatalf("WithinTx() error = %v, want sentinel", err)
		}
		if _, err := repo.Shares().GetByID(ctx, share.ID); !errors.Is(err, sessions.ErrNotFound) {
			t.Errorf("GetByID() after rollback error = %v, want ErrNotFound", err)
		}
	})

	t.Run("concurrent updates", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, err := sessions.NewShare(now, now.Add(time.Hour))
		if err != nil {
			t.Fatalf("NewShare() error = %v", err)
		}
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		const contenders = 8
		candidates := make([]sessions.Share, contenders)
		for i := range candidates {
			candidate := share
			if err := candidate.BeginUploading(now.Add(time.Duration(i+1) * time.Minute)); err != nil {
				t.Fatalf("BeginUploading() error = %v", err)
			}
			candidates[i] = candidate
		}

		var (
			wg        sync.WaitGroup
			mu        sync.Mutex
			succeeded int
			conflicts int
			failures  []error
		)
		start := make(chan struct{})

		for i := range candidates {
			wg.Add(1)
			go func(candidate sessions.Share) {
				defer wg.Done()
				<-start
				err := repo.Shares().Update(ctx, candidate, share.Version)

				mu.Lock()
				defer mu.Unlock()
				switch {
				case err == nil:
					succeeded++
				case errors.Is(err, sessions.ErrConflict):
					conflicts++
				default:
					failures = append(failures, err)
				}
			}(candidates[i])
		}

		close(start)
		wg.Wait()

		if len(failures) > 0 {
			t.Fatalf("unexpected update errors: %v", failures)
		}
		if succeeded != 1 || conflicts != contenders-1 {
			t.Errorf("updates succeeded=%d conflicts=%d, want 1 and %d", succeeded, conflicts, contenders-1)
		}
	})
}

func testItemRepository(t *testing.T, newRepository Factory) {
	t.Run("create, get, and list", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		share := createShare(t, ctx, repo, time.Now().UTC().Truncate(time.Millisecond))

		fileItem, err := sessions.NewFileItem(
			share.ID,
			"report.pdf",
			"application/pdf",
			fmt.Sprintf("shares/%s/items/file", share.ID),
			1024,
			time.Now().UTC().Truncate(time.Millisecond),
		)
		if err != nil {
			t.Fatalf("NewFileItem() error = %v", err)
		}
		fileItem.SHA256 = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
		textItem, err := sessions.NewTextItem(share.ID, "note.txt", "hello", time.Now().UTC().Truncate(time.Millisecond))
		if err != nil {
			t.Fatalf("NewTextItem() error = %v", err)
		}
		directItem, err := sessions.NewDirectItem(share.ID, "trf_test", sessions.FileMetadata{
			Name:        "direct.txt",
			ContentType: "text/plain",
			Size:        5,
			SHA256:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
		}, time.Now().UTC().Truncate(time.Millisecond))
		if err != nil {
			t.Fatalf("NewDirectItem() error = %v", err)
		}

		for _, item := range []sessions.Item{fileItem, textItem, directItem} {
			if err := repo.Items().Create(ctx, item); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
		}

		got, err := repo.Items().GetByID(ctx, textItem.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertItemEqual(t, got, textItem)
		got, err = repo.Items().GetByTransferID(ctx, directItem.TransferID)
		if err != nil {
			t.Fatalf("GetByTransferID() error = %v", err)
		}
		assertItemEqual(t, got, directItem)
		byHash, err := repo.Items().FindServerFileByHash(ctx, share.ID, fileItem.SHA256, fileItem.Size)
		if err != nil {
			t.Fatalf("FindServerFileByHash() error = %v", err)
		}
		if byHash.ID != fileItem.ID {
			t.Errorf("FindServerFileByHash() id = %q, want %q", byHash.ID, fileItem.ID)
		}
		if _, err := repo.Items().FindServerFileByHash(ctx, share.ID, fileItem.SHA256, fileItem.Size+1); !errors.Is(err, sessions.ErrItemNotFound) {
			t.Errorf("FindServerFileByHash(wrong size) error = %v, want ErrItemNotFound", err)
		}
		duplicateTransfer := directItem
		duplicateTransfer.ID = "itm_direct_duplicate"
		if err := repo.Items().Create(ctx, duplicateTransfer); !errors.Is(err, sessions.ErrItemConflict) {
			t.Errorf("Create(duplicate transfer) error = %v, want ErrItemConflict", err)
		}

		if err := repo.Items().Create(ctx, fileItem); !errors.Is(err, sessions.ErrItemConflict) {
			t.Errorf("Create(duplicate) error = %v, want ErrItemConflict", err)
		}

		items, err := repo.Items().ListByShare(ctx, share.ID)
		if err != nil {
			t.Fatalf("ListByShare() error = %v", err)
		}
		if len(items) != 3 {
			t.Fatalf("len(ListByShare()) = %d, want 3", len(items))
		}

		for _, item := range []sessions.Item{textItem, directItem} {
			if err := repo.Items().DeleteByID(ctx, item.ID); err != nil {
				t.Fatalf("DeleteByID(%q) error = %v", item.ID, err)
			}
			if _, err := repo.Items().GetByID(ctx, item.ID); !errors.Is(err, sessions.ErrItemNotFound) {
				t.Errorf("GetByID(%q) after delete error = %v, want ErrItemNotFound", item.ID, err)
			}
		}
		if err := repo.Items().DeleteByID(ctx, "itm_missing"); !errors.Is(err, sessions.ErrItemNotFound) {
			t.Errorf("DeleteByID(missing) error = %v, want ErrItemNotFound", err)
		}
		items, err = repo.Items().ListByShare(ctx, share.ID)
		if err != nil {
			t.Fatalf("ListByShare() after DeleteByID error = %v", err)
		}
		if len(items) != 1 || items[0].ID != fileItem.ID {
			t.Errorf("ListByShare() after DeleteByID = %+v, want only %q", items, fileItem.ID)
		}

		if err := repo.Items().DeleteByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteByShare() error = %v", err)
		}
		items, err = repo.Items().ListByShare(ctx, share.ID)
		if err != nil {
			t.Fatalf("ListByShare() after delete error = %v", err)
		}
		if len(items) != 0 {
			t.Errorf("ListByShare() after DeleteByShare = %+v, want empty", items)
		}
		if _, err := repo.Items().GetByID(ctx, fileItem.ID); !errors.Is(err, sessions.ErrItemNotFound) {
			t.Errorf("GetByID() after delete error = %v, want ErrItemNotFound", err)
		}
		if _, err := repo.Items().GetByTransferID(ctx, directItem.TransferID); !errors.Is(err, sessions.ErrItemNotFound) {
			t.Errorf("GetByTransferID() after delete error = %v, want ErrItemNotFound", err)
		}
	})

	t.Run("get missing", func(t *testing.T) {
		repo := newRepository(t)
		if _, err := repo.Items().GetByID(context.Background(), "itm_missing"); !errors.Is(err, sessions.ErrItemNotFound) {
			t.Errorf("GetByID() error = %v, want ErrItemNotFound", err)
		}
	})

	t.Run("list empty", func(t *testing.T) {
		repo := newRepository(t)
		items, err := repo.Items().ListByShare(context.Background(), "shr_missing")
		if err != nil {
			t.Fatalf("ListByShare() error = %v", err)
		}
		if len(items) != 0 {
			t.Errorf("len(ListByShare()) = %d, want 0", len(items))
		}
	})
}

func mustPendingShare(t *testing.T, now time.Time) sessions.Share {
	t.Helper()
	share, err := sessions.NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	return share
}

func mustActiveShare(t *testing.T, activatedAt time.Time, lifetime time.Duration) sessions.Share {
	t.Helper()
	share, err := sessions.NewShare(activatedAt.Add(-time.Hour), activatedAt.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(activatedAt); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(activatedAt, lifetime, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	return share
}

func createShare(t *testing.T, ctx context.Context, repo dbpkg.Repository, now time.Time) sessions.Share {
	t.Helper()
	share, err := sessions.NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := repo.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return share
}

func assertShareEqual(t *testing.T, got, want sessions.Share) {
	t.Helper()

	if got.ID != want.ID {
		t.Errorf("ID = %q, want %q", got.ID, want.ID)
	}
	if got.Status != want.Status {
		t.Errorf("Status = %q, want %q", got.Status, want.Status)
	}
	if got.Version != want.Version {
		t.Errorf("Version = %d, want %d", got.Version, want.Version)
	}
	assertTimeEqual(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTimeEqual(t, "UpdatedAt", got.UpdatedAt, want.UpdatedAt)
	assertTimeEqual(t, "UploadDeadline", got.UploadDeadline, want.UploadDeadline)
	assertTimePtrEqual(t, "ActivatedAt", got.ActivatedAt, want.ActivatedAt)
	assertTimePtrEqual(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtrEqual(t, "MaxExpiresAt", got.MaxExpiresAt, want.MaxExpiresAt)
	assertTimePtrEqual(t, "TerminatedAt", got.TerminatedAt, want.TerminatedAt)
}

func assertItemEqual(t *testing.T, got, want sessions.Item) {
	t.Helper()

	if got.ID != want.ID {
		t.Errorf("ID = %q, want %q", got.ID, want.ID)
	}
	if got.ShareID != want.ShareID {
		t.Errorf("ShareID = %q, want %q", got.ShareID, want.ShareID)
	}
	if got.Kind != want.Kind {
		t.Errorf("Kind = %q, want %q", got.Kind, want.Kind)
	}
	if got.Delivery != want.Delivery {
		t.Errorf("Delivery = %q, want %q", got.Delivery, want.Delivery)
	}
	if got.Name != want.Name {
		t.Errorf("Name = %q, want %q", got.Name, want.Name)
	}
	if got.ContentType != want.ContentType {
		t.Errorf("ContentType = %q, want %q", got.ContentType, want.ContentType)
	}
	if got.Size != want.Size {
		t.Errorf("Size = %d, want %d", got.Size, want.Size)
	}
	if got.StorageKey != want.StorageKey {
		t.Errorf("StorageKey = %q, want %q", got.StorageKey, want.StorageKey)
	}
	if got.TransferID != want.TransferID {
		t.Errorf("TransferID = %q, want %q", got.TransferID, want.TransferID)
	}
	if got.SHA256 != want.SHA256 {
		t.Errorf("SHA256 = %q, want %q", got.SHA256, want.SHA256)
	}
	if got.Text != want.Text {
		t.Errorf("Text = %q, want %q", got.Text, want.Text)
	}
	assertTimeEqual(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
}

func assertTimeEqual(t *testing.T, name string, got, want time.Time) {
	t.Helper()
	if !got.Equal(want) {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func assertTimePtrEqual(t *testing.T, name string, got, want *time.Time) {
	t.Helper()
	switch {
	case got == nil && want == nil:
		return
	case got == nil || want == nil:
		t.Errorf("%s = %v, want %v", name, got, want)
	case !got.Equal(*want):
		t.Errorf("%s = %v, want %v", name, *got, *want)
	}
}

func testCapabilityRepository(t *testing.T, newRepository Factory) {
	t.Run("create, get, and revoke", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		usesLeft := 2
		issued, err := capabilities.Issue(
			share.ID,
			capabilities.KindManagement,
			[]capabilities.Permission{capabilities.PermissionManage, capabilities.PermissionClose},
			now,
			now.Add(time.Hour),
			&usesLeft,
		)
		if err != nil {
			t.Fatalf("Issue() error = %v", err)
		}
		if err := repo.Capabilities().Create(ctx, issued.Capability); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		got, err := repo.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(issued.Token))
		if err != nil {
			t.Fatalf("GetByTokenHash() error = %v", err)
		}
		assertCapabilityEqual(t, got, issued.Capability)

		if _, err := repo.Capabilities().GetByTokenHash(ctx, capabilities.HashToken("clyp_missing")); !errors.Is(err, capabilities.ErrNotFound) {
			t.Errorf("GetByTokenHash(missing) error = %v, want ErrNotFound", err)
		}

		if err := repo.Capabilities().Create(ctx, issued.Capability); !errors.Is(err, capabilities.ErrConflict) {
			t.Errorf("Create(duplicate) error = %v, want ErrConflict", err)
		}

		revokedAt := now.Add(time.Minute)
		if err := repo.Capabilities().Revoke(ctx, issued.Capability.ID, revokedAt); err != nil {
			t.Fatalf("Revoke() error = %v", err)
		}
		got, err = repo.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(issued.Token))
		if err != nil {
			t.Fatalf("GetByTokenHash() after revoke error = %v", err)
		}
		if got.RevokedAt == nil || !got.RevokedAt.Equal(revokedAt) {
			t.Errorf("RevokedAt = %v, want %v", got.RevokedAt, revokedAt)
		}
		if got.Active(revokedAt) {
			t.Error("revoked capability is active")
		}
		if err := repo.Capabilities().Revoke(ctx, issued.Capability.ID, revokedAt); err != nil {
			t.Errorf("Revoke(repeated) error = %v, want nil", err)
		}
		if err := repo.Capabilities().Revoke(ctx, "cap_missing", revokedAt); !errors.Is(err, capabilities.ErrNotFound) {
			t.Errorf("Revoke(missing) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("delete by share", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		var hashes [][32]byte
		for i := 0; i < 2; i++ {
			issued, err := capabilities.Issue(
				share.ID,
				capabilities.KindRecipient,
				[]capabilities.Permission{capabilities.PermissionView},
				now,
				now.Add(time.Hour),
				nil,
			)
			if err != nil {
				t.Fatalf("Issue() error = %v", err)
			}
			if err := repo.Capabilities().Create(ctx, issued.Capability); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			hashes = append(hashes, capabilities.HashToken(issued.Token))
		}

		if err := repo.Capabilities().DeleteByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteByShare() error = %v", err)
		}
		for _, hash := range hashes {
			if _, err := repo.Capabilities().GetByTokenHash(ctx, hash); !errors.Is(err, capabilities.ErrNotFound) {
				t.Errorf("GetByTokenHash() after delete error = %v, want ErrNotFound", err)
			}
		}
	})

	t.Run("requires existing share", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		issued, err := capabilities.Issue(
			"shr_missing",
			capabilities.KindRecipient,
			[]capabilities.Permission{capabilities.PermissionView},
			now,
			now.Add(time.Hour),
			nil,
		)
		if err != nil {
			t.Fatalf("Issue() error = %v", err)
		}
		if err := repo.Capabilities().Create(ctx, issued.Capability); err == nil {
			t.Error("Create() with missing share error = nil, want foreign-key error")
		}
	})

	t.Run("delete by item", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)
		upload := newUpload(t, share.ID, "file.txt", 4, now)
		if err := repo.Uploads().Create(ctx, upload); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := repo.Uploads().UpdateProgress(ctx, upload.ID, upload.Size, now.Add(time.Second)); err != nil {
			t.Fatalf("UpdateProgress() error = %v", err)
		}
		if err := repo.Uploads().Complete(ctx, upload.ID, "itm_deleted", now.Add(2*time.Second)); err != nil {
			t.Fatalf("Complete() error = %v", err)
		}

		if err := repo.Uploads().DeleteByItemID(ctx, "itm_deleted"); err != nil {
			t.Fatalf("DeleteByItemID() error = %v", err)
		}
		if _, err := repo.Uploads().GetByID(ctx, upload.ID); !errors.Is(err, uploads.ErrNotFound) {
			t.Errorf("GetByID() after DeleteByItemID error = %v, want ErrNotFound", err)
		}
	})
}

func assertCapabilityEqual(t *testing.T, got, want capabilities.Capability) {
	t.Helper()

	if got.ID != want.ID {
		t.Errorf("ID = %q, want %q", got.ID, want.ID)
	}
	if got.ShareID != want.ShareID {
		t.Errorf("ShareID = %q, want %q", got.ShareID, want.ShareID)
	}
	if got.Kind != want.Kind {
		t.Errorf("Kind = %q, want %q", got.Kind, want.Kind)
	}
	if len(got.Permissions) != len(want.Permissions) {
		t.Fatalf("len(Permissions) = %d, want %d", len(got.Permissions), len(want.Permissions))
	}
	for i := range want.Permissions {
		if got.Permissions[i] != want.Permissions[i] {
			t.Errorf("Permissions[%d] = %q, want %q", i, got.Permissions[i], want.Permissions[i])
		}
	}
	if got.TokenHash != want.TokenHash {
		t.Errorf("TokenHash mismatch")
	}
	assertTimeEqual(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTimeEqual(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	switch {
	case got.UsesLeft == nil && want.UsesLeft == nil:
	case got.UsesLeft == nil || want.UsesLeft == nil:
		t.Errorf("UsesLeft = %v, want %v", got.UsesLeft, want.UsesLeft)
	case *got.UsesLeft != *want.UsesLeft:
		t.Errorf("UsesLeft = %d, want %d", *got.UsesLeft, *want.UsesLeft)
	}
	assertTimePtrEqual(t, "RevokedAt", got.RevokedAt, want.RevokedAt)
}

func testUploadRepository(t *testing.T, newRepository Factory) {
	t.Run("create, get, and list", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		upload := newUpload(t, share.ID, "report.pdf", 1024, now)
		if err := repo.Uploads().Create(ctx, upload); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		got, err := repo.Uploads().GetByID(ctx, upload.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertUploadEqual(t, got, upload)

		if _, err := repo.Uploads().GetByID(ctx, "upl_missing"); !errors.Is(err, uploads.ErrNotFound) {
			t.Errorf("GetByID(missing) error = %v, want ErrNotFound", err)
		}

		list, err := repo.Uploads().ListByShare(ctx, share.ID)
		if err != nil {
			t.Fatalf("ListByShare() error = %v", err)
		}
		if len(list) != 1 {
			t.Fatalf("len(ListByShare()) = %d, want 1", len(list))
		}
		assertUploadEqual(t, list[0], upload)

		duplicate := upload
		duplicate.ID = "upl_duplicate"
		if err := repo.Uploads().Create(ctx, duplicate); !errors.Is(err, uploads.ErrConflict) {
			t.Errorf("Create(duplicate storage key) error = %v, want ErrConflict", err)
		}
	})

	t.Run("requires existing share", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		upload := newUpload(t, "shr_missing", "report.pdf", 10, now)
		if err := repo.Uploads().Create(ctx, upload); err == nil {
			t.Error("Create() with missing share error = nil, want foreign-key error")
		}
	})

	t.Run("progress, complete, and abort", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		upload := newUpload(t, share.ID, "report.pdf", 16, now)
		if err := repo.Uploads().Create(ctx, upload); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		if err := repo.Uploads().UpdateProgress(ctx, upload.ID, 8, now.Add(time.Second)); err != nil {
			t.Fatalf("UpdateProgress() error = %v", err)
		}
		got, err := repo.Uploads().GetByID(ctx, upload.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if got.Offset != 8 {
			t.Errorf("Offset = %d, want 8", got.Offset)
		}

		completedAt := now.Add(2 * time.Second)
		if err := repo.Uploads().Complete(ctx, upload.ID, "itm_complete", completedAt); err != nil {
			t.Fatalf("Complete() error = %v", err)
		}
		got, err = repo.Uploads().GetByID(ctx, upload.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if got.Status != uploads.StatusCompleted {
			t.Errorf("Status = %q, want COMPLETED", got.Status)
		}
		if got.ItemID != "itm_complete" {
			t.Errorf("ItemID = %q, want itm_complete", got.ItemID)
		}
		if got.Offset != got.Size {
			t.Errorf("Offset = %d, want size %d", got.Offset, got.Size)
		}
		if got.CompletedAt == nil || !got.CompletedAt.Equal(completedAt) {
			t.Errorf("CompletedAt = %v, want %v", got.CompletedAt, completedAt)
		}

		if err := repo.Uploads().Complete(ctx, upload.ID, "itm_again", completedAt); !errors.Is(err, uploads.ErrInvalidTransition) {
			t.Errorf("Complete(repeated) error = %v, want ErrInvalidTransition", err)
		}
		if err := repo.Uploads().Abort(ctx, upload.ID, completedAt); !errors.Is(err, uploads.ErrInvalidTransition) {
			t.Errorf("Abort(completed) error = %v, want ErrInvalidTransition", err)
		}

		other := newUpload(t, share.ID, "other.pdf", 4, now)
		if err := repo.Uploads().Create(ctx, other); err != nil {
			t.Fatalf("Create(other) error = %v", err)
		}
		abortedAt := now.Add(3 * time.Second)
		if err := repo.Uploads().Abort(ctx, other.ID, abortedAt); err != nil {
			t.Fatalf("Abort() error = %v", err)
		}
		if err := repo.Uploads().Abort(ctx, other.ID, abortedAt); err != nil {
			t.Errorf("Abort(repeated) error = %v, want nil", err)
		}
		if err := repo.Uploads().UpdateProgress(ctx, other.ID, 1, abortedAt); !errors.Is(err, uploads.ErrInvalidTransition) {
			t.Errorf("UpdateProgress(aborted) error = %v, want ErrInvalidTransition", err)
		}
		if err := repo.Uploads().Abort(ctx, "upl_missing", abortedAt); !errors.Is(err, uploads.ErrNotFound) {
			t.Errorf("Abort(missing) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("delete by share", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)
		share := createShare(t, ctx, repo, now)

		var ids []string
		for i := 0; i < 2; i++ {
			upload := newUpload(t, share.ID, fmt.Sprintf("file-%d", i), 4, now)
			if err := repo.Uploads().Create(ctx, upload); err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			ids = append(ids, upload.ID)
		}

		if err := repo.Uploads().DeleteByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteByShare() error = %v", err)
		}
		for _, id := range ids {
			if _, err := repo.Uploads().GetByID(ctx, id); !errors.Is(err, uploads.ErrNotFound) {
				t.Errorf("GetByID() after delete error = %v, want ErrNotFound", err)
			}
		}
	})
}

func newUpload(t *testing.T, shareID, name string, size int64, now time.Time) uploads.Upload {
	t.Helper()

	uploadID, err := id.New("upl")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}
	objectID, err := id.New("obj")
	if err != nil {
		t.Fatalf("id.New() error = %v", err)
	}

	return uploads.Upload{
		ID:          uploadID,
		ShareID:     shareID,
		Name:        name,
		ContentType: "application/octet-stream",
		Size:        size,
		Offset:      0,
		StorageKey:  shareID + "/" + objectID,
		Status:      uploads.StatusInProgress,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
}

func assertUploadEqual(t *testing.T, got, want uploads.Upload) {
	t.Helper()

	if got.ID != want.ID {
		t.Errorf("ID = %q, want %q", got.ID, want.ID)
	}
	if got.ShareID != want.ShareID {
		t.Errorf("ShareID = %q, want %q", got.ShareID, want.ShareID)
	}
	if got.Name != want.Name {
		t.Errorf("Name = %q, want %q", got.Name, want.Name)
	}
	if got.ContentType != want.ContentType {
		t.Errorf("ContentType = %q, want %q", got.ContentType, want.ContentType)
	}
	if got.Size != want.Size {
		t.Errorf("Size = %d, want %d", got.Size, want.Size)
	}
	if got.Offset != want.Offset {
		t.Errorf("Offset = %d, want %d", got.Offset, want.Offset)
	}
	if got.StorageKey != want.StorageKey {
		t.Errorf("StorageKey = %q, want %q", got.StorageKey, want.StorageKey)
	}
	if got.Status != want.Status {
		t.Errorf("Status = %q, want %q", got.Status, want.Status)
	}
	if got.ItemID != want.ItemID {
		t.Errorf("ItemID = %q, want %q", got.ItemID, want.ItemID)
	}
	assertTimeEqual(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTimeEqual(t, "UpdatedAt", got.UpdatedAt, want.UpdatedAt)
	assertTimePtrEqual(t, "CompletedAt", got.CompletedAt, want.CompletedAt)
}
