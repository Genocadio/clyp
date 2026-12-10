package transfers_test

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/downloads"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/transfers"
)

func TestCreateSessionWithSenderTicketRollsBackWhenTicketFails(t *testing.T) {
	ctx := context.Background()
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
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
	owner := capabilities.Capability{
		ID: "cap_owner", ShareID: share.ID, Kind: capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	_, owner.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(owner) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, owner); err != nil {
		t.Fatalf("Capabilities().Create(owner) error = %v", err)
	}
	svc := transfers.NewService(store, transfers.Limits{}, func() time.Time { return now })

	newSession := func(id string) transfers.Session {
		return transfers.Session{
			ID:                id,
			ShareID:           share.ID,
			OwnerCapabilityID: owner.ID,
			Route:             transfers.RouteDirect,
			State:             transfers.StatePending,
			CreatedAt:         now,
			UpdatedAt:         now,
			ExpiresAt:         now.Add(30 * time.Minute),
		}
	}
	var hash [32]byte
	hash[0] = 1
	ticket := transfers.SenderTicket{
		Hash:            hash,
		CapabilityID:    owner.ID,
		ShareID:         share.ID,
		ParentTokenHash: owner.TokenHash,
		Kind:            string(owner.Kind),
		Permission:      string(capabilities.PermissionInvite),
		ExpiresAt:       now.Add(30 * time.Second),
	}

	if err := svc.CreateSessionWithSenderTicket(ctx, newSession("trf_first"), ticket); err != nil {
		t.Fatalf("CreateSessionWithSenderTicket(first) error = %v", err)
	}
	// The same ticket hash cannot be stored twice, so this insert fails after
	// the second session row was already written inside the transaction.
	if err := svc.CreateSessionWithSenderTicket(ctx, newSession("trf_second"), ticket); err == nil {
		t.Fatal("CreateSessionWithSenderTicket(duplicate ticket) error = nil, want failure")
	}
	if _, err := store.Transfers().GetSessionByID(ctx, "trf_second"); !errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
		t.Fatalf("GetSessionByID(rolled back) error = %v, want %v", err, dbpkg.ErrTransferSessionNotFound)
	}
}

