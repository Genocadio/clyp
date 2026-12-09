package transfers

import (
	"errors"
	"testing"
	"time"
)

func newTestSession(t *testing.T, route RouteMode) Session {
	t.Helper()
	now := time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)
	session, err := NewSession("shr_test", route, now, now.Add(5*time.Minute))
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	return session
}

func TestNewSessionValidatesInputs(t *testing.T) {
	now := time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name      string
		shareID   string
		route     RouteMode
		createdAt time.Time
		expiresAt time.Time
	}{
		{name: "missing share", route: RouteDirect, createdAt: now, expiresAt: now.Add(time.Minute)},
		{name: "unknown route", shareID: "shr_test", route: "unknown", createdAt: now, expiresAt: now.Add(time.Minute)},
		{name: "missing creation time", shareID: "shr_test", route: RouteDirect, expiresAt: now.Add(time.Minute)},
		{name: "expiry not after creation", shareID: "shr_test", route: RouteDirect, createdAt: now, expiresAt: now},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if _, err := NewSession(test.shareID, test.route, test.createdAt, test.expiresAt); !errors.Is(err, ErrInvalidSession) {
				t.Fatalf("NewSession() error = %v, want %v", err, ErrInvalidSession)
			}
		})
	}
}

func TestNewSessionStartsPendingWithOpaqueID(t *testing.T) {
	now := time.Date(2026, time.December, 8, 12, 0, 0, 0, time.UTC)
	session, err := NewSession("shr_test", RouteDirect, now, now.Add(time.Minute))
	if err != nil {
		t.Fatalf("NewSession() error = %v", err)
	}
	if session.State != StatePending || session.CreatedAt != now || session.UpdatedAt != now {
		t.Fatalf("NewSession() = %+v, want pending session initialized at now", session)
	}
	if len(session.ID) <= len("trf_") || session.ID[:4] != "trf_" {
		t.Fatalf("session ID = %q, want trf_ prefix and opaque value", session.ID)
	}
}

func TestDirectSessionLifecycle(t *testing.T) {
	session := newTestSession(t, RouteDirect)
	base := session.CreatedAt

	if err := session.BeginSignaling(base.Add(time.Second)); err != nil {
		t.Fatalf("BeginSignaling() error = %v", err)
	}
	if err := session.MarkConnected(base.Add(2 * time.Second)); err != nil {
		t.Fatalf("MarkConnected() error = %v", err)
	}
	if err := session.Complete(base.Add(3 * time.Second)); err != nil {
		t.Fatalf("Complete() error = %v", err)
	}
	if session.State != StateCompleted || !session.UpdatedAt.Equal(base.Add(3*time.Second)) {
		t.Fatalf("session after completion = %+v", session)
	}
	if err := session.Complete(base.Add(4 * time.Second)); err != nil {
		t.Fatalf("repeated Complete() error = %v, want idempotent success", err)
	}
	if err := session.Cancel(base.Add(4 * time.Second)); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("Cancel() after completion error = %v, want %v", err, ErrInvalidTransition)
	}
}

func TestHybridSessionCanFallBack(t *testing.T) {
	for _, start := range []string{"pending", "signaling", "connected"} {
		t.Run(start, func(t *testing.T) {
			session := newTestSession(t, RouteHybrid)
			now := session.CreatedAt.Add(time.Second)
			switch start {
			case "signaling":
				if err := session.BeginSignaling(now); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Second)
			case "connected":
				if err := session.BeginSignaling(now); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Second)
				if err := session.MarkConnected(now); err != nil {
					t.Fatal(err)
				}
				now = now.Add(time.Second)
			}
			if err := session.BeginFallback(now); err != nil {
				t.Fatalf("BeginFallback() error = %v", err)
			}
			if session.State != StateFallback {
				t.Fatalf("state = %q, want %q", session.State, StateFallback)
			}
			if err := session.Complete(now.Add(time.Second)); err != nil {
				t.Fatalf("Complete() after fallback error = %v", err)
			}
		})
	}
}

