package service_test

import (
	"bytes"
	"clyp.app/backend/internal/damm"
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/sessions"
)

func newHarness(t *testing.T) (dbpkg.Store, *accessservice.Service, *time.Time) {
	t.Helper()

	return newHarnessWith(t, accessservice.Limits{
		CodeLifetime:       10 * time.Minute,
		PendingLifetime:    5 * time.Minute,
		CapabilityLifetime: 30 * time.Minute,
	})
}

func newHarnessWith(t *testing.T, limits accessservice.Limits) (dbpkg.Store, *accessservice.Service, *time.Time) {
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

	manager, err := access.NewCodeManager(7, 1, map[int][]byte{1: bytes.Repeat([]byte{0x11}, 32)})
	if err != nil {
		t.Fatalf("NewCodeManager() error = %v", err)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	clock := func() time.Time { return now }
	limiter := abuse.NewLimiter(clock)
	svc := accessservice.NewService(store, manager, limits, clock, accessservice.WithLimiter(limiter))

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

// updateShare applies a mutation with the share's current version as the
// optimistic expectation.
func updateShare(t *testing.T, ctx context.Context, store dbpkg.Store, shareID string, mutate func(*sessions.Share)) sessions.Share {
	t.Helper()

	share, err := store.Shares().GetByID(ctx, shareID)
	if err != nil {
		t.Fatalf("Shares().GetByID() error = %v", err)
	}
	expectedVersion := share.Version
	mutate(&share)
	if err := store.Shares().Update(ctx, share, expectedVersion); err != nil {
		t.Fatalf("Shares().Update() error = %v", err)
	}
	return share
}

func TestIssueAndResolveCode(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}
	if len(issued.Plaintext) != 7 || !damm.Valid(issued.Plaintext) {
		t.Fatalf("code = %q, want six digits plus a valid check digit", issued.Plaintext)
	}
	for _, r := range issued.Plaintext {
		if r < '0' || r > '9' {
			t.Fatalf("code %q contains a non-digit", issued.Plaintext)
		}
	}

	// Only the keyed lookup value is stored, never the code itself.
	stored, err := store.Access().GetCodeByID(ctx, issued.Code.ID)
	if err != nil {
		t.Fatalf("GetCodeByID() error = %v", err)
	}
	if stored.LookupHash == "" || stored.LookupHash == issued.Plaintext {
		t.Errorf("LookupHash = %q, want a keyed hash distinct from the code", stored.LookupHash)
	}

	resolved, err := svc.Resolve(ctx, issued.Plaintext, "client")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if resolved.Share.ID != share.ID {
		t.Errorf("resolved share = %q, want %q", resolved.Share.ID, share.ID)
	}
	if !resolved.RequiresApproval {
		t.Error("RequiresApproval = false, want true by default")
	}
	if resolved.RequiresPIN {
		t.Error("RequiresPIN = true, want false without a PIN")
	}
}

func TestReservedRoomCodeCanBeBoundAndReusedAfterExpiry(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	issued, err := svc.IssueCodeWithPlaintext(ctx, share.ID, "1234566")
	if err != nil {
		t.Fatalf("IssueCodeWithPlaintext() error = %v", err)
	}
	if issued.Plaintext != "1234566" {
		t.Fatalf("issued code = %q, want 1234566", issued.Plaintext)
	}
	resolved, err := svc.Resolve(ctx, "1234566", "client")
	if err != nil || resolved.Share.ID != share.ID {
		t.Fatalf("Resolve(bound code) = %#v, %v", resolved, err)
	}
	if inUse, err := svc.CodeInUse(ctx, "1234566"); err != nil || !inUse {
		t.Fatalf("CodeInUse(active) = %v, %v; want true", inUse, err)
	}

	*now = now.Add(11 * time.Minute)
	if inUse, err := svc.CodeInUse(ctx, "1234566"); err != nil || inUse {
		t.Fatalf("CodeInUse(expired) = %v, %v; want false", inUse, err)
	}
	if _, err := store.Access().GetCodeByID(ctx, issued.Code.ID); !errors.Is(err, access.ErrNotFound) {
		t.Fatalf("expired code lookup error = %v, want access.ErrNotFound", err)
	}
}

func TestReservedCodeNeedsValidCheckDigit(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)
	for _, bad := range []string{"123456", "1234567", "1234656"} { // legacy length, wrong check digit, transposition
		if _, err := svc.IssueCodeWithPlaintext(ctx, share.ID, bad); err == nil {
			t.Errorf("IssueCodeWithPlaintext(%q) error = nil, want rejection", bad)
		}
	}
}

