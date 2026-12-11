package sessions

import (
	"errors"
	"fmt"
	"strings"
	"time"

	"clyp.app/backend/internal/id"
)

var (
	// ErrNotFound is returned when a share does not exist.
	ErrNotFound = errors.New("sessions: share not found")
	// ErrConflict is returned when an optimistic update loses a race.
	ErrConflict = errors.New("sessions: share was modified concurrently")
	// ErrInvalidShare is returned when persisted or constructed share data is invalid.
	ErrInvalidShare = errors.New("sessions: invalid share")
	// ErrInvalidTransition is returned for a disallowed lifecycle transition.
	ErrInvalidTransition = errors.New("sessions: invalid status transition")
	// ErrDownloadLimit is returned when a share's completed-download limit is reached.
	ErrDownloadLimit = errors.New("sessions: download limit reached")
)

// Share is a temporary sharing session. Version is an optimistic concurrency
// token: every domain mutation increments it, and persistence updates only
// succeed against the previously loaded version.
type Share struct {
	ID             string
	Status         Status
	Version        int64
	CreatedAt      time.Time
	UpdatedAt      time.Time
	UploadDeadline time.Time
	// RequestedLifetime is the lifetime the creator selected at creation. It is
	// applied when the share is activated after its first completed upload.
	RequestedLifetime time.Duration
	// RequireApproval makes code-based access wait for sender approval.
	RequireApproval bool
	// PINHash is an Argon2id PHC string. Empty means no PIN is required.
	PINHash string
	// DownloadLimit bounds completed logical downloads. Nil means unlimited.
	DownloadLimit *int
	// DownloadsUsed counts completed logical downloads.
	DownloadsUsed int
	ActivatedAt   *time.Time
	ExpiresAt     *time.Time
	MaxExpiresAt  *time.Time
	TerminatedAt  *time.Time
}

// NewShare creates a share in CREATED state. The share cannot remain in a
// pending-upload state past uploadDeadline.
func NewShare(now, uploadDeadline time.Time) (Share, error) {
	shareID, err := id.New("shr")
	if err != nil {
		return Share{}, err
	}

	now = now.UTC()
	uploadDeadline = uploadDeadline.UTC()
	if uploadDeadline.IsZero() || !uploadDeadline.After(now) {
		return Share{}, fmt.Errorf("%w: upload deadline must be after creation time", ErrInvalidShare)
	}

	return Share{
		ID:              shareID,
		Status:          StatusCreated,
		Version:         1,
		CreatedAt:       now,
		UpdatedAt:       now,
		UploadDeadline:  uploadDeadline,
		RequireApproval: true,
	}, nil
}

// BeginUploading moves a created share into the upload phase.
func (s *Share) BeginUploading(now time.Time) error {
	if !CanTransition(s.Status, StatusUploading) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, s.Status, StatusUploading)
	}
	s.Status = StatusUploading
	s.touch(now)
	return nil
}

// Activate starts the share lifetime after all required content is ready.
// The lifetime is bounded by maxLifetime from the activation instant.
func (s *Share) Activate(now time.Time, lifetime, maxLifetime time.Duration) error {
	if s.Status != StatusUploading {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, s.Status, StatusActive)
	}
	if lifetime <= 0 {
		return fmt.Errorf("%w: lifetime must be positive", ErrInvalidShare)
	}
	if maxLifetime < lifetime {
		return fmt.Errorf("%w: maximum lifetime must not be shorter than the selected lifetime", ErrInvalidShare)
	}

	now = now.UTC()
	if now.After(s.UploadDeadline) {
		return fmt.Errorf("%w: upload deadline has passed", ErrInvalidShare)
	}

	expiresAt := now.Add(lifetime)
	maxExpiresAt := now.Add(maxLifetime)

	s.Status = StatusActive
	s.ActivatedAt = &now
	s.ExpiresAt = &expiresAt
	s.MaxExpiresAt = &maxExpiresAt
	s.touch(now)
	return nil
}

