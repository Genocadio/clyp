package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"clyp.app/backend/internal/downloads"
)

type downloadRepository struct {
	store *Store
}

var _ downloads.Repository = downloadRepository{}

func (r downloadRepository) Create(ctx context.Context, lease downloads.Lease) error {
	if err := lease.Validate(); err != nil {
		return err
	}
	route := lease.Route
	if route == "" {
		route = downloads.RouteServer
	}
	var err error
	switch route {
	case downloads.RouteDirect:
		err = r.store.queries.CreateDirectDeliveryReservation(ctx, CreateDirectDeliveryReservationParams{
			ID:           lease.ID,
			ShareID:      lease.ShareID,
			TransferID:   sql.NullString{String: lease.TransferID, Valid: true},
			CapabilityID: lease.CapabilityID,
			Status:       string(lease.Status),
			CreatedAt:    millis(lease.CreatedAt),
			ExpiresAt:    millis(lease.ExpiresAt),
			CompletedAt:  nullMillis(lease.CompletedAt),
			ReleasedAt:   nullMillis(lease.ReleasedAt),
		})
	case downloads.RouteServer:
		if lease.ItemID != "" {
			err = r.store.queries.CreateServerDeliveryReservation(ctx, CreateServerDeliveryReservationParams{
				ID:           lease.ID,
				ShareID:      lease.ShareID,
				ItemID:       sql.NullString{String: lease.ItemID, Valid: true},
				CapabilityID: lease.CapabilityID,
				Status:       string(lease.Status),
				CreatedAt:    millis(lease.CreatedAt),
				ExpiresAt:    millis(lease.ExpiresAt),
				CompletedAt:  nullMillis(lease.CompletedAt),
				ReleasedAt:   nullMillis(lease.ReleasedAt),
			})
		} else {
			err = r.store.queries.CreateFallbackDeliveryReservation(ctx, CreateFallbackDeliveryReservationParams{
				ID:           lease.ID,
				ShareID:      lease.ShareID,
				TransferID:   sql.NullString{String: lease.TransferID, Valid: true},
				CapabilityID: lease.CapabilityID,
				Status:       string(lease.Status),
				CreatedAt:    millis(lease.CreatedAt),
				ExpiresAt:    millis(lease.ExpiresAt),
				CompletedAt:  nullMillis(lease.CompletedAt),
				ReleasedAt:   nullMillis(lease.ReleasedAt),
			})
		}
	}
	if err != nil {
		if isUniqueViolation(err) {
			return downloads.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create delivery reservation: %w", err)
	}
	return nil
}

func (r downloadRepository) GetByID(ctx context.Context, id string) (downloads.Lease, error) {
	row, err := r.store.queries.GetDeliveryReservation(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return downloads.Lease{}, downloads.ErrNotFound
		}
		return downloads.Lease{}, fmt.Errorf("sqlitedb: get delivery reservation: %w", err)
	}
	return leaseFromRow(row)
}

func (r downloadRepository) GetByTransferID(ctx context.Context, transferID string) (downloads.Lease, error) {
	row, err := r.store.queries.GetDeliveryReservationByTransfer(ctx, sql.NullString{String: transferID, Valid: true})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return downloads.Lease{}, downloads.ErrNotFound
		}
		return downloads.Lease{}, fmt.Errorf("sqlitedb: get reservation by transfer: %w", err)
	}
	return leaseFromTransferRow(row)
}

func (r downloadRepository) CountActiveByShare(ctx context.Context, shareID string, now time.Time) (int, error) {
	count, err := r.store.queries.CountActiveDeliveryReservations(ctx, CountActiveDeliveryReservationsParams{
		ShareID: shareID,
		Now:     millis(now),
	})
	if err != nil {
		return 0, fmt.Errorf("sqlitedb: count active delivery reservations: %w", err)
	}
	return int(count), nil
}

