package capabilities

import (
	"context"
	"errors"
	"fmt"
	"time"

	"clyp.app/backend/internal/id"
)

var (
	// ErrNotFound is returned when a capability does not exist.
	ErrNotFound = errors.New("capabilities: capability not found")
	// ErrConflict is returned when a capability token or id already exists.
	ErrConflict = errors.New("capabilities: capability already exists")
	// ErrInvalidCapability is returned when capability data violates invariants.
	ErrInvalidCapability = errors.New("capabilities: invalid capability")
)

// Validate checks persisted capability invariants.
func (c Capability) Validate() error {
	if c.ID == "" || c.ShareID == "" {
		return fmt.Errorf("%w: id and share id are required", ErrInvalidCapability)
	}
	if !c.Kind.Valid() {
		return fmt.Errorf("%w: unknown kind %q", ErrInvalidCapability, c.Kind)
	}
	if len(c.Permissions) == 0 {
		return fmt.Errorf("%w: at least one permission is required", ErrInvalidCapability)
	}

	seen := make(map[Permission]struct{}, len(c.Permissions))
	for _, permission := range c.Permissions {
		if !permission.Valid() {
			return fmt.Errorf("%w: unknown permission %q", ErrInvalidCapability, permission)
		}
		if _, exists := seen[permission]; exists {
			return fmt.Errorf("%w: duplicate permission %q", ErrInvalidCapability, permission)
		}
		seen[permission] = struct{}{}
	}

	if c.CreatedAt.IsZero() || c.ExpiresAt.IsZero() {
		return fmt.Errorf("%w: timestamps are required", ErrInvalidCapability)
	}
	if !c.ExpiresAt.After(c.CreatedAt) {
		return fmt.Errorf("%w: expiry must be after creation", ErrInvalidCapability)
	}
	if c.UsesLeft != nil && *c.UsesLeft < 0 {
		return fmt.Errorf("%w: uses left must not be negative", ErrInvalidCapability)
	}
	if c.RevokedAt != nil && c.RevokedAt.Before(c.CreatedAt) {
		return fmt.Errorf("%w: revocation precedes creation", ErrInvalidCapability)
	}
	return nil
}

// Issued is a newly minted capability and its plaintext bearer token. The token
// is returned exactly once and is never persisted in plaintext.
type Issued struct {
	Capability Capability
	Token      string
}

// Issue creates a capability and token. Callers must persist Issued.Capability
// and return Issued.Token to the caller without logging either value.
func Issue(shareID string, kind Kind, permissions []Permission, now, expiresAt time.Time, usesLeft *int) (Issued, error) {
	capabilityID, err := id.New("cap")
	if err != nil {
		return Issued{}, err
	}

	token, hash, err := GenerateToken()
	if err != nil {
		return Issued{}, err
	}

	capability := Capability{
		ID:          capabilityID,
		ShareID:     shareID,
		Kind:        kind,
		Permissions: append([]Permission(nil), permissions...),
		TokenHash:   hash,
		CreatedAt:   now.UTC(),
		ExpiresAt:   expiresAt.UTC(),
		UsesLeft:    usesLeft,
	}
	if err := capability.Validate(); err != nil {
		return Issued{}, err
	}
	return Issued{Capability: capability, Token: token}, nil
}

// Repository persists capabilities. Implementations must store only TokenHash,
// never the plaintext token.
type Repository interface {
	Create(ctx context.Context, capability Capability) error
	GetByID(ctx context.Context, id string) (Capability, error)
	LockByID(ctx context.Context, id string) (Capability, error)
	GetByTokenHash(ctx context.Context, hash [32]byte) (Capability, error)
	Revoke(ctx context.Context, id string, now time.Time) error
	DeleteByShare(ctx context.Context, shareID string) error
}