// Extend moves the active expiry later without exceeding the hard maximum.
func (s *Share) Extend(now time.Time, expiresAt time.Time) error {
	if s.Status != StatusActive {
		return fmt.Errorf("%w: only active shares can be extended", ErrInvalidTransition)
	}
	if s.ExpiresAt == nil || s.MaxExpiresAt == nil {
		return fmt.Errorf("%w: active share has no expiry", ErrInvalidShare)
	}

	now = now.UTC()
	expiresAt = expiresAt.UTC()
	if !now.Before(expiresAt) {
		return fmt.Errorf("%w: new expiry must be in the future", ErrInvalidShare)
	}
	if !expiresAt.After(*s.ExpiresAt) {
		return fmt.Errorf("%w: new expiry must extend the current expiry", ErrInvalidShare)
	}
	if expiresAt.After(*s.MaxExpiresAt) {
		return fmt.Errorf("%w: extension exceeds the hard maximum lifetime", ErrInvalidShare)
	}

	s.ExpiresAt = &expiresAt
	s.touch(now)
	return nil
}

// ShortenExpiry reduces an active share's expiry to at most expiresAt. If the
// share already expires sooner, it is left unchanged.
func (s *Share) ShortenExpiry(now time.Time, expiresAt time.Time) error {
	if s.Status != StatusActive {
		return fmt.Errorf("%w: only active shares can shorten expiry", ErrInvalidTransition)
	}
	if s.ExpiresAt == nil || s.ActivatedAt == nil {
		return fmt.Errorf("%w: active share has no expiry", ErrInvalidShare)
	}

	now = now.UTC()
	expiresAt = expiresAt.UTC()
	if !expiresAt.Before(*s.ExpiresAt) {
		return nil
	}
	if !expiresAt.After(*s.ActivatedAt) {
		expiresAt = s.ActivatedAt.Add(time.Second)
		if !expiresAt.Before(*s.ExpiresAt) {
			return nil
		}
	}

	s.ExpiresAt = &expiresAt
	s.touch(now)
	return nil
}

// RecordDownload increments the completed-download counter, enforcing the
// optional limit. Call it inside the same transaction that completes a lease.
func (s *Share) RecordDownload(now time.Time) error {
	if s.DownloadLimit != nil && s.DownloadsUsed >= *s.DownloadLimit {
		return ErrDownloadLimit
	}
	s.DownloadsUsed++
	s.touch(now)
	return nil
}

// UpdateLifetime changes the requested active lifetime for a share that has not
// activated yet. Active shares change expiry through Extend instead.
func (s *Share) UpdateLifetime(now time.Time, lifetime time.Duration) error {
	if s.Status != StatusCreated && s.Status != StatusUploading {
		return fmt.Errorf("%w: lifetime can only change before activation", ErrInvalidTransition)
	}
	if lifetime <= 0 {
		return fmt.Errorf("%w: lifetime must be positive", ErrInvalidShare)
	}

	s.RequestedLifetime = lifetime
	s.touch(now)
	return nil
}

// SetPIN stores or clears the share's PIN hash. An empty hash removes PIN
// protection. Terminal shares cannot change access requirements.
func (s *Share) SetPIN(now time.Time, pinHash string) error {
	if pinHash != "" && !strings.HasPrefix(pinHash, "$argon2id$") {
		return fmt.Errorf("%w: PIN hash is malformed", ErrInvalidShare)
	}
	if s.Status.Terminal() {
		return fmt.Errorf("%w: cannot change the PIN of a terminal share", ErrInvalidTransition)
	}

	s.PINHash = pinHash
	s.touch(now)
	return nil
}

// Delete moves a share to DELETED. Active and pending shares first move through
// a terminal state so no further content access is allowed; physical cleanup is
// orchestrated by the service.
func (s *Share) Delete(now time.Time) error {
	switch s.Status {
	case StatusDeleted:
		return nil
	case StatusActive:
		if err := s.Revoke(now); err != nil {
			return err
		}
	case StatusCreated, StatusUploading:
		if err := s.Cancel(now); err != nil {
			return err
		}
	case StatusFailed, StatusCancelled, StatusClosed, StatusRevoked, StatusExpired:
		// Already terminal.
	default:
		return fmt.Errorf("%w: unknown status %q", ErrInvalidShare, s.Status)
	}
	return s.MarkDeleted(now)
}

// Close ends an active share by creator action.
func (s *Share) Close(now time.Time) error {
	return s.transitionTo(StatusClosed, now)
}