func TestIssueCodeRejectsTerminalShare(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	updateShare(t, ctx, store, share.ID, func(s *sessions.Share) {
		if err := s.Revoke(*now); err != nil {
			t.Fatalf("Revoke() error = %v", err)
		}
	})

	if _, err := svc.IssueCode(ctx, share.ID); !errors.Is(err, accessservice.ErrShareNotAccessible) {
		t.Errorf("IssueCode() error = %v, want ErrShareNotAccessible", err)
	}
}

func TestResolveRejectsUnknownMalformedAndExpiredCodes(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	for _, code := range []string{"00000000", "123", "", "abcdefgh"} {
		if _, err := svc.Resolve(ctx, code, "client"); !errors.Is(err, accessservice.ErrCodeUnavailable) {
			t.Errorf("Resolve(%q) error = %v, want ErrCodeUnavailable", code, err)
		}
	}

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}
	*now = (*now).Add(11 * time.Minute)
	if _, err := svc.Resolve(ctx, issued.Plaintext, "client"); !errors.Is(err, accessservice.ErrCodeUnavailable) {
		t.Errorf("Resolve(expired) error = %v, want ErrCodeUnavailable", err)
	}
}

func TestClaimRequiresSenderApproval(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}

	// Claiming before a request exists must not issue a capability.
	if _, err := svc.Claim(ctx, issued.Plaintext, "", "client"); !errors.Is(err, accessservice.ErrApprovalRequired) {
		t.Fatalf("Claim(no request) error = %v, want ErrApprovalRequired", err)
	}

	request, err := svc.RequestAccess(ctx, issued.Plaintext, "client")
	if err != nil {
		t.Fatalf("RequestAccess() error = %v", err)
	}
	if request.Status != access.RequestPending {
		t.Fatalf("request status = %q, want PENDING", request.Status)
	}

	// Requesting twice returns the same open request instead of a duplicate.
	again, err := svc.RequestAccess(ctx, issued.Plaintext, "client")
	if err != nil {
		t.Fatalf("RequestAccess(again) error = %v", err)
	}
	if again.ID != request.ID {
		t.Errorf("second request id = %q, want %q", again.ID, request.ID)
	}

	if _, err := svc.Claim(ctx, issued.Plaintext, "", "client"); !errors.Is(err, accessservice.ErrApprovalPending) {
		t.Fatalf("Claim(pending) error = %v, want ErrApprovalPending", err)
	}

	// A request is only decidable by the share that owns it.
	if _, err := svc.ApproveRequest(ctx, "shr_other", request.ID); !errors.Is(err, accessservice.ErrRequestNotFound) {
		t.Errorf("ApproveRequest(other share) error = %v, want ErrRequestNotFound", err)
	}

	approved, err := svc.ApproveRequest(ctx, share.ID, request.ID)
	if err != nil {
		t.Fatalf("ApproveRequest() error = %v", err)
	}
	if approved.Status != access.RequestApproved {
		t.Fatalf("approved status = %q, want APPROVED", approved.Status)
	}

	grant, err := svc.Claim(ctx, issued.Plaintext, "", "client")
	if err != nil {
		t.Fatalf("Claim(approved) error = %v", err)
	}
	if grant.Token == "" {
		t.Fatal("Claim() returned an empty capability token")
	}
	if grant.Capability.Kind != capabilities.KindRecipient {
		t.Errorf("capability kind = %q, want %q", grant.Capability.Kind, capabilities.KindRecipient)
	}
	if !grant.Capability.Has(capabilities.PermissionDownload) {
		t.Error("recipient capability is missing the download permission")
	}
	if grant.Capability.ShareID != share.ID {
		t.Errorf("capability share = %q, want %q", grant.Capability.ShareID, share.ID)
	}

	// The stored capability resolves from the token hash.
	stored, err := store.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(grant.Token))
	if err != nil {
		t.Fatalf("GetByTokenHash() error = %v", err)
	}
	if stored.ID != grant.Capability.ID {
		t.Errorf("stored capability = %q, want %q", stored.ID, grant.Capability.ID)
	}

	// The approval is single use, so a second claim needs a new approval.
	if _, err := svc.Claim(ctx, issued.Plaintext, "", "client"); !errors.Is(err, accessservice.ErrApprovalRequired) {
		t.Errorf("Claim(second) error = %v, want ErrApprovalRequired", err)
	}
}

