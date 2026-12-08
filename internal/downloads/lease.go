package downloads

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrNotFound is returned when a lease does not exist.
	ErrNotFound = errors.New("downloads: lease not found")
	// ErrConflict is returned when a lease reservation loses a race.
	ErrConflict = errors.New("downloads: lease conflict")
	// ErrInvalidLease is returned when lease data is invalid.
	ErrInvalidLease = errors.New("downloads: invalid lease")
	// ErrNotActive is returned when a finished or expired lease is used.
	ErrNotActive = errors.New("downloads: lease is not active")
	// ErrDownloadLimitReached is returned when a share's completed-download limit is exhausted.
	ErrDownloadLimitReached = errors.New("downloads: download limit reached")
	// ErrTooManyConcurrent is returned when the share has too many active leases.
	ErrTooManyConcurrent = errors.New("downloads: too many concurrent downloads")
)

// Status is the lifecycle state of a download lease.
type Status string

const (
	StatusActive    Status = "ACTIVE"
	StatusCompleted Status = "COMPLETED"
	StatusReleased  Status = "RELEASED"
	StatusExpired   Status = "EXPIRED"
)

// Valid reports whether s is a known lease status.
func (s Status) Valid() bool {
	switch s {
	case StatusActive, StatusCompleted, StatusReleased, StatusExpired:
		return true
	default:
		return false
	}
}

// Lease authorizes one logical download. Range requests and retries use the same
// lease until it expires or is completed.
type Lease struct {
	ID           string
	ShareID      string
	ItemID       string
	CapabilityID string
	Status       Status
	CreatedAt    time.Time
	ExpiresAt    time.Time
	CompletedAt  *time.Time
	ReleasedAt   *time.Time
}

// Active reports whether the lease may serve content at now.
func (l Lease) Active(now time.Time) bool {
	return l.Status == StatusActive && now.Before(l.ExpiresAt)
}

// Validate checks lease invariants.
func (l Lease) Validate() error {
	if l.ID == "" || l.ShareID == "" || l.ItemID == "" {
		return fmt.Errorf("%w: id, share id, and item id are required", ErrInvalidLease)
	}
	if !l.Status.Valid() {
		return fmt.Errorf("%w: unknown status %q", ErrInvalidLease, l.Status)
	}
	if l.CreatedAt.IsZero() || l.ExpiresAt.IsZero() || !l.ExpiresAt.After(l.CreatedAt) {
		return fmt.Errorf("%w: expiry must be after creation", ErrInvalidLease)
	}
	if l.Status == StatusCompleted && l.CompletedAt == nil {
		return fmt.Errorf("%w: completed lease requires completion time", ErrInvalidLease)
	}
	if l.Status == StatusReleased && l.ReleasedAt == nil {
		return fmt.Errorf("%w: released lease requires release time", ErrInvalidLease)
	}
	return nil
}

// Repository persists download leases.
type Repository interface {
	Create(ctx context.Context, lease Lease) error
	GetByID(ctx context.Context, id string) (Lease, error)
	CountActiveByShare(ctx context.Context, shareID string, now time.Time) (int, error)
	Complete(ctx context.Context, id string, now time.Time) error
	Release(ctx context.Context, id string, now time.Time) error
	Expire(ctx context.Context, id string, now time.Time) error
	DeleteByShare(ctx context.Context, shareID string) error
	ListExpired(ctx context.Context, now time.Time, limit int) ([]Lease, error)
}
