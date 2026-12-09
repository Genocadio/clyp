package service_test

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	dbpkg "clyp.app/backend/internal/db"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/downloads"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage/filesystem"
)

func newHarness(t *testing.T, limits downloadservice.Limits) (dbpkg.Store, *downloadservice.Service, *time.Time) {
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

	if limits.LeaseLifetime == 0 {
		limits.LeaseLifetime = 5 * time.Minute
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	svc := downloadservice.NewService(store, objectStorage, limits, func() time.Time { return now })
	return store, svc, &now
}

func newActiveShare(t *testing.T, ctx context.Context, store dbpkg.Store, now time.Time) sessions.Share {
	t.Helper()

	share, err := sessions.NewShare(now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now, time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}
	return share
}

func newTextItem(t *testing.T, ctx context.Context, store dbpkg.Store, shareID, text string, now time.Time) sessions.Item {
	t.Helper()

	item, err := sessions.NewTextItem(shareID, "note.txt", text, now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if err := store.Items().Create(ctx, item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	return item
}

func setDownloadLimit(t *testing.T, ctx context.Context, store dbpkg.Store, shareID string, limit int) {
	t.Helper()

	share, err := store.Shares().GetByID(ctx, shareID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	expectedVersion := share.Version
	share.DownloadLimit = &limit
	if err := store.Shares().Update(ctx, share, expectedVersion); err != nil {
		t.Fatalf("Shares().Update() error = %v", err)
	}
}

func TestClaimAndCompleteCountsDownloads(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "hello world", *now)
	setDownloadLimit(t, ctx, store, share.ID, 2)

	for expected := 1; expected <= 2; expected++ {
		lease, claimed, err := svc.Claim(ctx, share.ID, item.ID, "cap_test")
		if err != nil {
			t.Fatalf("Claim() attempt %d error = %v", expected, err)
		}
		if lease.Status != downloads.StatusActive {
			t.Fatalf("lease status = %q, want ACTIVE", lease.Status)
		}
		if claimed.ID != item.ID {
			t.Fatalf("claimed item = %q, want %q", claimed.ID, item.ID)
		}

		completed, updatedShare, err := svc.Complete(ctx, lease.ID, share.ID)
		if err != nil {
			t.Fatalf("Complete() attempt %d error = %v", expected, err)
		}
		if completed.Status != downloads.StatusCompleted {
			t.Fatalf("completed status = %q, want COMPLETED", completed.Status)
		}
		if updatedShare.DownloadsUsed != expected {
			t.Fatalf("DownloadsUsed = %d, want %d", updatedShare.DownloadsUsed, expected)
		}

		// Completing twice is idempotent and must not double count.
		if _, again, err := svc.Complete(ctx, lease.ID, share.ID); err != nil {
			t.Fatalf("Complete(again) error = %v", err)
		} else if again.DownloadsUsed != expected {
			t.Errorf("DownloadsUsed after repeat = %d, want %d", again.DownloadsUsed, expected)
		}
	}

	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_test"); !errors.Is(err, downloads.ErrDownloadLimitReached) {
		t.Errorf("Claim(beyond limit) error = %v, want ErrDownloadLimitReached", err)
	}
}

func TestClaimReservesDownloadLimitBeforeCompletion(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)
	setDownloadLimit(t, ctx, store, share.ID, 1)

	lease, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_a")
	if err != nil {
		t.Fatalf("Claim(first) error = %v", err)
	}
	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_b"); !errors.Is(err, downloads.ErrDownloadLimitReached) {
		t.Fatalf("Claim(second) error = %v, want ErrDownloadLimitReached", err)
	}
	if _, err := svc.Release(ctx, lease.ID, share.ID); err != nil {
		t.Fatalf("Release(first) error = %v", err)
	}
	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_b"); err != nil {
		t.Fatalf("Claim(after release) error = %v, want nil", err)
	}
}

func TestDirectReservationSharesQuotaAndCanBeReleased(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)
	setDownloadLimit(t, ctx, store, share.ID, 1)

	expiry := now.Add(time.Minute)
	reservation, created, err := svc.ReserveDirect(ctx, share.ID, "trf_direct", "cap_direct", expiry)
	if err != nil || !created {
		t.Fatalf("ReserveDirect() created=%v error=%v", created, err)
	}
	retry, created, err := svc.ReserveDirect(ctx, share.ID, "trf_direct", "cap_direct", expiry)
	if err != nil || created || retry.ID != reservation.ID {
		t.Fatalf("ReserveDirect(retry) = (%+v, %v, %v), want original reservation and created=false", retry, created, err)
	}
	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_server"); !errors.Is(err, downloads.ErrDownloadLimitReached) {
		t.Fatalf("Claim(server while direct reserved) error = %v, want ErrDownloadLimitReached", err)
	}
	if err := svc.ReleaseByTransfer(ctx, "trf_direct"); err != nil {
		t.Fatalf("ReleaseByTransfer() error = %v", err)
	}
	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_server"); err != nil {
		t.Fatalf("Claim(server after direct release) error = %v, want nil", err)
	}
}