func TestClaimWithoutApprovalRequirement(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)
	updateShare(t, ctx, store, share.ID, func(s *sessions.Share) { s.RequireApproval = false })

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}
	if _, err := svc.RequestAccess(ctx, issued.Plaintext, "client"); !errors.Is(err, accessservice.ErrApprovalNotRequired) {
		t.Errorf("RequestAccess() error = %v, want ErrApprovalNotRequired", err)
	}

	grant, err := svc.Claim(ctx, issued.Plaintext, "", "client")
	if err != nil {
		t.Fatalf("Claim() error = %v", err)
	}
	if grant.Capability.ExpiresAt.After((*now).Add(30 * time.Minute)) {
		t.Errorf("capability expiry = %v, want at most the capability lifetime", grant.Capability.ExpiresAt)
	}
}

func TestClaimEnforcesPIN(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	hash, err := access.HashPIN("1234", access.DefaultPINParams())
	if err != nil {
		t.Fatalf("HashPIN() error = %v", err)
	}
	updateShare(t, ctx, store, share.ID, func(s *sessions.Share) {
		s.RequireApproval = false
		if err := s.SetPIN(*now, hash); err != nil {
			t.Fatalf("SetPIN() error = %v", err)
		}
	})

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}

	resolved, err := svc.Resolve(ctx, issued.Plaintext, "client")
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if !resolved.RequiresPIN {
		t.Fatal("RequiresPIN = false, want true")
	}

	if _, err := svc.Claim(ctx, issued.Plaintext, "", "client"); !errors.Is(err, accessservice.ErrPINRequired) {
		t.Errorf("Claim(no pin) error = %v, want ErrPINRequired", err)
	}
	if _, err := svc.Claim(ctx, issued.Plaintext, "9999", "client"); !errors.Is(err, accessservice.ErrInvalidPIN) {
		t.Errorf("Claim(wrong pin) error = %v, want ErrInvalidPIN", err)
	}
	if _, err := svc.Claim(ctx, issued.Plaintext, "1234", "client"); err != nil {
		t.Errorf("Claim(correct pin) error = %v, want nil", err)
	}
}

func TestRejectRequestBlocksClaim(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarness(t)
	share := newActiveShare(t, ctx, store, *now)

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}
	request, err := svc.RequestAccess(ctx, issued.Plaintext, "client")
	if err != nil {
		t.Fatalf("RequestAccess() error = %v", err)
	}

	rejected, err := svc.RejectRequest(ctx, share.ID, request.ID)
	if err != nil {
		t.Fatalf("RejectRequest() error = %v", err)
	}
	if rejected.Status != access.RequestRejected {
		t.Fatalf("status = %q, want REJECTED", rejected.Status)
	}

	if _, err := svc.Claim(ctx, issued.Plaintext, "", "client"); !errors.Is(err, accessservice.ErrApprovalRequired) {
		t.Errorf("Claim(rejected) error = %v, want ErrApprovalRequired", err)
	}
}
