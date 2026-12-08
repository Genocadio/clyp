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
	err := r.store.queries.CreateDownloadLease(ctx, CreateDownloadLeaseParams{
		ID:           lease.ID,
		ShareID:      lease.ShareID,
		ItemID:       lease.ItemID,
		CapabilityID: lease.CapabilityID,
		Status:       string(lease.Status),
		CreatedAt:    millis(lease.CreatedAt),
		ExpiresAt:    millis(lease.ExpiresAt),
		CompletedAt:  nullMillis(lease.CompletedAt),
		ReleasedAt:   nullMillis(lease.ReleasedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return downloads.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create download lease: %w", err)
	}
	return nil
}

func (r downloadRepository) GetByID(ctx context.Context, id string) (downloads.Lease, error) {
	row, err := r.store.queries.GetDownloadLease(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return downloads.Lease{}, downloads.ErrNotFound
		}
		return downloads.Lease{}, fmt.Errorf("sqlitedb: get download lease: %w", err)
	}
	return leaseFromRow(row)
}

func (r downloadRepository) CountActiveByShare(ctx context.Context, shareID string, now time.Time) (int, error) {
	count, err := r.store.queries.CountActiveDownloadLeases(ctx, CountActiveDownloadLeasesParams{
		ShareID: shareID,
		Now:     millis(now),
	})
	if err != nil {
		return 0, fmt.Errorf("sqlitedb: count active download leases: %w", err)
	}
	return int(count), nil
}

func (r downloadRepository) Complete(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.CompleteDownloadLease(ctx, CompleteDownloadLeaseParams{
		CompletedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:          id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: complete download lease: %w", err)
	}
	if rows > 0 {
		return nil
	}
	return r.transitionFailure(ctx, id, "complete")
}

func (r downloadRepository) Release(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.ReleaseDownloadLease(ctx, ReleaseDownloadLeaseParams{
		ReleasedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:         id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: release download lease: %w", err)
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
		return fmt.Errorf("sqlitedb: expire download lease: %w", err)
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
		return fmt.Errorf("sqlitedb: delete download leases: %w", err)
	}
	return nil
}

func (r downloadRepository) ListExpired(ctx context.Context, now time.Time, limit int) ([]downloads.Lease, error) {
	if limit <= 0 {
		return []downloads.Lease{}, nil
	}
	rows, err := r.store.queries.ListExpiredDownloadLeases(ctx, ListExpiredDownloadLeasesParams{
		ExpiresAt: millis(now),
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list expired download leases: %w", err)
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

func leaseFromRow(row DownloadLease) (downloads.Lease, error) {
	lease := downloads.Lease{
		ID:           row.ID,
		ShareID:      row.ShareID,
		ItemID:       row.ItemID,
		CapabilityID: row.CapabilityID,
		Status:       downloads.Status(row.Status),
		CreatedAt:    timeFromMillis(row.CreatedAt),
		ExpiresAt:    timeFromMillis(row.ExpiresAt),
		CompletedAt:  timePtrFromNull(row.CompletedAt),
		ReleasedAt:   timePtrFromNull(row.ReleasedAt),
	}
	if err := lease.Validate(); err != nil {
		return downloads.Lease{}, fmt.Errorf("sqlitedb: invalid stored download lease %q: %w", row.ID, err)
	}
	return lease, nil
}

// Downloads returns the download lease repository.
func (s *Store) Downloads() downloads.Repository {
	return downloadRepository{store: s}
}