func (r downloadRepository) Complete(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.CompleteDeliveryReservation(ctx, CompleteDeliveryReservationParams{
		CompletedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:          id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: complete delivery reservation: %w", err)
	}
	if rows > 0 {
		return nil
	}
	return r.transitionFailure(ctx, id, "complete")
}

func (r downloadRepository) Release(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.ReleaseDeliveryReservation(ctx, ReleaseDeliveryReservationParams{
		ReleasedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:         id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: release delivery reservation: %w", err)
	}
	if rows > 0 {
		return nil
	}
	lease, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if lease.Status == downloads.StatusReleased || lease.Status == downloads.StatusExpired {
		return nil
	}
	return downloads.ErrNotActive
}

func (r downloadRepository) Expire(ctx context.Context, id string, _ time.Time) error {
	rows, err := r.store.queries.ExpireDeliveryReservation(ctx, id)
	if err != nil {
		return fmt.Errorf("sqlitedb: expire delivery reservation: %w", err)
	}
	if rows > 0 {
		return nil
	}
	lease, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if lease.Status == downloads.StatusExpired {
		return nil
	}
	return downloads.ErrNotActive
}

func (r downloadRepository) TransferToServer(ctx context.Context, id string) error {
	rows, err := r.store.queries.SetDeliveryReservationServerRoute(ctx, id)
	if err != nil {
		return fmt.Errorf("sqlitedb: transfer reservation to server route: %w", err)
	}
	if rows > 0 {
		return nil
	}
	lease, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if lease.Route == downloads.RouteServer && lease.Status == downloads.StatusActive {
		return nil
	}
	return downloads.ErrNotActive
}

func (r downloadRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteDeliveryReservationsByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete delivery reservations: %w", err)
	}
	return nil
}

func (r downloadRepository) ListExpired(ctx context.Context, now time.Time, limit int) ([]downloads.Lease, error) {
	if limit <= 0 {
		return []downloads.Lease{}, nil
	}
	rows, err := r.store.queries.ListExpiredDeliveryReservations(ctx, ListExpiredDeliveryReservationsParams{
		ExpiresAt: millis(now),
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list expired delivery reservations: %w", err)
	}
	result := make([]downloads.Lease, 0, len(rows))
	for _, row := range rows {
		lease, err := leaseFromExpiredRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, lease)
	}
	return result, nil
}

func (r downloadRepository) transitionFailure(ctx context.Context, id, action string) error {
	lease, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if lease.Status == downloads.StatusCompleted {
		return nil
	}
	return fmt.Errorf("%w: cannot %s lease in status %s", downloads.ErrNotActive, action, lease.Status)
}

func leaseFromRow(row GetDeliveryReservationRow) (downloads.Lease, error) {
	return leaseFromReservationFields(
		row.ID, row.ShareID, row.ItemID, row.TransferID, row.Route, row.CapabilityID,
		row.Status, row.CreatedAt, row.ExpiresAt, row.CompletedAt, row.ReleasedAt,
	)
}

func leaseFromTransferRow(row GetDeliveryReservationByTransferRow) (downloads.Lease, error) {
	return leaseFromReservationFields(
		row.ID, row.ShareID, row.ItemID, row.TransferID, row.Route, row.CapabilityID,
		row.Status, row.CreatedAt, row.ExpiresAt, row.CompletedAt, row.ReleasedAt,
	)
}

func leaseFromExpiredRow(row ListExpiredDeliveryReservationsRow) (downloads.Lease, error) {
	return leaseFromReservationFields(
		row.ID, row.ShareID, row.ItemID, row.TransferID, row.Route, row.CapabilityID,
		row.Status, row.CreatedAt, row.ExpiresAt, row.CompletedAt, row.ReleasedAt,
	)
}

func leaseFromReservationFields(id, shareID, itemID, transferID, route, capabilityID, status string, createdAt, expiresAt int64, completedAt, releasedAt sql.NullInt64) (downloads.Lease, error) {
	lease := downloads.Lease{
		ID:           id,
		ShareID:      shareID,
		ItemID:       itemID,
		TransferID:   transferID,
		Route:        downloads.Route(route),
		CapabilityID: capabilityID,
		Status:       downloads.Status(status),
		CreatedAt:    timeFromMillis(createdAt),
		ExpiresAt:    timeFromMillis(expiresAt),
		CompletedAt:  timePtrFromNull(completedAt),
		ReleasedAt:   timePtrFromNull(releasedAt),
	}
	if err := lease.Validate(); err != nil {
		return downloads.Lease{}, fmt.Errorf("sqlitedb: invalid stored delivery reservation %q: %w", id, err)
	}
	return lease, nil
}

// Downloads returns the delivery reservation repository.
func (s *Store) Downloads() downloads.Repository {
	return downloadRepository{store: s}
}
