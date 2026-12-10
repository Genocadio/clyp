package shares_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

func activate(t *testing.T, ctx context.Context, store dbpkg.Repository, shareID string, now time.Time) sessions.Share {
	t.Helper()

	share, err := store.Shares().GetByID(ctx, shareID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	expected := share.Version
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now, 2*time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Update(ctx, share, expected); err != nil {
		t.Fatalf("Update() error = %v", err)
	}
	return share
}

func TestAuthenticateManagementToken(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, _ := newService(t, now)
	ctx := context.Background()

	result, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	share, capability, err := service.Authenticate(ctx, result.ManagementToken)
	if err != nil {
		t.Fatalf("Authenticate() error = %v", err)
	}
	if share.ID != result.Share.ID {
		t.Errorf("Authenticate() share = %q, want %q", share.ID, result.Share.ID)
	}
	if capability.Kind != capabilities.KindManagement {
		t.Errorf("Authenticate() kind = %q, want management", capability.Kind)
	}

	for _, token := range []string{"", "clyp_unknown"} {
		if _, _, err := service.Authenticate(ctx, token); !errors.Is(err, shares.ErrUnauthenticated) {
			t.Errorf("Authenticate(%q) error = %v, want ErrUnauthenticated", token, err)
		}
	}
}

func TestAuthenticateRejectsNonManagementAndRevoked(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)
	ctx := context.Background()

	result, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	recipient, err := capabilities.Issue(
		result.Share.ID,
		capabilities.KindRecipient,
		[]capabilities.Permission{capabilities.PermissionView},
		now,
		now.Add(time.Hour),
		nil,
	)
	if err != nil {
		t.Fatalf("Issue(recipient) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, recipient.Capability); err != nil {
		t.Fatalf("Create(recipient) error = %v", err)
	}
	if _, _, err := service.Authenticate(ctx, recipient.Token); !errors.Is(err, shares.ErrUnauthenticated) {
		t.Errorf("Authenticate(recipient) error = %v, want ErrUnauthenticated", err)
	}

	_, management, err := service.Authenticate(ctx, result.ManagementToken)
	if err != nil {
		t.Fatalf("Authenticate(management) error = %v", err)
	}
	if err := store.Capabilities().Revoke(ctx, management.ID, now); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if _, _, err := service.Authenticate(ctx, result.ManagementToken); !errors.Is(err, shares.ErrUnauthenticated) {
		t.Errorf("Authenticate(revoked) error = %v, want ErrUnauthenticated", err)
	}
}

func TestValidateCapabilityHashChecksCapabilityAndShareState(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)
	ctx := context.Background()

	result, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	activate(t, ctx, store, result.Share.ID, now)
	capability, err := store.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(result.ManagementToken))
	if err != nil {
		t.Fatalf("GetByTokenHash() error = %v", err)
	}
	tokenHash := capabilities.HashToken(result.ManagementToken)
	validate := func(capabilityID, shareID string, hash [32]byte, kind capabilities.Kind, permission capabilities.Permission) error {
		return service.ValidateCapabilityHash(ctx, capabilityID, shareID, hash, kind, permission)
	}

	if err := validate(capability.ID, result.Share.ID, tokenHash, capabilities.KindManagement, capabilities.PermissionInvite); err != nil {
		t.Fatalf("ValidateCapabilityHash(valid) error = %v", err)
	}
	for _, test := range []struct {
		name         string
		capabilityID string
		shareID      string
		hash         [32]byte
		kind         capabilities.Kind
		permission   capabilities.Permission
	}{
		{name: "wrong capability", capabilityID: "cap_other", shareID: result.Share.ID, hash: tokenHash, kind: capabilities.KindManagement, permission: capabilities.PermissionInvite},
		{name: "wrong share", capabilityID: capability.ID, shareID: "shr_other", hash: tokenHash, kind: capabilities.KindManagement, permission: capabilities.PermissionInvite},
		{name: "wrong token hash", capabilityID: capability.ID, shareID: result.Share.ID, hash: capabilities.HashToken("clyp_wrong"), kind: capabilities.KindManagement, permission: capabilities.PermissionInvite},
		{name: "wrong kind", capabilityID: capability.ID, shareID: result.Share.ID, hash: tokenHash, kind: capabilities.KindRecipient, permission: capabilities.PermissionInvite},
		{name: "wrong permission", capabilityID: capability.ID, shareID: result.Share.ID, hash: tokenHash, kind: capabilities.KindManagement, permission: capabilities.PermissionDownload},
	} {
		t.Run(test.name, func(t *testing.T) {
			if err := validate(test.capabilityID, test.shareID, test.hash, test.kind, test.permission); !errors.Is(err, shares.ErrUnauthenticated) {
				t.Fatalf("ValidateCapabilityHash() error = %v, want ErrUnauthenticated", err)
			}
		})
	}

	if _, err := service.Close(ctx, result.Share.ID); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if err := validate(capability.ID, result.Share.ID, tokenHash, capabilities.KindManagement, capabilities.PermissionInvite); !errors.Is(err, shares.ErrContentUnavailable) {
		t.Fatalf("ValidateCapabilityHash(closed share) error = %v, want ErrContentUnavailable", err)
	}
}

func TestCloseShare(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)
	ctx := context.Background()

	result, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	activate(t, ctx, store, result.Share.ID, now)

	closed, err := service.Close(ctx, result.Share.ID)
	if err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if closed.Status != sessions.StatusClosed {
		t.Errorf("Status = %q, want CLOSED", closed.Status)
	}
	if closed.TerminatedAt == nil {
		t.Error("TerminatedAt is nil after close")
	}

	if _, err := service.Close(ctx, result.Share.ID); !errors.Is(err, sessions.ErrInvalidTransition) {
		t.Errorf("Close(repeated) error = %v, want ErrInvalidTransition", err)
	}
	if _, err := service.Close(ctx, "shr_missing"); !errors.Is(err, sessions.ErrNotFound) {
		t.Errorf("Close(missing) error = %v, want ErrNotFound", err)
	}
}

func TestRevokeShare(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)
	ctx := context.Background()

	result, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	activate(t, ctx, store, result.Share.ID, now)

	revoked, err := service.Revoke(ctx, result.Share.ID)
	if err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if revoked.Status != sessions.StatusRevoked {
		t.Errorf("Status = %q, want REVOKED", revoked.Status)
	}
	if revoked.Accessible(now) {
		t.Error("revoked share is accessible")
	}
}

func TestExtendShare(t *testing.T) {
	now := time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
	service, store := newService(t, now)
	ctx := context.Background()

	result, err := service.Create(ctx, shares.CreateInput{})
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	active := activate(t, ctx, store, result.Share.ID, now)

	extended, err := service.Extend(ctx, result.Share.ID, time.Hour)
	if err != nil {
		t.Fatalf("Extend() error = %v", err)
	}
	wantExpiry := active.ExpiresAt.Add(time.Hour)
	if extended.ExpiresAt == nil || !extended.ExpiresAt.Equal(wantExpiry) {
		t.Errorf("ExpiresAt = %v, want %v", extended.ExpiresAt, wantExpiry)
	}

	if _, err := service.Extend(ctx, result.Share.ID, -time.Hour); !errors.Is(err, shares.ErrInvalidExtension) {
		t.Errorf("Extend(negative) error = %v, want ErrInvalidExtension", err)
	}
	if _, err := service.Extend(ctx, result.Share.ID, 48*time.Hour); !errors.Is(err, sessions.ErrInvalidShare) {
		t.Errorf("Extend(over maximum) error = %v, want ErrInvalidShare", err)
	}
}