func TestDirectAndServerReservationsRaceForFinalDownloadSlot(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)
	setDownloadLimit(t, ctx, store, share.ID, 1)

	start := make(chan struct{})
	results := make(chan error, 2)
	go func() {
		<-start
		_, _, err := svc.ReserveDirect(ctx, share.ID, "trf_race", "cap_direct", now.Add(time.Minute))
		results <- err
	}()
	go func() {
		<-start
		_, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_server")
		results <- err
	}()
	close(start)

	successes := 0
	limitRejections := 0
	for range 2 {
		err := <-results
		switch {
		case err == nil:
			successes++
		case errors.Is(err, downloads.ErrDownloadLimitReached):
			limitRejections++
		default:
			t.Fatalf("reservation race error = %v, want success or ErrDownloadLimitReached", err)
		}
	}
	if successes != 1 || limitRejections != 1 {
		t.Fatalf("reservation race successes=%d limit rejections=%d, want 1 each", successes, limitRejections)
	}
}

func TestClaimEnforcesConcurrencyLimit(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 1})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)

	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_a"); err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_b"); !errors.Is(err, downloads.ErrTooManyConcurrent) {
		t.Errorf("Claim(second) error = %v, want ErrTooManyConcurrent", err)
	}
}

func TestClaimRejectsUnavailableShareAndForeignItem(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)

	other := newActiveShare(t, ctx, store, *now)
	foreign := newTextItem(t, ctx, store, other.ID, "other", *now)

	if _, _, err := svc.Claim(ctx, share.ID, foreign.ID, "cap_a"); !errors.Is(err, sessions.ErrItemNotFound) {
		t.Errorf("Claim(foreign item) error = %v, want ErrItemNotFound", err)
	}

	loaded, err := store.Shares().GetByID(ctx, share.ID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	expectedVersion := loaded.Version
	if err := loaded.Revoke(*now); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if err := store.Shares().Update(ctx, loaded, expectedVersion); err != nil {
		t.Fatalf("Shares().Update() error = %v", err)
	}

	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_a"); !errors.Is(err, shares.ErrContentUnavailable) {
		t.Errorf("Claim(revoked share) error = %v, want ErrContentUnavailable", err)
	}
}

func TestReleaseFreesSlotWithoutCounting(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 1})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)

	lease, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_a")
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	released, err := svc.Release(ctx, lease.ID, share.ID)
	if err != nil {
		t.Fatalf("Release() error = %v", err)
	}
	if released.Status != downloads.StatusReleased {
		t.Fatalf("released status = %q, want RELEASED", released.Status)
	}

	updatedShare, err := store.Shares().GetByID(ctx, share.ID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	if updatedShare.DownloadsUsed != 0 {
		t.Errorf("DownloadsUsed = %d, want 0 after release", updatedShare.DownloadsUsed)
	}

	// The slot is free again.
	if _, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_b"); err != nil {
		t.Errorf("Claim(after release) error = %v, want nil", err)
	}

	// A released lease cannot be completed.
	if _, _, err := svc.Complete(ctx, lease.ID, share.ID); !errors.Is(err, downloads.ErrNotActive) {
		t.Errorf("Complete(released) error = %v, want ErrNotActive", err)
	}
}

func TestOpenServesTextRanges(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "hello world", *now)

	read := func(offset, length int64) (string, int64) {
		t.Helper()
		reader, served, err := svc.Open(ctx, item, offset, length)
		if err != nil {
			t.Fatalf("Open(%d, %d) error = %v", offset, length, err)
		}
		defer reader.Close()
		body, err := io.ReadAll(reader)
		if err != nil {
			t.Fatalf("ReadAll() error = %v", err)
		}
		if int64(len(body)) != served {
			t.Errorf("Open(%d, %d) served = %d, read %d bytes", offset, length, served, len(body))
		}
		return string(body), served
	}

	if full, served := read(0, -1); full != "hello world" || served != 11 {
		t.Errorf("full read = %q/%d, want %q/%d", full, served, "hello world", 11)
	}
	if ranged, _ := read(6, 5); ranged != "world" {
		t.Errorf("range read = %q, want %q", ranged, "world")
	}
	if open, _ := read(6, -1); open != "world" {
		t.Errorf("open-ended read = %q, want %q", open, "world")
	}
	// A range past the end is clamped rather than rejected.
	if clamped, served := read(6, 100); clamped != "world" || served != 5 {
		t.Errorf("clamped read = %q/%d, want %q/%d", clamped, served, "world", 5)
	}
}

func TestLoadRejectsExpiredLease(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t, downloadservice.Limits{MaxConcurrent: 5, LeaseLifetime: time.Minute})
	share := newActiveShare(t, ctx, store, *now)
	item := newTextItem(t, ctx, store, share.ID, "content", *now)

	lease, _, err := svc.Claim(ctx, share.ID, item.ID, "cap_a")
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}

	*now = (*now).Add(2 * time.Minute)
	if _, err := svc.ItemForLease(ctx, lease.ID, share.ID); !errors.Is(err, downloads.ErrNotActive) {
		t.Errorf("ItemForLease(expired) error = %v, want ErrNotActive", err)
	}
}
