package postgresdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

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
	err := r.store.queries.CreateDownloadLease(ctx, CreateDownloadLeaseParams{
		ID:           lease.ID,
		ShareID:      lease.ShareID,
		ItemID:       lease.ItemID,
		CapabilityID: lease.CapabilityID,
		Status:       string(lease.Status),
		CreatedAt:    timestamp(lease.CreatedAt),
		ExpiresAt:    timestamp(lease.ExpiresAt),
		CompletedAt:  nullTimestamp(lease.CompletedAt),
		ReleasedAt:   nullTimestamp(lease.ReleasedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return downloads.ErrConflict
		}
		return fmt.Errorf("postgresdb: create download lease: %w", err)
	}
	return nil
}

func (r downloadRepository) GetByID(ctx context.Context, id string) (downloads.Lease, error) {
	row, err := r.store.queries.GetDownloadLease(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return downloads.Lease{}, downloads.ErrNotFound
		}
		return downloads.Lease{}, fmt.Errorf("postgresdb: get download lease: %w", err)
	}
	return leaseFromRow(row)
}

func (r downloadRepository) CountActiveByShare(ctx context.Context, shareID string, now time.Time) (int, error) {
	count, err := r.store.queries.CountActiveDownloadLeases(ctx, CountActiveDownloadLeasesParams{
		ShareID: shareID,
		Now:     timestamp(now),
	})
	if err != nil {
		return 0, fmt.Errorf("postgresdb: count active download leases: %w", err)
	}
	return int(count), nil
}

func (r downloadRepository) Complete(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.CompleteDownloadLease(ctx, CompleteDownloadLeaseParams{
		CompletedAt: timestamp(now),
		ID:          id,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: complete download lease: %w", err)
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
	rows, err := r.store.queries.ReleaseDownloadLease(ctx, ReleaseDownloadLeaseParams{
		ReleasedAt: timestamp(now),
		ID:         id,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: release download lease: %w", err)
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
	rows, err := r.store.queries.ExpireDownloadLease(ctx, id)
	if err != nil {
		return fmt.Errorf("postgresdb: expire download lease: %w", err)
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

func (r downloadRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteDownloadLeasesByShare(ctx, shareID); err != nil {
		return fmt.Errorf("postgresdb: delete download leases: %w", err)
	}
	return nil
}

func (r downloadRepository) ListExpired(ctx context.Context, now time.Time, limit int) ([]downloads.Lease, error) {
	if limit <= 0 {
		return []downloads.Lease{}, nil
	}
	rows, err := r.store.queries.ListExpiredDownloadLeases(ctx, ListExpiredDownloadLeasesParams{
		ExpiresAt: timestamp(now),
		RowLimit:  int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list expired download leases: %w", err)
	}
	result := make([]downloads.Lease, 0, len(rows))
	for _, row := range rows {
		lease, err := leaseFromRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, lease)
	}
	return result, nil
}

func leaseFromRow(row DownloadLease) (downloads.Lease, error) {
	lease := downloads.Lease{
		ID:           row.ID,
		ShareID:      row.ShareID,
		ItemID:       row.ItemID,
		CapabilityID: row.CapabilityID,
		Status:       downloads.Status(row.Status),
		CreatedAt:    timeFromTimestamp(row.CreatedAt),
		ExpiresAt:    timeFromTimestamp(row.ExpiresAt),
		CompletedAt:  timePtrFromTimestamp(row.CompletedAt),
		ReleasedAt:   timePtrFromTimestamp(row.ReleasedAt),
	}
	if err := lease.Validate(); err != nil {
		return downloads.Lease{}, fmt.Errorf("postgresdb: invalid stored download lease %q: %w", row.ID, err)
	}
	return lease, nil
}

// Downloads returns the download lease repository.
func (s *Store) Downloads() downloads.Repository {
	return downloadRepository{store: s}
}
