package sessions

import (
	"errors"
	"testing"
	"time"
)

func testNow() time.Time {
	return time.Date(2026, 12, 8, 10, 0, 0, 0, time.UTC)
}

func newActiveShare(t *testing.T, now time.Time) Share {
	t.Helper()

	share, err := NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(now.Add(time.Minute)); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now.Add(2*time.Minute), 2*time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	return share
}

func TestNewShare(t *testing.T) {
	now := testNow()
	share, err := NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}

	if share.ID == "" {
		t.Error("NewShare().ID is empty")
	}
	if share.Status != StatusCreated {
		t.Errorf("Status = %q, want %q", share.Status, StatusCreated)
	}
	if share.Version != 1 {
		t.Errorf("Version = %d, want 1", share.Version)
	}
	if err := share.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
}

func TestNewShareRejectsPastUploadDeadline(t *testing.T) {
	now := testNow()
	if _, err := NewShare(now, now); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("NewShare(same deadline) error = %v, want ErrInvalidShare", err)
	}
	if _, err := NewShare(now, now.Add(-time.Minute)); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("NewShare(past deadline) error = %v, want ErrInvalidShare", err)
	}
}

func TestActivateStartsLifetime(t *testing.T) {
	now := testNow()
	share := newActiveShare(t, now)

	if share.Status != StatusActive {
		t.Errorf("Status = %q, want %q", share.Status, StatusActive)
	}
	if share.ActivatedAt == nil || !share.ActivatedAt.Equal(now.Add(2*time.Minute)) {
		t.Errorf("ActivatedAt = %v, want %v", share.ActivatedAt, now.Add(2*time.Minute))
	}
	if share.ExpiresAt == nil || !share.ExpiresAt.Equal(now.Add(2*time.Minute+2*time.Hour)) {
		t.Errorf("ExpiresAt = %v, want %v", share.ExpiresAt, now.Add(2*time.Minute+2*time.Hour))
	}
	if share.MaxExpiresAt == nil || !share.MaxExpiresAt.Equal(now.Add(2*time.Minute+24*time.Hour)) {
		t.Errorf("MaxExpiresAt = %v, want %v", share.MaxExpiresAt, now.Add(2*time.Minute+24*time.Hour))
	}
	if share.Version != 3 {
		t.Errorf("Version = %d, want 3", share.Version)
	}
	if err := share.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}
}

func TestActivateRejectsDeadlineAndInvalidLifetime(t *testing.T) {
	now := testNow()
	share, err := NewShare(now, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}

	if err := share.Activate(now.Add(2*time.Minute), time.Hour, time.Hour); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Activate(after deadline) error = %v, want ErrInvalidShare", err)
	}
	if err := share.Activate(now.Add(30*time.Second), 0, time.Hour); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Activate(zero lifetime) error = %v, want ErrInvalidShare", err)
	}
	if err := share.Activate(now.Add(30*time.Second), 2*time.Hour, time.Hour); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Activate(lifetime > max) error = %v, want ErrInvalidShare", err)
	}
}

func TestAccessible(t *testing.T) {
	now := testNow()
	share := newActiveShare(t, now)

	if share.Accessible(*share.ExpiresAt) {
		t.Error("Accessible(expiry) = true, want false")
	}
	if !share.Accessible(share.ExpiresAt.Add(-time.Nanosecond)) {
		t.Error("Accessible(before expiry) = false, want true")
	}
	if share.Accessible(share.ExpiresAt.Add(time.Nanosecond)) {
		t.Error("Accessible(after expiry) = true, want false")
	}
}

func TestExtend(t *testing.T) {
	now := testNow()
	share := newActiveShare(t, now)
	original := *share.ExpiresAt
	extended := original.Add(time.Hour)

	if err := share.Extend(now.Add(3*time.Minute), extended); err != nil {
		t.Fatalf("Extend() error = %v", err)
	}
	if !share.ExpiresAt.Equal(extended) {
		t.Errorf("ExpiresAt = %v, want %v", share.ExpiresAt, extended)
	}
	if share.Version != 4 {
		t.Errorf("Version = %d, want 4", share.Version)
	}

	if err := share.Extend(now.Add(3*time.Minute), original); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Extend(earlier) error = %v, want ErrInvalidShare", err)
	}
	if err := share.Extend(now.Add(3*time.Minute), share.MaxExpiresAt.Add(time.Minute)); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Extend(past maximum) error = %v, want ErrInvalidShare", err)
	}
}

