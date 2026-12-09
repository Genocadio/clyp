package postgresdb

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"clyp.app/backend/internal/capabilities"
)

type capabilityRepository struct {
	store *Store
}

var _ capabilities.Repository = capabilityRepository{}

func (r capabilityRepository) Create(ctx context.Context, capability capabilities.Capability) error {
	if err := capability.Validate(); err != nil {
		return err
	}

	permissions, err := json.Marshal(capability.Permissions)
	if err != nil {
		return fmt.Errorf("postgresdb: encode capability permissions: %w", err)
	}

	err = r.store.queries.CreateCapability(ctx, CreateCapabilityParams{
		ID:          capability.ID,
		ShareID:     capability.ShareID,
		Kind:        string(capability.Kind),
		Permissions: string(permissions),
		TokenHash:   capability.TokenHash[:],
		CreatedAt:   timestamp(capability.CreatedAt),
		ExpiresAt:   timestamp(capability.ExpiresAt),
		UsesLeft:    int4Ptr(capability.UsesLeft),
		RevokedAt:   nullTimestamp(capability.RevokedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return capabilities.ErrConflict
		}
		return fmt.Errorf("postgresdb: create capability: %w", err)
	}
	return nil
}

func (r capabilityRepository) GetByTokenHash(ctx context.Context, hash [32]byte) (capabilities.Capability, error) {
	row, err := r.store.queries.GetCapabilityByTokenHash(ctx, hash[:])
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return capabilities.Capability{}, capabilities.ErrNotFound
		}
		return capabilities.Capability{}, fmt.Errorf("postgresdb: get capability: %w", err)
	}
	return capabilityFromRow(row)
}

func (r capabilityRepository) GetByID(ctx context.Context, id string) (capabilities.Capability, error) {
	row, err := r.store.queries.GetCapabilityByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return capabilities.Capability{}, capabilities.ErrNotFound
		}
		return capabilities.Capability{}, fmt.Errorf("postgresdb: get capability by id: %w", err)
	}
	return capabilityFromRow(row)
}

func (r capabilityRepository) LockByID(ctx context.Context, id string) (capabilities.Capability, error) {
	row, err := r.store.queries.LockCapabilityByID(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return capabilities.Capability{}, capabilities.ErrNotFound
		}
		return capabilities.Capability{}, fmt.Errorf("postgresdb: lock capability: %w", err)
	}
	return capabilityFromRow(row)
}

func (r capabilityRepository) Revoke(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.RevokeCapability(ctx, RevokeCapabilityParams{
		RevokedAt: timestamp(now),
		ID:        id,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: revoke capability: %w", err)
	}
	if rows > 0 {
		return nil
	}

	if _, err := r.store.queries.GetCapabilityByID(ctx, id); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return capabilities.ErrNotFound
		}
		return fmt.Errorf("postgresdb: check capability after revoke: %w", err)
	}
	return nil // already revoked; revocation is idempotent
}

func (r capabilityRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteCapabilitiesByShare(ctx, shareID); err != nil {
		return fmt.Errorf("postgresdb: delete capabilities: %w", err)
	}
	return nil
}

func capabilityFromRow(row Capability) (capabilities.Capability, error) {
	var permissions []capabilities.Permission
	if err := json.Unmarshal([]byte(row.Permissions), &permissions); err != nil {
		return capabilities.Capability{}, fmt.Errorf("postgresdb: decode capability %q permissions: %w", row.ID, err)
	}
	if len(row.TokenHash) != 32 {
		return capabilities.Capability{}, fmt.Errorf("postgresdb: capability %q has invalid token hash length", row.ID)
	}

	capability := capabilities.Capability{
		ID:          row.ID,
		ShareID:     row.ShareID,
		Kind:        capabilities.Kind(row.Kind),
		Permissions: permissions,
		CreatedAt:   timeFromTimestamp(row.CreatedAt),
		ExpiresAt:   timeFromTimestamp(row.ExpiresAt),
		UsesLeft:    intPtrFromInt4(row.UsesLeft),
		RevokedAt:   timePtrFromTimestamp(row.RevokedAt),
	}
	copy(capability.TokenHash[:], row.TokenHash)
	if err := capability.Validate(); err != nil {
		return capabilities.Capability{}, fmt.Errorf("postgresdb: invalid stored capability %q: %w", row.ID, err)
	}
	return capability, nil
}

func int4Ptr(value *int) pgtype.Int4 {
	if value == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: int32(*value), Valid: true}
}

func intPtrFromInt4(value pgtype.Int4) *int {
	if !value.Valid {
		return nil
	}
	v := int(value.Int32)
	return &v
}

// Capabilities returns the capability repository.
func (s *Store) Capabilities() capabilities.Repository {
	return capabilityRepository{store: s}
}