func TestCompleteDirectCreatesOneItemAndCountsOnce(t *testing.T) {
	ctx := context.Background()
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})

	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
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
	limit := 1
	share.DownloadLimit = &limit
	if err := store.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}
	owner := capabilities.Capability{
		ID: "cap_owner", ShareID: share.ID, Kind: capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	recipient := capabilities.Capability{
		ID: "cap_recipient", ShareID: share.ID, Kind: capabilities.KindRecipient,
		Permissions: []capabilities.Permission{capabilities.PermissionDownload},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	_, owner.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(owner) error = %v", err)
	}
	_, recipient.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(recipient) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, owner); err != nil {
		t.Fatalf("Capabilities().Create(owner) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, recipient); err != nil {
		t.Fatalf("Capabilities().Create(recipient) error = %v", err)
	}

	metadata := sessions.FileMetadata{
		Name:        "direct.txt",
		ContentType: "text/plain",
		Size:        5,
		SHA256:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	session := transfers.Session{
		ID:                    "trf_direct_test",
		ShareID:               share.ID,
		OwnerCapabilityID:     owner.ID,
		Route:                 transfers.RouteDirect,
		State:                 transfers.StateConnected,
		CreatedAt:             now,
		UpdatedAt:             now,
		ExpiresAt:             now.Add(time.Minute),
		File:                  &metadata,
		RecipientCapabilityID: "cap_recipient",
	}
	reservationService := downloadservice.NewService(store, nil, downloadservice.Limits{
		MaxConcurrent: 5,
		LeaseLifetime: time.Minute,
	}, func() time.Time { return now })
	svc := transfers.NewService(store, transfers.Limits{
		MaxFileSize:      1 << 20,
		MaxShareSize:     1 << 20,
		MaxFilesPerShare: 2,
	}, func() time.Time { return now }, reservationService)
	if err := svc.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if _, created, err := reservationService.ReserveDirect(
		ctx, share.ID, session.ID, "cap_recipient", session.ExpiresAt,
	); err != nil || !created {
		t.Fatalf("ReserveDirect() created=%v error=%v", created, err)
	}

	serverItem, err := sessions.NewTextItem(share.ID, "server.txt", "server content", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if err := store.Items().Create(ctx, serverItem); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	if _, _, err := reservationService.Claim(ctx, share.ID, serverItem.ID, "cap_server"); !errors.Is(err, downloads.ErrDownloadLimitReached) {
		t.Fatalf("Claim(server while direct reserved) error = %v, want ErrDownloadLimitReached", err)
	}

	item, updatedShare, err := svc.CompleteDirect(ctx, session, "cap_recipient", metadata.SHA256)
	if err != nil {
		t.Fatalf("CompleteDirect() error = %v", err)
	}
	if item.Delivery != sessions.DeliveryDirect || item.TransferID != session.ID || item.StorageKey != "" {
		t.Fatalf("direct item = %+v", item)
	}
	if updatedShare.DownloadsUsed != 1 {
		t.Fatalf("DownloadsUsed = %d, want 1", updatedShare.DownloadsUsed)
	}

	session.State = transfers.StateCompleted
	session.DirectItemID = item.ID
	retriedItem, retriedShare, err := svc.CompleteDirect(ctx, session, "cap_recipient", metadata.SHA256)
	if err != nil {
		t.Fatalf("CompleteDirect(retry) error = %v", err)
	}
	if retriedItem.ID != item.ID {
		t.Fatalf("retry item ID = %q, want %q", retriedItem.ID, item.ID)
	}
	if retriedShare.DownloadsUsed != 1 {
		t.Fatalf("retry DownloadsUsed = %d, want 1", retriedShare.DownloadsUsed)
	}
}

func TestCompleteDirectRejectsUnconfirmedOrUnauthorizedReceipt(t *testing.T) {
	ctx := context.Background()
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	now := time.Now().UTC().Truncate(time.Millisecond)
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
	metadata := sessions.FileMetadata{
		Name:        "direct.txt",
		ContentType: "text/plain",
		Size:        5,
		SHA256:      "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
	}
	session := transfers.Session{
		ID:                    "trf_receipt_test",
		ShareID:               share.ID,
		State:                 transfers.StateConnected,
		ExpiresAt:             now.Add(time.Minute),
		File:                  &metadata,
		RecipientCapabilityID: "cap_recipient",
	}
	svc := transfers.NewService(store, transfers.Limits{}, func() time.Time { return now })

	if _, _, err := svc.CompleteDirect(ctx, session, "other_capability", metadata.SHA256); !errors.Is(err, transfers.ErrTransferInactive) {
		t.Errorf("CompleteDirect(wrong capability) error = %v, want ErrTransferInactive", err)
	}
	if _, _, err := svc.CompleteDirect(ctx, session, "cap_recipient", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"); !errors.Is(err, transfers.ErrReceiptMismatch) {
		t.Errorf("CompleteDirect(wrong hash) error = %v, want ErrReceiptMismatch", err)
	}
	updated, err := store.Shares().GetByID(ctx, share.ID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	if updated.DownloadsUsed != 0 {
		t.Fatalf("DownloadsUsed after rejected receipts = %d, want 0", updated.DownloadsUsed)
	}
}

func TestPersistentJoinRequestExpiryAndRejection(t *testing.T) {
	fixture := newApprovalFixture(t, 0, 2)
	request, err := fixture.service.RequestRecipientJoin(fixture.ctx, fixture.session.ID, fixture.recipients[0])
	if err != nil {
		t.Fatalf("RequestRecipientJoin() error = %v", err)
	}
	repeated, err := fixture.service.RequestRecipientJoin(fixture.ctx, fixture.session.ID, fixture.recipients[0])
	if err != nil || repeated.ID != request.ID {
		t.Fatalf("repeated RequestRecipientJoin() = %+v, %v; want same request", repeated, err)
	}

	fixture.now = request.ExpiresAt
	if _, err := fixture.service.ApproveRecipientJoin(
		fixture.ctx, fixture.session.ID, request.ID, fixture.owner.ID,
	); !errors.Is(err, transfers.ErrJoinRequestExpired) {
		t.Fatalf("ApproveRecipientJoin(expired) error = %v, want ErrJoinRequestExpired", err)
	}
	expired, err := fixture.service.RequestRecipientJoin(fixture.ctx, fixture.session.ID, fixture.recipients[0])
	if err != nil || expired.Status != transfers.JoinRequestExpired {
		t.Fatalf("RequestRecipientJoin(expired retry) = %+v, %v; want expired", expired, err)
	}

	rejectedRequest, err := fixture.service.RequestRecipientJoin(fixture.ctx, fixture.session.ID, fixture.recipients[1])
	if err != nil {
		t.Fatalf("RequestRecipientJoin(second recipient) error = %v", err)
	}
	for range 2 {
		rejected, err := fixture.service.RejectRecipientJoin(
			fixture.ctx, fixture.session.ID, rejectedRequest.ID, fixture.owner.ID,
		)
		if err != nil || rejected.Status != transfers.JoinRequestRejected {
			t.Fatalf("RejectRecipientJoin() = %+v, %v; want rejected", rejected, err)
		}
	}
	if _, err := fixture.service.ApproveRecipientJoin(
		fixture.ctx, fixture.session.ID, rejectedRequest.ID, fixture.owner.ID,
	); !errors.Is(err, transfers.ErrJoinRequestConflict) {
		t.Fatalf("ApproveRecipientJoin(rejected) error = %v, want ErrJoinRequestConflict", err)
	}
}

func TestTransferLifecyclePersistsAndRejectsStaleState(t *testing.T) {
	fixture := newApprovalFixture(t, 0, 1)
	session := fixture.session
	if err := session.BeginSignaling(fixture.now.Add(time.Second)); err != nil {
		t.Fatalf("BeginSignaling() error = %v", err)
	}
	if err := fixture.service.SaveSession(fixture.ctx, session); err != nil {
		t.Fatalf("SaveSession(signaling) error = %v", err)
	}

	restored, err := fixture.service.LoadSessions(fixture.ctx)
	if err != nil || len(restored) != 1 || restored[0].State != transfers.StateSignaling {
		t.Fatalf("LoadSessions() = %+v, %v; want persisted signaling state", restored, err)
	}
	if err := fixture.service.SaveSession(fixture.ctx, fixture.session); !errors.Is(err, transfers.ErrTransferInactive) {
		t.Fatalf("SaveSession(stale pending state) error = %v, want ErrTransferInactive", err)
	}
}

func TestConcurrentPersistentApprovalsReserveOneDownloadSlot(t *testing.T) {
	fixture := newApprovalFixture(t, 1, 2)
	requests := make([]transfers.JoinRequest, 0, len(fixture.recipients))
	for _, recipient := range fixture.recipients {
		request, err := fixture.service.RequestRecipientJoin(fixture.ctx, fixture.session.ID, recipient)
		if err != nil {
			t.Fatalf("RequestRecipientJoin() error = %v", err)
		}
		requests = append(requests, request)
	}

	errs := make([]error, len(requests))
	var wg sync.WaitGroup
	for i := range requests {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, errs[i] = fixture.service.ApproveRecipientJoin(
				fixture.ctx, fixture.session.ID, requests[i].ID, fixture.owner.ID,
			)
		}(i)
	}
	wg.Wait()
	successes := 0
	for _, err := range errs {
		if err == nil {
			successes++
		} else if !errors.Is(err, transfers.ErrJoinRequestConflict) {
			t.Fatalf("ApproveRecipientJoin() error = %v, want nil or ErrJoinRequestConflict", err)
		}
	}
	if successes != 1 {
		t.Fatalf("successful approvals = %d, want exactly 1 (errors: %v)", successes, errs)
	}

	reservation, err := fixture.store.Downloads().GetByTransferID(fixture.ctx, fixture.session.ID)
	if err != nil {
		t.Fatalf("GetByTransferID() error = %v", err)
	}
	if reservation.Status != downloads.StatusActive ||
		(reservation.CapabilityID != fixture.recipients[0].ID && reservation.CapabilityID != fixture.recipients[1].ID) {
		t.Fatalf("reservation = %+v; want one active approved recipient", reservation)
	}
	persisted, err := fixture.store.Transfers().GetSessionByID(fixture.ctx, fixture.session.ID)
	if err != nil {
		t.Fatalf("GetSessionByID() error = %v", err)
	}
	if persisted.RecipientCapabilityID != reservation.CapabilityID {
		t.Fatalf("persisted binding = %q, reservation capability = %q", persisted.RecipientCapabilityID, reservation.CapabilityID)
	}
}

func TestPersistentJoinRequestCapacity(t *testing.T) {
	fixture := newApprovalFixture(t, 0, 11)
	for i := 0; i < 10; i++ {
		if _, err := fixture.service.RequestRecipientJoin(fixture.ctx, fixture.session.ID, fixture.recipients[i]); err != nil {
			t.Fatalf("RequestRecipientJoin(%d) error = %v", i, err)
		}
	}
	if _, err := fixture.service.RequestRecipientJoin(
		fixture.ctx, fixture.session.ID, fixture.recipients[10],
	); !errors.Is(err, transfers.ErrJoinRequestCapacity) {
		t.Fatalf("RequestRecipientJoin(over limit) error = %v, want ErrJoinRequestCapacity", err)
	}
}

func TestPersistentTicketConsumptionIsOneUse(t *testing.T) {
	fixture := newApprovalFixture(t, 0, 1)
	hash := [32]byte{1, 2, 3}
	expiresAt := fixture.now.Add(time.Minute)
	if err := fixture.service.PersistTicket(
		fixture.ctx, fixture.session.ID, hash, "sender",
		fixture.owner.ID, fixture.share.ID, fixture.owner.TokenHash,
		string(capabilities.KindManagement),
		string(capabilities.PermissionInvite),
		expiresAt,
	); err != nil {
		t.Fatalf("PersistTicket() error = %v", err)
	}
	capabilityID, shareID, role, kind, permission, tokenHash, err :=
		fixture.service.ConsumeTicket(fixture.ctx, fixture.session.ID, hash, fixture.now)
	if err != nil {
		t.Fatalf("ConsumeTicket() error = %v", err)
	}
	if capabilityID != fixture.owner.ID || shareID != fixture.share.ID ||
		role != "sender" || kind != string(capabilities.KindManagement) ||
		permission != string(capabilities.PermissionInvite) ||
		tokenHash != fixture.owner.TokenHash {
		t.Fatalf("consumed ticket returned capability=%q share=%q role=%q kind=%q permission=%q",
			capabilityID, shareID, role, kind, permission)
	}
	if _, _, _, _, _, _, err := fixture.service.ConsumeTicket(
		fixture.ctx, fixture.session.ID, hash, fixture.now,
	); !errors.Is(err, transfers.ErrTicketNotFound) {
		t.Fatalf("ConsumeTicket(reuse) error = %v, want ErrTicketNotFound", err)
	}
}

type approvalFixture struct {
	ctx        context.Context
	now        time.Time
	store      *sqlitedb.Store
	service    *transfers.Service
	share      sessions.Share
	owner      capabilities.Capability
	recipients []capabilities.Capability
	session    transfers.Session
}

func newApprovalFixture(t *testing.T, downloadLimit, recipientCount int) *approvalFixture {
	t.Helper()
	ctx := context.Background()
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	fixture := &approvalFixture{
		ctx:   ctx,
		now:   time.Now().UTC().Truncate(time.Millisecond),
		store: store,
	}
	share, err := sessions.NewShare(fixture.now.Add(-time.Hour), fixture.now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(fixture.now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(fixture.now, time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if downloadLimit > 0 {
		share.DownloadLimit = &downloadLimit
	}
	if err := store.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}
	fixture.share = share
	fixture.owner = fixture.capability(t, "cap_owner", capabilities.KindManagement, capabilities.PermissionInvite)
	if err := store.Capabilities().Create(ctx, fixture.owner); err != nil {
		t.Fatalf("Capabilities().Create(owner) error = %v", err)
	}
	fixture.recipients = make([]capabilities.Capability, recipientCount)
	for i := range fixture.recipients {
		fixture.recipients[i] = fixture.capability(
			t, "cap_recipient_"+string(rune('a'+i)), capabilities.KindRecipient, capabilities.PermissionDownload,
		)
		if err := store.Capabilities().Create(ctx, fixture.recipients[i]); err != nil {
			t.Fatalf("Capabilities().Create(recipient %d) error = %v", i, err)
		}
	}

	reservations := downloadservice.NewService(store, nil, downloadservice.Limits{
		MaxConcurrent: 5,
		LeaseLifetime: 5 * time.Minute,
	}, func() time.Time { return fixture.now })
	fixture.service = transfers.NewService(
		store, transfers.Limits{}, func() time.Time { return fixture.now }, reservations,
	)
	session, err := transfers.NewSession(
		share.ID, transfers.RouteDirect, fixture.now, fixture.now.Add(5*time.Minute),
	)
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	session.OwnerCapabilityID = fixture.owner.ID
	fixture.session = session
	if err := fixture.service.CreateSession(ctx, session); err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	return fixture
}

func (f *approvalFixture) capability(t *testing.T, id string, kind capabilities.Kind, permission capabilities.Permission) capabilities.Capability {
	t.Helper()
	_, tokenHash, err := capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken() error = %v", err)
	}
	return capabilities.Capability{
		ID:          id,
		ShareID:     f.share.ID,
		Kind:        kind,
		Permissions: []capabilities.Permission{permission},
		TokenHash:   tokenHash,
		CreatedAt:   f.now.Add(-time.Minute),
		ExpiresAt:   *f.share.ExpiresAt,
	}
}
