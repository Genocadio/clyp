package access

import (
	"context"
	"errors"
	"fmt"
	"time"
)

var (
	// ErrNotFound is returned when an access code or request does not exist.
	ErrNotFound = errors.New("access: not found")
	// ErrConflict is returned when an access record already exists.
	ErrConflict = errors.New("access: already exists")
	// ErrInvalidRecord is returned when persisted access data is invalid.
	ErrInvalidRecord = errors.New("access: invalid record")
	// ErrExpired is returned when a code or request has expired.
	ErrExpired = errors.New("access: expired")
	// ErrRevoked is returned when a code has been revoked.
	ErrRevoked = errors.New("access: revoked")
	// ErrInvalidTransition is returned for a disallowed request transition.
	ErrInvalidTransition = errors.New("access: invalid request transition")
)

// Code is a short-lived numeric access code. Only the HMAC lookup value and key
// version are stored; the raw code is shown once to the creator.
type Code struct {
	ID         string
	ShareID    string
	KeyVersion int
	LookupHash string
	CreatedAt  time.Time
	ExpiresAt  time.Time
	RevokedAt  *time.Time
}

// Active reports whether the code may still be resolved at now.
func (c Code) Active(now time.Time) bool {
	return c.RevokedAt == nil && now.Before(c.ExpiresAt)
}

// Validate checks code invariants.
func (c Code) Validate() error {
	if c.ID == "" || c.ShareID == "" || c.LookupHash == "" {
		return fmt.Errorf("%w: id, share id, and lookup hash are required", ErrInvalidRecord)
	}
	if c.KeyVersion <= 0 {
		return fmt.Errorf("%w: key version must be positive", ErrInvalidRecord)
	}
	if c.CreatedAt.IsZero() || c.ExpiresAt.IsZero() || !c.ExpiresAt.After(c.CreatedAt) {
		return fmt.Errorf("%w: expiry must be after creation", ErrInvalidRecord)
	}
	if c.RevokedAt != nil && c.RevokedAt.Before(c.CreatedAt) {
		return fmt.Errorf("%w: revocation precedes creation", ErrInvalidRecord)
	}
	return nil
}

// RequestStatus is the lifecycle state of a sender-approved access request.
type RequestStatus string

const (
	RequestPending  RequestStatus = "PENDING"
	RequestApproved RequestStatus = "APPROVED"
	RequestRejected RequestStatus = "REJECTED"
	RequestConsumed RequestStatus = "CONSUMED"
	RequestExpired  RequestStatus = "EXPIRED"
)

// Valid reports whether s is a known request status.
func (s RequestStatus) Valid() bool {
	switch s {
	case RequestPending, RequestApproved, RequestRejected, RequestConsumed, RequestExpired:
		return true
	default:
		return false
	}
}

// Request records a recipient's request for code-based access. It contains no
// content or credentials.
type Request struct {
	ID         string
	ShareID    string
	CodeID     string
	Status     RequestStatus
	CreatedAt  time.Time
	ExpiresAt  time.Time
	DecidedAt  *time.Time
	ConsumedAt *time.Time
}

// Validate checks request invariants.
func (r Request) Validate() error {
	if r.ID == "" || r.ShareID == "" || r.CodeID == "" {
		return fmt.Errorf("%w: id, share id, and code id are required", ErrInvalidRecord)
	}
	if !r.Status.Valid() {
		return fmt.Errorf("%w: unknown status %q", ErrInvalidRecord, r.Status)
	}
	if r.CreatedAt.IsZero() || r.ExpiresAt.IsZero() || !r.ExpiresAt.After(r.CreatedAt) {
		return fmt.Errorf("%w: expiry must be after creation", ErrInvalidRecord)
	}
	if (r.Status == RequestApproved || r.Status == RequestRejected) && r.DecidedAt == nil {
		return fmt.Errorf("%w: decided requests require a decision time", ErrInvalidRecord)
	}
	if r.Status == RequestConsumed && r.ConsumedAt == nil {
		return fmt.Errorf("%w: consumed requests require a consumption time", ErrInvalidRecord)
	}
	return nil
}

// Repository persists numeric codes and approval requests.
type Repository interface {
	CreateCode(ctx context.Context, code Code) error
	GetCodeByID(ctx context.Context, id string) (Code, error)
	GetCodeByLookup(ctx context.Context, lookupHash string) (Code, error)
	RevokeCode(ctx context.Context, id string, now time.Time) error
	DeleteCodesByShare(ctx context.Context, shareID string) error
	DeleteCode(ctx context.Context, id string) error
	ListExpiredCodes(ctx context.Context, now time.Time, limit int) ([]Code, error)

	CreateRequest(ctx context.Context, request Request) error
	GetRequestByID(ctx context.Context, id string) (Request, error)
	ListRequestsByShare(ctx context.Context, shareID string) ([]Request, error)
	GetOpenRequestByCode(ctx context.Context, codeID string, now time.Time) (Request, error)
	ApproveRequest(ctx context.Context, id string, now time.Time) error
	RejectRequest(ctx context.Context, id string, now time.Time) error
	ConsumeRequest(ctx context.Context, id string, now time.Time) error
	ExpireRequest(ctx context.Context, id string, now time.Time) error
	DeleteRequestsByShare(ctx context.Context, shareID string) error
	ListExpiredRequests(ctx context.Context, now time.Time, limit int) ([]Request, error)
}