// Revoke ends a share immediately and denies new access.
func (s *Share) Revoke(now time.Time) error {
	return s.transitionTo(StatusRevoked, now)
}

// Expire ends a share after its lifetime has elapsed.
func (s *Share) Expire(now time.Time) error {
	return s.transitionTo(StatusExpired, now)
}

// Cancel abandons a share before it becomes active.
func (s *Share) Cancel(now time.Time) error {
	return s.transitionTo(StatusCancelled, now)
}

// Fail abandons an upload that cannot be completed.
func (s *Share) Fail(now time.Time) error {
	return s.transitionTo(StatusFailed, now)
}

// MarkDeleted records physical cleanup of a terminal share.
func (s *Share) MarkDeleted(now time.Time) error {
	return s.transitionTo(StatusDeleted, now)
}

// Accessible reports whether content may be accessed at now.
func (s *Share) Accessible(now time.Time) bool {
	return s.Status == StatusActive && s.ExpiresAt != nil && now.Before(*s.ExpiresAt)
}

// Validate checks persisted share invariants.
func (s Share) Validate() error {
	if s.ID == "" {
		return fmt.Errorf("%w: id is required", ErrInvalidShare)
	}
	if !s.Status.Valid() {
		return fmt.Errorf("%w: unknown status %q", ErrInvalidShare, s.Status)
	}
	if s.Version < 1 {
		return fmt.Errorf("%w: version must be positive", ErrInvalidShare)
	}
	if s.CreatedAt.IsZero() || s.UpdatedAt.IsZero() {
		return fmt.Errorf("%w: timestamps are required", ErrInvalidShare)
	}
	if s.UpdatedAt.Before(s.CreatedAt) {
		return fmt.Errorf("%w: updated time precedes creation time", ErrInvalidShare)
	}
	if s.UploadDeadline.IsZero() || !s.UploadDeadline.After(s.CreatedAt) {
		return fmt.Errorf("%w: upload deadline must be after creation time", ErrInvalidShare)
	}
	if s.RequestedLifetime < 0 {
		return fmt.Errorf("%w: requested lifetime must not be negative", ErrInvalidShare)
	}
	if s.PINHash != "" && !strings.HasPrefix(s.PINHash, "$argon2id$") {
		return fmt.Errorf("%w: PIN hash is malformed", ErrInvalidShare)
	}
	if s.DownloadLimit != nil && *s.DownloadLimit < 0 {
		return fmt.Errorf("%w: download limit must not be negative", ErrInvalidShare)
	}
	if s.DownloadsUsed < 0 {
		return fmt.Errorf("%w: downloads used must not be negative", ErrInvalidShare)
	}
	if s.DownloadLimit != nil && s.DownloadsUsed > *s.DownloadLimit {
		return fmt.Errorf("%w: downloads used exceeds the limit", ErrInvalidShare)
	}

	if s.Status == StatusActive {
		if s.ActivatedAt == nil || s.ExpiresAt == nil || s.MaxExpiresAt == nil {
			return fmt.Errorf("%w: active share is missing lifetime fields", ErrInvalidShare)
		}
		if !s.ActivatedAt.After(s.CreatedAt) && !s.ActivatedAt.Equal(s.CreatedAt) {
			return fmt.Errorf("%w: activation time precedes creation time", ErrInvalidShare)
		}
		if !s.ExpiresAt.After(*s.ActivatedAt) {
			return fmt.Errorf("%w: expiry must be after activation", ErrInvalidShare)
		}
		if s.ExpiresAt.After(*s.MaxExpiresAt) {
			return fmt.Errorf("%w: expiry exceeds the hard maximum", ErrInvalidShare)
		}
	}

	return nil
}

func (s *Share) transitionTo(to Status, now time.Time) error {
	if !CanTransition(s.Status, to) {
		return fmt.Errorf("%w: %s -> %s", ErrInvalidTransition, s.Status, to)
	}

	now = now.UTC()
	s.Status = to
	if to.Terminal() {
		s.TerminatedAt = &now
	}
	s.touch(now)
	return nil
}

func (s *Share) touch(now time.Time) {
	now = now.UTC()
	s.UpdatedAt = now
	s.Version++
}
