package sessions

import "testing"

func TestStatusValid(t *testing.T) {
	for _, status := range []Status{
		StatusCreated, StatusUploading, StatusActive, StatusFailed,
		StatusCancelled, StatusClosed, StatusRevoked, StatusExpired, StatusDeleted,
	} {
		if !status.Valid() {
			t.Errorf("%q.Valid() = false, want true", status)
		}
	}
	if Status("UNKNOWN").Valid() {
		t.Error(`Status("UNKNOWN").Valid() = true, want false`)
	}
}

func TestCanTransition(t *testing.T) {
	tests := []struct {
		from Status
		to   Status
		want bool
	}{
		{StatusCreated, StatusUploading, true},
		{StatusCreated, StatusCancelled, true},
		{StatusCreated, StatusActive, false},
		{StatusUploading, StatusActive, true},
		{StatusUploading, StatusFailed, true},
		{StatusUploading, StatusRevoked, false},
		{StatusActive, StatusClosed, true},
		{StatusActive, StatusRevoked, true},
		{StatusActive, StatusExpired, true},
		{StatusActive, StatusUploading, false},
		{StatusExpired, StatusDeleted, true},
		{StatusDeleted, StatusExpired, false},
	}

	for _, tt := range tests {
		if got := CanTransition(tt.from, tt.to); got != tt.want {
			t.Errorf("CanTransition(%q, %q) = %v, want %v", tt.from, tt.to, got, tt.want)
		}
	}
}

func TestTerminalStatuses(t *testing.T) {
	for _, status := range []Status{StatusFailed, StatusCancelled, StatusClosed, StatusRevoked, StatusExpired, StatusDeleted} {
		if !status.Terminal() {
			t.Errorf("%q.Terminal() = false, want true", status)
		}
	}
	for _, status := range []Status{StatusCreated, StatusUploading, StatusActive} {
		if status.Terminal() {
			t.Errorf("%q.Terminal() = true, want false", status)
		}
	}
}
