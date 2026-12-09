package sqlitedb

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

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
		return fmt.Errorf("sqlitedb: encode capability permissions: %w", err)
	}

	err = r.store.queries.CreateCapability(ctx, CreateCapabilityParams{
		ID:          capability.ID,
		ShareID:     capability.ShareID,
		Kind:        string(capability.Kind),
		Permissions: string(permissions),
		TokenHash:   capability.TokenHash[:],
		CreatedAt:   millis(capability.CreatedAt),
		ExpiresAt:   millis(capability.ExpiresAt),
		UsesLeft:    nullIntPtr(capability.UsesLeft),
		RevokedAt:   nullMillis(capability.RevokedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return capabilities.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create capability: %w", err)
	}
	return nil
}

func (r capabilityRepository) GetByTokenHash(ctx context.Context, hash [32]byte) (capabilities.Capability, error) {
	row, err := r.store.queries.GetCapabilityByTokenHash(ctx, hash[:])
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return capabilities.Capability{}, capabilities.ErrNotFound
		}
		return capabilities.Capability{}, fmt.Errorf("sqlitedb: get capability: %w", err)
	}
	return capabilityFromRow(row)
}

func (r capabilityRepository) GetByID(ctx context.Context, id string) (capabilities.Capability, error) {
	row, err := r.store.queries.GetCapabilityByID(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return capabilities.Capability{}, capabilities.ErrNotFound
		}
		return capabilities.Capability{}, fmt.Errorf("sqlitedb: get capability by id: %w", err)
	}
	return capabilityFromRow(row)
}

func (r capabilityRepository) LockByID(ctx context.Context, id string) (capabilities.Capability, error) {
	row, err := r.store.queries.LockCapabilityByID(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return capabilities.Capability{}, capabilities.ErrNotFound
		}
		return capabilities.Capability{}, fmt.Errorf("sqlitedb: lock capability: %w", err)
	}
	return capabilityFromRow(row)
}

func (r capabilityRepository) Revoke(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.RevokeCapability(ctx, RevokeCapabilityParams{
		RevokedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:        id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: revoke capability: %w", err)
	}
	if rows > 0 {
		return nil
	}

	if _, err := r.store.queries.GetCapabilityByID(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return capabilities.ErrNotFound
		}
		return fmt.Errorf("sqlitedb: check capability after revoke: %w", err)
	}
	return nil // already revoked; revocation is idempotent
}

func (r capabilityRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteCapabilitiesByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete capabilities: %w", err)
	}
	return nil
}

func capabilityFromRow(row Capability) (capabilities.Capability, error) {
	var permissions []capabilities.Permission
	if err := json.Unmarshal([]byte(row.Permissions), &permissions); err != nil {
		return capabilities.Capability{}, fmt.Errorf("sqlitedb: decode capability %q permissions: %w", row.ID, err)
	}
	if len(row.TokenHash) != 32 {
		return capabilities.Capability{}, fmt.Errorf("sqlitedb: capability %q has invalid token hash length", row.ID)
	}

	capability := capabilities.Capability{
		ID:          row.ID,
		ShareID:     row.ShareID,
		Kind:        capabilities.Kind(row.Kind),
		Permissions: permissions,
		CreatedAt:   timeFromMillis(row.CreatedAt),
		ExpiresAt:   timeFromMillis(row.ExpiresAt),
		UsesLeft:    intPtrFromNull(row.UsesLeft),
		RevokedAt:   timePtrFromNull(row.RevokedAt),
	}
	copy(capability.TokenHash[:], row.TokenHash)
	if err := capability.Validate(); err != nil {
		return capabilities.Capability{}, fmt.Errorf("sqlitedb: invalid stored capability %q: %w", row.ID, err)
	}
	return capability, nil
}

func nullIntPtr(value *int) sql.NullInt64 {
	if value == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*value), Valid: true}
}

func intPtrFromNull(value sql.NullInt64) *int {
	if !value.Valid {
		return nil
	}
	v := int(value.Int64)
	return &v
}

// Capabilities returns the capability repository.
func (s *Store) Capabilities() capabilities.Repository {
	return capabilityRepository{store: s}
}
