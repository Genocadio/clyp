package repositorytest

import (
	"context"
	"errors"
	"testing"
	"time"

	"clyp.app/backend/internal/access"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/sessions"
)

func testAccessRepository(t *testing.T, newRepository Factory) {
	t.Run("create and lookup code", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share := mustActiveShare(t, now, time.Hour)
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Shares().Create() error = %v", err)
		}

		code := access.Code{
			ID:         "cod_test",
			ShareID:    share.ID,
			KeyVersion: 1,
			LookupHash: "hash-1",
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}
		if err := repo.Access().CreateCode(ctx, code); err != nil {
			t.Fatalf("CreateCode() error = %v", err)
		}

		byID, err := repo.Access().GetCodeByID(ctx, code.ID)
		if err != nil {
			t.Fatalf("GetCodeByID() error = %v", err)
		}
		assertCodeEqual(t, byID, code)

		byLookup, err := repo.Access().GetCodeByLookup(ctx, code.LookupHash)
		if err != nil {
			t.Fatalf("GetCodeByLookup() error = %v", err)
		}
		assertCodeEqual(t, byLookup, code)

		if err := repo.Access().CreateCode(ctx, code); !errors.Is(err, access.ErrConflict) {
			t.Errorf("CreateCode(duplicate) error = %v, want ErrConflict", err)
		}
		if _, err := repo.Access().GetCodeByLookup(ctx, "missing"); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("GetCodeByLookup(missing) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("expired codes and revocation", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share := mustActiveShare(t, now, time.Hour)
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Shares().Create() error = %v", err)
		}

		live := access.Code{
			ID:         "cod_live",
			ShareID:    share.ID,
			KeyVersion: 2,
			LookupHash: "hash-live",
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}
		stale := access.Code{
			ID:         "cod_stale",
			ShareID:    share.ID,
			KeyVersion: 1,
			LookupHash: "hash-stale",
			CreatedAt:  now.Add(-2 * time.Hour),
			ExpiresAt:  now.Add(-time.Hour),
		}
		for _, code := range []access.Code{live, stale} {
			if err := repo.Access().CreateCode(ctx, code); err != nil {
				t.Fatalf("CreateCode(%s) error = %v", code.ID, err)
			}
		}

		expired, err := repo.Access().ListExpiredCodes(ctx, now, 10)
		if err != nil {
			t.Fatalf("ListExpiredCodes() error = %v", err)
		}
		if len(expired) != 1 || expired[0].ID != stale.ID {
			t.Fatalf("ListExpiredCodes() = %v, want only %q", codeIDs(expired), stale.ID)
		}

		if err := repo.Access().RevokeCode(ctx, live.ID, now); err != nil {
			t.Fatalf("RevokeCode() error = %v", err)
		}
		revoked, err := repo.Access().GetCodeByID(ctx, live.ID)
		if err != nil {
			t.Fatalf("GetCodeByID() error = %v", err)
		}
		if revoked.RevokedAt == nil {
			t.Error("RevokedAt = nil, want a revocation time")
		}
		if revoked.Active(now) {
			t.Error("Active() = true for a revoked code")
		}
		// Revocation is idempotent.
		if err := repo.Access().RevokeCode(ctx, live.ID, now); err != nil {
			t.Errorf("RevokeCode(again) error = %v, want nil", err)
		}
		if err := repo.Access().RevokeCode(ctx, "cod_missing", now); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("RevokeCode(missing) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("request lifecycle", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share := mustActiveShare(t, now, time.Hour)
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Shares().Create() error = %v", err)
		}
		code := access.Code{
			ID:         "cod_flow",
			ShareID:    share.ID,
			KeyVersion: 1,
			LookupHash: "hash-flow",
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}
		if err := repo.Access().CreateCode(ctx, code); err != nil {
			t.Fatalf("CreateCode() error = %v", err)
		}

		request := access.Request{
			ID:        "req_flow",
			ShareID:   share.ID,
			CodeID:    code.ID,
			Status:    access.RequestPending,
			CreatedAt: now,
			ExpiresAt: now.Add(5 * time.Minute),
		}
		if err := repo.Access().CreateRequest(ctx, request); err != nil {
			t.Fatalf("CreateRequest() error = %v", err)
		}

		open, err := repo.Access().GetOpenRequestByCode(ctx, code.ID, now)
		if err != nil {
			t.Fatalf("GetOpenRequestByCode() error = %v", err)
		}
		if open.ID != request.ID || open.Status != access.RequestPending {
			t.Fatalf("open request = %+v, want pending %q", open, request.ID)
		}

		if err := repo.Access().ApproveRequest(ctx, request.ID, now); err != nil {
			t.Fatalf("ApproveRequest() error = %v", err)
		}
		approved, err := repo.Access().GetRequestByID(ctx, request.ID)
		if err != nil {
			t.Fatalf("GetRequestByID() error = %v", err)
		}
		if approved.Status != access.RequestApproved || approved.DecidedAt == nil {
			t.Fatalf("approved request = %+v, want APPROVED with decision time", approved)
		}

		// Approving twice is idempotent; rejecting a decided request is not.
		if err := repo.Access().ApproveRequest(ctx, request.ID, now); err != nil {
			t.Errorf("ApproveRequest(again) error = %v, want nil", err)
		}
		if err := repo.Access().RejectRequest(ctx, request.ID, now); !errors.Is(err, access.ErrInvalidTransition) {
			t.Errorf("RejectRequest(approved) error = %v, want ErrInvalidTransition", err)
		}

		if err := repo.Access().ConsumeRequest(ctx, request.ID, now); err != nil {
			t.Fatalf("ConsumeRequest() error = %v", err)
		}
		consumed, err := repo.Access().GetRequestByID(ctx, request.ID)
		if err != nil {
			t.Fatalf("GetRequestByID() error = %v", err)
		}
		if consumed.Status != access.RequestConsumed || consumed.ConsumedAt == nil {
			t.Fatalf("consumed request = %+v, want CONSUMED with consumption time", consumed)
		}
		if err := repo.Access().ConsumeRequest(ctx, request.ID, now); err != nil {
			t.Errorf("ConsumeRequest(again) error = %v, want nil", err)
		}
		// A consumed request is no longer open.
		if _, err := repo.Access().GetOpenRequestByCode(ctx, code.ID, now); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("GetOpenRequestByCode(consumed) error = %v, want ErrNotFound", err)
		}

		if err := repo.Access().DeleteRequestsByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteRequestsByShare() error = %v", err)
		}
		if _, err := repo.Access().GetRequestByID(ctx, request.ID); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("GetRequestByID(after delete) error = %v, want ErrNotFound", err)
		}

		if err := repo.Access().DeleteCodesByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteCodesByShare() error = %v", err)
		}
		if _, err := repo.Access().GetCodeByID(ctx, code.ID); !errors.Is(err, access.ErrNotFound) {
			t.Errorf("GetCodeByID(after delete) error = %v, want ErrNotFound", err)
		}
	})

	t.Run("expired request listing", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share := mustActiveShare(t, now, time.Hour)
		if err := repo.Shares().Create(ctx, share); err != nil {
			t.Fatalf("Shares().Create() error = %v", err)
		}
		code := access.Code{
			ID:         "cod_exp",
			ShareID:    share.ID,
			KeyVersion: 1,
			LookupHash: "hash-exp",
			CreatedAt:  now,
			ExpiresAt:  now.Add(10 * time.Minute),
		}
		if err := repo.Access().CreateCode(ctx, code); err != nil {
			t.Fatalf("CreateCode() error = %v", err)
		}

		stale := access.Request{
			ID:        "req_exp",
			ShareID:   share.ID,
			CodeID:    code.ID,
			Status:    access.RequestPending,
			CreatedAt: now.Add(-10 * time.Minute),
			ExpiresAt: now.Add(-5 * time.Minute),
		}
		if err := repo.Access().CreateRequest(ctx, stale); err != nil {
			t.Fatalf("CreateRequest() error = %v", err)
		}

		expired, err := repo.Access().ListExpiredRequests(ctx, now, 10)
		if err != nil {
			t.Fatalf("ListExpiredRequests() error = %v", err)
		}
		if len(expired) != 1 || expired[0].ID != stale.ID {
			t.Fatalf("ListExpiredRequests() = %v, want only %q", requestIDs(expired), stale.ID)
		}

		if err := repo.Access().ExpireRequest(ctx, stale.ID, now); err != nil {
			t.Fatalf("ExpireRequest() error = %v", err)
		}
		expiredRequest, err := repo.Access().GetRequestByID(ctx, stale.ID)
		if err != nil {
			t.Fatalf("GetRequestByID() error = %v", err)
		}
		if expiredRequest.Status != access.RequestExpired {
			t.Errorf("Status = %q, want %q", expiredRequest.Status, access.RequestExpired)
		}
	})
}

