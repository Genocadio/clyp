package expiration_test

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"clyp.app/backend/internal/access"
	dbpkg "clyp.app/backend/internal/db"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/expiration"
	"clyp.app/backend/internal/sessions"
)

func openStore(t *testing.T) dbpkg.Store {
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
	return store
}

func TestSweepExpiresLifecycleRecords(t *testing.T) {
	ctx := context.Background()
	store := openStore(t)
	now := time.Now().UTC().Truncate(time.Millisecond)

	// An active share whose expiry has already passed.
	expiredShare, err := sessions.NewShare(now.Add(-3*time.Hour), now.Add(-2*time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	activatedAt := now.Add(-2 * time.Hour)
	if err := expiredShare.BeginUploading(activatedAt); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := expiredShare.Activate(activatedAt, time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Create(ctx, expiredShare); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}

	// A share that never finished uploading before its deadline.
	pendingShare, err := sessions.NewShare(now.Add(-2*time.Hour), now.Add(-time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := store.Shares().Create(ctx, pendingShare); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}

	// An approval request whose window elapsed.
	code := access.Code{
		ID:         "cod_exp",
		ShareID:    expiredShare.ID,
		KeyVersion: 1,
		LookupHash: "hash-exp",
		CreatedAt:  now.Add(-time.Hour),
		ExpiresAt:  now.Add(-30 * time.Minute),
	}
	if err := store.Access().CreateCode(ctx, code); err != nil {
		t.Fatalf("CreateCode() error = %v", err)
	}
	request := access.Request{
		ID:        "req_exp",
		ShareID:   expiredShare.ID,
		CodeID:    code.ID,
		Status:    access.RequestPending,
		CreatedAt: now.Add(-20 * time.Minute),
		ExpiresAt: now.Add(-10 * time.Minute),
	}
	if err := store.Access().CreateRequest(ctx, request); err != nil {
		t.Fatalf("CreateRequest() error = %v", err)
	}

	// A download lease that outlived its window.
	item, err := sessions.NewTextItem(expiredShare.ID, "note.txt", "content", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if err := store.Items().Create(ctx, item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	lease := downloads.Lease{
		ID:        "dll_exp",
		ShareID:   expiredShare.ID,
		ItemID:    item.ID,
		Status:    downloads.StatusActive,
		CreatedAt: now.Add(-10 * time.Minute),
		ExpiresAt: now.Add(-5 * time.Minute),
	}
	if err := store.Downloads().Create(ctx, lease); err != nil {
		t.Fatalf("Downloads().Create() error = %v", err)
	}

	runner := expiration.NewRunner(store, func() time.Time { return now })
	stats, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run() error = %v", err)
	}

	// The fixture's code expired with its request, so the expired-code sweep
	// removes it in the same pass.
	want := expiration.Stats{
		ExpiredShares:          1,
		CancelledPendingShares: 1,
		ExpiredRequests:        1,
		ExpiredLeases:          1,
		DeletedCodes:           1,
	}
	if stats != want {
		t.Fatalf("Run() stats = %+v, want %+v", stats, want)
	}

	shareAfter, err := store.Shares().GetByID(ctx, expiredShare.ID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	if shareAfter.Status != sessions.StatusExpired {
		t.Errorf("expired share status = %q, want %q", shareAfter.Status, sessions.StatusExpired)
	}

	pendingAfter, err := store.Shares().GetByID(ctx, pendingShare.ID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	if pendingAfter.Status != sessions.StatusCancelled {
		t.Errorf("pending share status = %q, want %q", pendingAfter.Status, sessions.StatusCancelled)
	}

	// The request's code expired too, so the expired-code sweep removed the code
	// in the same pass and the request cascaded with it.
	if _, err := store.Access().GetRequestByID(ctx, request.ID); !errors.Is(err, access.ErrNotFound) {
		t.Errorf("GetRequestByID() error = %v, want the request removed with its expired code", err)
	}

	leaseAfter, err := store.Downloads().GetByID(ctx, lease.ID)
	if err != nil {
		t.Fatalf("Downloads().GetByID() error = %v", err)
	}
	if leaseAfter.Status != downloads.StatusExpired {
		t.Errorf("lease status = %q, want %q", leaseAfter.Status, downloads.StatusExpired)
	}

	// A second sweep is a no-op: every task must be idempotent.
	repeat, err := runner.Run(ctx)
	if err != nil {
		t.Fatalf("Run(again) error = %v", err)
	}
	if repeat != (expiration.Stats{}) {
		t.Errorf("Run(again) stats = %+v, want no changes", repeat)
	}
}