func TestLifecycleTransitions(t *testing.T) {
	now := testNow()

	share, err := NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.Cancel(now); err != nil {
		t.Fatalf("Cancel() error = %v", err)
	}
	if share.TerminatedAt == nil {
		t.Error("TerminatedAt is nil after cancel")
	}
	if err := share.MarkDeleted(now); err != nil {
		t.Fatalf("MarkDeleted() error = %v", err)
	}
	if share.Status != StatusDeleted {
		t.Errorf("Status = %q, want %q", share.Status, StatusDeleted)
	}
	if err := share.Close(now); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("Close() after deletion error = %v, want ErrInvalidTransition", err)
	}

	revoked := newActiveShare(t, now)
	if err := revoked.Revoke(now); err != nil {
		t.Fatalf("Revoke() error = %v", err)
	}
	if revoked.Status != StatusRevoked {
		t.Errorf("Status = %q, want %q", revoked.Status, StatusRevoked)
	}
	if revoked.Accessible(now) {
		t.Error("revoked share is accessible")
	}

	failed, err := NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := failed.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := failed.Fail(now); err != nil {
		t.Fatalf("Fail() error = %v", err)
	}
}

func TestUpdateLifetime(t *testing.T) {
	now := testNow()
	share, err := NewShare(now, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}

	if err := share.UpdateLifetime(now.Add(time.Minute), 30*time.Minute); err != nil {
		t.Fatalf("UpdateLifetime() error = %v", err)
	}
	if share.RequestedLifetime != 30*time.Minute {
		t.Errorf("RequestedLifetime = %v, want 30m", share.RequestedLifetime)
	}
	if share.Version != 2 {
		t.Errorf("Version = %d, want 2", share.Version)
	}
	if err := share.Validate(); err != nil {
		t.Errorf("Validate() error = %v", err)
	}

	if err := share.UpdateLifetime(now.Add(time.Minute), 0); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("UpdateLifetime(zero) error = %v, want ErrInvalidShare", err)
	}

	active := newActiveShare(t, now)
	if err := active.UpdateLifetime(now, time.Hour); !errors.Is(err, ErrInvalidTransition) {
		t.Errorf("UpdateLifetime(active) error = %v, want ErrInvalidTransition", err)
	}
}

func TestDeleteShare(t *testing.T) {
	now := testNow()

	for _, share := range []Share{
		func() Share {
			share, err := NewShare(now, now.Add(time.Hour))
			if err != nil {
				t.Fatalf("NewShare() error = %v", err)
			}
			return share
		}(),
		func() Share {
			share, err := NewShare(now, now.Add(time.Hour))
			if err != nil {
				t.Fatalf("NewShare() error = %v", err)
			}
			if err := share.BeginUploading(now); err != nil {
				t.Fatalf("BeginUploading() error = %v", err)
			}
			return share
		}(),
		newActiveShare(t, now),
	} {
		if err := share.Delete(now.Add(3 * time.Minute)); err != nil {
			t.Fatalf("Delete(%s) error = %v", share.Status, err)
		}
		if share.Status != StatusDeleted {
			t.Errorf("Delete(%s) status = %q, want DELETED", share.Status, share.Status)
		}
		if share.TerminatedAt == nil {
			t.Errorf("Delete(%s) TerminatedAt is nil", share.Status)
		}
		if share.Accessible(now.Add(3 * time.Minute)) {
			t.Errorf("Delete(%s) share is still accessible", share.Status)
		}
	}

	deleted := newActiveShare(t, now)
	if err := deleted.Delete(now.Add(3 * time.Minute)); err != nil {
		t.Fatalf("Delete() error = %v", err)
	}
	version := deleted.Version
	if err := deleted.Delete(now.Add(4 * time.Minute)); err != nil {
		t.Fatalf("Delete(repeated) error = %v", err)
	}
	if deleted.Version != version {
		t.Errorf("Delete(repeated) version = %d, want %d", deleted.Version, version)
	}
}

func TestShareValidate(t *testing.T) {
	now := testNow()
	valid := newActiveShare(t, now)

	missingExpiry := valid
	missingExpiry.ExpiresAt = nil
	if err := missingExpiry.Validate(); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Validate(missing expiry) error = %v, want ErrInvalidShare", err)
	}

	unknownStatus := valid
	unknownStatus.Status = Status("UNKNOWN")
	if err := unknownStatus.Validate(); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Validate(unknown status) error = %v, want ErrInvalidShare", err)
	}

	badVersion := valid
	badVersion.Version = 0
	if err := badVersion.Validate(); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Validate(zero version) error = %v, want ErrInvalidShare", err)
	}

	badUpdated := valid
	badUpdated.UpdatedAt = badUpdated.CreatedAt.Add(-time.Second)
	if err := badUpdated.Validate(); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Validate(updated before created) error = %v, want ErrInvalidShare", err)
	}

	badDeadline := valid
	badDeadline.UploadDeadline = badDeadline.CreatedAt
	if err := badDeadline.Validate(); !errors.Is(err, ErrInvalidShare) {
		t.Errorf("Validate(bad upload deadline) error = %v, want ErrInvalidShare", err)
	}
}
