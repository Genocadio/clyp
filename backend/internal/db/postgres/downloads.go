package postgresdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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
			TransferID:   pgtype.Text{String: lease.TransferID, Valid: true},
			CapabilityID: lease.CapabilityID,
			Status:       string(lease.Status),
			CreatedAt:    timestamp(lease.CreatedAt),
			ExpiresAt:    timestamp(lease.ExpiresAt),
			CompletedAt:  nullTimestamp(lease.CompletedAt),
			ReleasedAt:   nullTimestamp(lease.ReleasedAt),
		})
	case downloads.RouteServer:
		if lease.ItemID != "" {
			err = r.store.queries.CreateServerDeliveryReservation(ctx, CreateServerDeliveryReservationParams{
				ID:           lease.ID,
				ShareID:      lease.ShareID,
				ItemID:       pgtype.Text{String: lease.ItemID, Valid: true},
				CapabilityID: lease.CapabilityID,
				Status:       string(lease.Status),
				CreatedAt:    timestamp(lease.CreatedAt),
				ExpiresAt:    timestamp(lease.ExpiresAt),
				CompletedAt:  nullTimestamp(lease.CompletedAt),
				ReleasedAt:   nullTimestamp(lease.ReleasedAt),
			})
		} else {
			err = r.store.queries.CreateFallbackDeliveryReservation(ctx, CreateFallbackDeliveryReservationParams{
				ID:           lease.ID,
				ShareID:      lease.ShareID,
				TransferID:   pgtype.Text{String: lease.TransferID, Valid: true},
				CapabilityID: lease.CapabilityID,
				Status:       string(lease.Status),
				CreatedAt:    timestamp(lease.CreatedAt),
				ExpiresAt:    timestamp(lease.ExpiresAt),
				CompletedAt:  nullTimestamp(lease.CompletedAt),
				ReleasedAt:   nullTimestamp(lease.ReleasedAt),
			})
		}
	}
	if err != nil {
		if isUniqueViolation(err) {
			return downloads.ErrConflict
		}
		return fmt.Errorf("postgresdb: create delivery reservation: %w", err)
	}
	return nil
}

func (r downloadRepository) GetByID(ctx context.Context, id string) (downloads.Lease, error) {
	row, err := r.store.queries.GetDeliveryReservation(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return downloads.Lease{}, downloads.ErrNotFound
		}
		return downloads.Lease{}, fmt.Errorf("postgresdb: get delivery reservation: %w", err)
	}
	return leaseFromRow(row)
}

func (r downloadRepository) GetByTransferID(ctx context.Context, transferID string) (downloads.Lease, error) {
	row, err := r.store.queries.GetDeliveryReservationByTransfer(ctx, pgtype.Text{String: transferID, Valid: true})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return downloads.Lease{}, downloads.ErrNotFound
		}
		return downloads.Lease{}, fmt.Errorf("postgresdb: get reservation by transfer: %w", err)
	}
	return leaseFromTransferRow(row)
}

func (r downloadRepository) CountActiveByShare(ctx context.Context, shareID string, now time.Time) (int, error) {
	count, err := r.store.queries.CountActiveDeliveryReservations(ctx, CountActiveDeliveryReservationsParams{
		ShareID: shareID,
		Now:     timestamp(now),
	})
	if err != nil {
		return 0, fmt.Errorf("postgresdb: count active delivery reservations: %w", err)
	}
	return int(count), nil
}

func (r downloadRepository) Complete(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.CompleteDeliveryReservation(ctx, CompleteDeliveryReservationParams{
		CompletedAt: timestamp(now),
		ID:          id,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: complete delivery reservation: %w", err)
	}
	if rows > 0 {
		return nil
	}
	lease, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if lease.Status == downloads.StatusCompleted {
		return nil
	}
	return fmt.Errorf("%w: cannot complete lease in status %s", downloads.ErrNotActive, lease.Status)
}

func (r downloadRepository) Release(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.ReleaseDeliveryReservation(ctx, ReleaseDeliveryReservationParams{
		ReleasedAt: timestamp(now),
		ID:         id,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: release delivery reservation: %w", err)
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
		return fmt.Errorf("postgresdb: expire delivery reservation: %w", err)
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
		return fmt.Errorf("postgresdb: transfer reservation to server route: %w", err)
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
		return fmt.Errorf("postgresdb: delete delivery reservations: %w", err)
	}
	return nil
}

func (r downloadRepository) ListExpired(ctx context.Context, now time.Time, limit int) ([]downloads.Lease, error) {
	if limit <= 0 {
		return []downloads.Lease{}, nil
	}
	rows, err := r.store.queries.ListExpiredDeliveryReservations(ctx, ListExpiredDeliveryReservationsParams{
		ExpiresAt: timestamp(now),
		RowLimit:  int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list expired delivery reservations: %w", err)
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

func leaseFromReservationFields(id, shareID, itemID, transferID, route, capabilityID, status string, createdAt, expiresAt, completedAt, releasedAt pgtype.Timestamptz) (downloads.Lease, error) {
	lease := downloads.Lease{
		ID:           id,
		ShareID:      shareID,
		ItemID:       itemID,
		TransferID:   transferID,
		Route:        downloads.Route(route),
		CapabilityID: capabilityID,
		Status:       downloads.Status(status),
		CreatedAt:    timeFromTimestamp(createdAt),
		ExpiresAt:    timeFromTimestamp(expiresAt),
		CompletedAt:  timePtrFromTimestamp(completedAt),
		ReleasedAt:   timePtrFromTimestamp(releasedAt),
	}
	if err := lease.Validate(); err != nil {
		return downloads.Lease{}, fmt.Errorf("postgresdb: invalid stored delivery reservation %q: %w", id, err)
	}
	return lease, nil
}

// Downloads returns the delivery reservation repository.
func (s *Store) Downloads() downloads.Repository {
	return downloadRepository{store: s}
}