func TestDirectSessionCannotFallBack(t *testing.T) {
	session := newTestSession(t, RouteDirect)
	if err := session.BeginFallback(session.CreatedAt.Add(time.Second)); !errors.Is(err, ErrFallbackUnavailable) {
		t.Fatalf("BeginFallback() error = %v, want %v", err, ErrFallbackUnavailable)
	}
	if session.State != StatePending {
		t.Fatalf("state after rejected fallback = %q, want %q", session.State, StatePending)
	}
}

func TestSessionRejectsInvalidTransitions(t *testing.T) {
	session := newTestSession(t, RouteDirect)
	now := session.CreatedAt.Add(time.Second)
	for name, transition := range map[string]func() error{
		"connect before signaling":  func() error { return session.MarkConnected(now) },
		"complete before connected": func() error { return session.Complete(now) },
	} {
		t.Run(name, func(t *testing.T) {
			if err := transition(); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("transition error = %v, want %v", err, ErrInvalidTransition)
			}
			if session.State != StatePending {
				t.Fatalf("state after rejected transition = %q, want %q", session.State, StatePending)
			}
		})
	}
}

func TestSessionExpiresAtDeadlineAndRejectsLateTransitions(t *testing.T) {
	session := newTestSession(t, RouteHybrid)
	if err := session.Expire(session.ExpiresAt.Add(-time.Nanosecond)); !errors.Is(err, ErrSessionNotExpired) {
		t.Fatalf("early Expire() error = %v, want %v", err, ErrSessionNotExpired)
	}
	if err := session.BeginSignaling(session.ExpiresAt); !errors.Is(err, ErrSessionExpired) {
		t.Fatalf("BeginSignaling() at expiry error = %v, want %v", err, ErrSessionExpired)
	}
	if err := session.Expire(session.ExpiresAt); err != nil {
		t.Fatalf("Expire() at deadline error = %v", err)
	}
	if session.State != StateExpired {
		t.Fatalf("state = %q, want %q", session.State, StateExpired)
	}
	if err := session.Expire(session.ExpiresAt.Add(time.Second)); err != nil {
		t.Fatalf("repeated Expire() error = %v, want idempotent success", err)
	}
}

func TestSessionRejectsClockRegression(t *testing.T) {
	session := newTestSession(t, RouteDirect)
	if err := session.BeginSignaling(session.CreatedAt.Add(time.Second)); err != nil {
		t.Fatalf("BeginSignaling() error = %v", err)
	}
	if err := session.MarkConnected(session.CreatedAt); !errors.Is(err, ErrTimeRegression) {
		t.Fatalf("MarkConnected() error = %v, want %v", err, ErrTimeRegression)
	}
	if session.State != StateSignaling {
		t.Fatalf("state after clock regression = %q, want %q", session.State, StateSignaling)
	}
}

func TestSessionCancelAndFailAreTerminalAndIdempotent(t *testing.T) {
	for _, test := range []struct {
		name   string
		action func(*Session, time.Time) error
		state  SessionState
	}{
		{name: "cancel", action: (*Session).Cancel, state: StateCancelled},
		{name: "fail", action: (*Session).Fail, state: StateFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			session := newTestSession(t, RouteHybrid)
			now := session.CreatedAt.Add(time.Second)
			if err := test.action(&session, now); err != nil {
				t.Fatalf("first terminal transition error = %v", err)
			}
			if session.State != test.state {
				t.Fatalf("state = %q, want %q", session.State, test.state)
			}
			if err := test.action(&session, now.Add(time.Second)); err != nil {
				t.Fatalf("repeated terminal transition error = %v", err)
			}
			if err := session.BeginSignaling(now.Add(time.Second)); !errors.Is(err, ErrInvalidTransition) {
				t.Fatalf("transition after terminal state error = %v, want %v", err, ErrInvalidTransition)
			}
		})
	}
}
