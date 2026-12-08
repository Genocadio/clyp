package service_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/sessions"
)

func TestCodeAttemptsAreThrottledPerClientAndCode(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarnessWith(t, accessservice.Limits{
		CodeLifetime:       10 * time.Minute,
		PendingLifetime:    5 * time.Minute,
		CapabilityLifetime: 30 * time.Minute,
		CodeAttempts:       abuse.Policy{Limit: 2, Window: time.Minute},
	})
	share := newActiveShare(t, ctx, store, *now)

	issued, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode() error = %v", err)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		if _, err := svc.Resolve(ctx, issued.Plaintext, "client-a"); err != nil {
			t.Fatalf("Resolve() attempt %d error = %v", attempt, err)
		}
	}

	var throttled *accessservice.ThrottledError
	if _, err := svc.Resolve(ctx, issued.Plaintext, "client-a"); !errors.As(err, &throttled) {
		t.Fatalf("Resolve() past the budget error = %v, want ThrottledError", err)
	}
	if throttled.RetryAfter <= 0 {
		t.Errorf("RetryAfter = %s, want a positive wait", throttled.RetryAfter)
	}

	// One client's attempts never exhaust another client's budget for the same
	// code, so a single spammer cannot lock everyone out for its lifetime.
	if _, err := svc.Resolve(ctx, issued.Plaintext, "client-b"); err != nil {
		t.Fatalf("Resolve(other client) error = %v, want nil", err)
	}

	// Every entry point draws from the same budget for this client and code.
	if _, err := svc.RequestAccess(ctx, issued.Plaintext, "client-a"); !errors.As(err, &throttled) {
		t.Errorf("RequestAccess() error = %v, want ThrottledError", err)
	}
	if _, err := svc.Claim(ctx, issued.Plaintext, "", "client-a"); !errors.As(err, &throttled) {
		t.Errorf("Claim() error = %v, want ThrottledError", err)
	}

	// A second code has its own budget for the same client.
	other, err := svc.IssueCode(ctx, share.ID)
	if err != nil {
		t.Fatalf("IssueCode(second) error = %v", err)
	}
	if _, err := svc.Resolve(ctx, other.Plaintext, "client-a"); err != nil {
		t.Errorf("Resolve(other code) error = %v, want nil", err)
	}

	// The budget refills when the window elapses and the code is still live.
	*now = (*now).Add(90 * time.Second)
	if _, err := svc.Resolve(ctx, issued.Plaintext, "client-a"); err != nil {
		t.Errorf("Resolve() after the window error = %v, want nil", err)
	}
}

func TestPINFailuresApplyProgressiveDelay(t *testing.T) {
	ctx := context.Background()
	store, svc, now := newHarnessWith(t, accessservice.Limits{
		CodeLifetime:       10 * time.Minute,
		PendingLifetime:    5 * time.Minute,
		CapabilityLifetime: 30 * time.Minute,
		PINDelay:           abuse.Delay{After: 1, Base: time.Second, Max: 4 * time.Second},
	})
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

	// The first wrong PIN is tolerated without a penalty.
	if _, err := svc.Claim(ctx, issued.Plaintext, "0000", "client-a"); !errors.Is(err, accessservice.ErrInvalidPIN) {
		t.Fatalf("Claim(first wrong pin) error = %v, want ErrInvalidPIN", err)
	}
	// The second wrong PIN starts the delay.
	if _, err := svc.Claim(ctx, issued.Plaintext, "0000", "client-a"); !errors.Is(err, accessservice.ErrInvalidPIN) {
		t.Fatalf("Claim(second wrong pin) error = %v, want ErrInvalidPIN", err)
	}

	// While the delay runs, even the correct PIN is refused.
	var throttled *accessservice.ThrottledError
	if _, err := svc.Claim(ctx, issued.Plaintext, "1234", "client-a"); !errors.As(err, &throttled) {
		t.Fatalf("Claim() during the delay error = %v, want ThrottledError", err)
	}

	// Another client is unaffected by this client's failures.
	if _, err := svc.Claim(ctx, issued.Plaintext, "1234", "client-b"); err != nil {
		t.Fatalf("Claim(other client) error = %v, want nil", err)
	}

	// Once the delay elapses the correct PIN succeeds and clears the streak.
	*now = (*now).Add(2 * time.Second)
	if _, err := svc.Claim(ctx, issued.Plaintext, "1234", "client-a"); err != nil {
		t.Fatalf("Claim() after the delay error = %v, want nil", err)
	}
	if _, err := svc.Claim(ctx, issued.Plaintext, "0000", "client-a"); !errors.Is(err, accessservice.ErrInvalidPIN) {
		t.Fatalf("Claim(wrong pin after success) error = %v, want ErrInvalidPIN", err)
	}
	if _, err := svc.Claim(ctx, issued.Plaintext, "1234", "client-a"); err != nil {
		t.Errorf("Claim(correct pin after a single failure) error = %v, want nil", err)
	}
}