func testDownloadRepository(t *testing.T, newRepository Factory) {
	t.Run("create and get lease", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, item := seedDownloadableItem(t, ctx, repo, now)

		lease := downloads.Lease{
			ID:           "dll_one",
			ShareID:      share.ID,
			ItemID:       item.ID,
			Route:        downloads.RouteServer,
			CapabilityID: "cap_one",
			Status:       downloads.StatusActive,
			CreatedAt:    now,
			ExpiresAt:    now.Add(5 * time.Minute),
		}
		if err := repo.Downloads().Create(ctx, lease); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		got, err := repo.Downloads().GetByID(ctx, lease.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		assertLeaseEqual(t, got, lease)

		if err := repo.Downloads().Create(ctx, lease); !errors.Is(err, downloads.ErrConflict) {
			t.Errorf("Create(duplicate) error = %v, want ErrConflict", err)
		}
		if _, err := repo.Downloads().GetByID(ctx, "dll_missing"); !errors.Is(err, downloads.ErrNotFound) {
			t.Errorf("GetByID(missing) error = %v, want ErrNotFound", err)
		}

		active, err := repo.Downloads().CountActiveByShare(ctx, share.ID, now)
		if err != nil {
			t.Fatalf("CountActiveByShare() error = %v", err)
		}
		if active != 1 {
			t.Errorf("CountActiveByShare() = %d, want 1", active)
		}

		direct := downloads.Lease{
			ID:           "dvr_one",
			ShareID:      share.ID,
			TransferID:   "trf_one",
			Route:        downloads.RouteDirect,
			CapabilityID: "cap_recipient",
			Status:       downloads.StatusActive,
			CreatedAt:    now,
			ExpiresAt:    now.Add(5 * time.Minute),
		}
		if err := repo.Downloads().Create(ctx, direct); err != nil {
			t.Fatalf("Create(direct reservation) error = %v", err)
		}
		gotDirect, err := repo.Downloads().GetByTransferID(ctx, direct.TransferID)
		if err != nil {
			t.Fatalf("GetByTransferID() error = %v", err)
		}
		assertLeaseEqual(t, gotDirect, direct)
		active, err = repo.Downloads().CountActiveByShare(ctx, share.ID, now)
		if err != nil {
			t.Fatalf("CountActiveByShare(after direct) error = %v", err)
		}
		if active != 2 {
			t.Errorf("CountActiveByShare() = %d, want 2 across both routes", active)
		}
		if err := repo.Downloads().TransferToServer(ctx, direct.ID); err != nil {
			t.Fatalf("TransferToServer() error = %v", err)
		}
		moved, err := repo.Downloads().GetByTransferID(ctx, direct.TransferID)
		if err != nil {
			t.Fatalf("GetByTransferID(after route change) error = %v", err)
		}
		if moved.Route != downloads.RouteServer || moved.TransferID != direct.TransferID || moved.ID != direct.ID {
			t.Fatalf("reservation after route change = %+v, want same active reservation on server route", moved)
		}
	})

	t.Run("complete release and expire", func(t *testing.T) {
		ctx := context.Background()
		repo := newRepository(t)
		now := time.Now().UTC().Truncate(time.Millisecond)

		share, item := seedDownloadableItem(t, ctx, repo, now)

		completed := downloads.Lease{
			ID:        "dll_done",
			ShareID:   share.ID,
			ItemID:    item.ID,
			Route:     downloads.RouteServer,
			Status:    downloads.StatusActive,
			CreatedAt: now,
			ExpiresAt: now.Add(5 * time.Minute),
		}
		if err := repo.Downloads().Create(ctx, completed); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := repo.Downloads().Complete(ctx, completed.ID, now); err != nil {
			t.Fatalf("Complete() error = %v", err)
		}
		got, err := repo.Downloads().GetByID(ctx, completed.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if got.Status != downloads.StatusCompleted || got.CompletedAt == nil {
			t.Fatalf("completed lease = %+v, want COMPLETED with completion time", got)
		}
		if err := repo.Downloads().Complete(ctx, completed.ID, now); err != nil {
			t.Errorf("Complete(again) error = %v, want nil", err)
		}

		released := downloads.Lease{
			ID:        "dll_free",
			ShareID:   share.ID,
			ItemID:    item.ID,
			Route:     downloads.RouteServer,
			Status:    downloads.StatusActive,
			CreatedAt: now,
			ExpiresAt: now.Add(5 * time.Minute),
		}
		if err := repo.Downloads().Create(ctx, released); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		if err := repo.Downloads().Release(ctx, released.ID, now); err != nil {
			t.Fatalf("Release() error = %v", err)
		}
		releasedLease, err := repo.Downloads().GetByID(ctx, released.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if releasedLease.Status != downloads.StatusReleased || releasedLease.ReleasedAt == nil {
			t.Fatalf("released lease = %+v, want RELEASED with release time", releasedLease)
		}
		if err := repo.Downloads().Release(ctx, released.ID, now); err != nil {
			t.Errorf("Release(again) error = %v, want nil", err)
		}

		expired := downloads.Lease{
			ID:        "dll_stale",
			ShareID:   share.ID,
			ItemID:    item.ID,
			Route:     downloads.RouteServer,
			Status:    downloads.StatusActive,
			CreatedAt: now.Add(-10 * time.Minute),
			ExpiresAt: now.Add(-time.Minute),
		}
		if err := repo.Downloads().Create(ctx, expired); err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		expiredLeases, err := repo.Downloads().ListExpired(ctx, now, 10)
		if err != nil {
			t.Fatalf("ListExpired() error = %v", err)
		}
		if len(expiredLeases) != 1 || expiredLeases[0].ID != expired.ID {
			t.Fatalf("ListExpired() = %v, want only %q", leaseIDs(expiredLeases), expired.ID)
		}

		if err := repo.Downloads().Expire(ctx, expired.ID, now); err != nil {
			t.Fatalf("Expire() error = %v", err)
		}
		expiredLease, err := repo.Downloads().GetByID(ctx, expired.ID)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if expiredLease.Status != downloads.StatusExpired {
			t.Errorf("Status = %q, want %q", expiredLease.Status, downloads.StatusExpired)
		}

		if err := repo.Downloads().DeleteByShare(ctx, share.ID); err != nil {
			t.Fatalf("DeleteByShare() error = %v", err)
		}
		if _, err := repo.Downloads().GetByID(ctx, completed.ID); !errors.Is(err, downloads.ErrNotFound) {
			t.Errorf("GetByID(after delete) error = %v, want ErrNotFound", err)
		}
	})
}

func seedDownloadableItem(t *testing.T, ctx context.Context, repo dbpkg.Repository, now time.Time) (sessions.Share, sessions.Item) {
	t.Helper()

	share := mustActiveShare(t, now, time.Hour)
	if err := repo.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}

	item, err := sessions.NewFileItem(share.ID, "note.txt", "text/plain", "objects/note.txt", 12, now)
	if err != nil {
		t.Fatalf("NewFileItem() error = %v", err)
	}
	if err := repo.Items().Create(ctx, item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	return share, item
}

func assertCodeEqual(t *testing.T, got, want access.Code) {
	t.Helper()

	if got.ID != want.ID || got.ShareID != want.ShareID {
		t.Errorf("code identity = %q/%q, want %q/%q", got.ID, got.ShareID, want.ID, want.ShareID)
	}
	if got.KeyVersion != want.KeyVersion || got.LookupHash != want.LookupHash {
		t.Errorf("code lookup = v%d/%q, want v%d/%q", got.KeyVersion, got.LookupHash, want.KeyVersion, want.LookupHash)
	}
	assertTimeEqual(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTimeEqual(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtrEqual(t, "RevokedAt", got.RevokedAt, want.RevokedAt)
}

func assertLeaseEqual(t *testing.T, got, want downloads.Lease) {
	t.Helper()

	wantRoute := want.Route
	if wantRoute == "" {
		wantRoute = downloads.RouteServer
	}
	if got.ID != want.ID || got.ShareID != want.ShareID || got.ItemID != want.ItemID ||
		got.TransferID != want.TransferID || got.Route != wantRoute {
		t.Errorf("reservation identity = %q/%q/%q/%q/%q, want %q/%q/%q/%q/%q",
			got.ID, got.ShareID, got.ItemID, got.TransferID, got.Route,
			want.ID, want.ShareID, want.ItemID, want.TransferID, wantRoute)
	}
	if got.CapabilityID != want.CapabilityID || got.Status != want.Status {
		t.Errorf("lease = %q/%q, want %q/%q", got.CapabilityID, got.Status, want.CapabilityID, want.Status)
	}
	assertTimeEqual(t, "CreatedAt", got.CreatedAt, want.CreatedAt)
	assertTimeEqual(t, "ExpiresAt", got.ExpiresAt, want.ExpiresAt)
	assertTimePtrEqual(t, "CompletedAt", got.CompletedAt, want.CompletedAt)
	assertTimePtrEqual(t, "ReleasedAt", got.ReleasedAt, want.ReleasedAt)
}

func codeIDs(codes []access.Code) []string {
	ids := make([]string, 0, len(codes))
	for _, code := range codes {
		ids = append(ids, code.ID)
	}
	return ids
}

func requestIDs(requests []access.Request) []string {
	ids := make([]string, 0, len(requests))
	for _, request := range requests {
		ids = append(ids, request.ID)
	}
	return ids
}

func leaseIDs(leases []downloads.Lease) []string {
	ids := make([]string, 0, len(leases))
	for _, lease := range leases {
		ids = append(ids, lease.ID)
	}
	return ids
}
