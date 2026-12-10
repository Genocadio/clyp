package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"clyp.app/backend/internal/sessions"
)

type shareRepository struct {
	store *Store
}

var _ sessions.ShareRepository = shareRepository{}

func (r shareRepository) Create(ctx context.Context, share sessions.Share) error {
	if err := share.Validate(); err != nil {
		return err
	}

	err := r.store.queries.CreateShare(ctx, CreateShareParams{
		ID:                share.ID,
		Status:            string(share.Status),
		Version:           share.Version,
		CreatedAt:         millis(share.CreatedAt),
		UpdatedAt:         millis(share.UpdatedAt),
		UploadDeadline:    millis(share.UploadDeadline),
		RequestedLifetime: share.RequestedLifetime.Milliseconds(),
		PinHash:           share.PINHash,
		RequireApproval:   boolToInt(share.RequireApproval),
		DownloadLimit:     nullInt64FromIntPtr(share.DownloadLimit),
		DownloadsUsed:     int64(share.DownloadsUsed),
		ActivatedAt:       nullMillis(share.ActivatedAt),
		ExpiresAt:         nullMillis(share.ExpiresAt),
		MaxExpiresAt:      nullMillis(share.MaxExpiresAt),
		TerminatedAt:      nullMillis(share.TerminatedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return sessions.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create share: %w", err)
	}
	return nil
}

func (r shareRepository) GetByID(ctx context.Context, id string) (sessions.Share, error) {
	row, err := r.store.queries.GetShare(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sessions.Share{}, sessions.ErrNotFound
		}
		return sessions.Share{}, fmt.Errorf("sqlitedb: get share: %w", err)
	}
	return shareFromRow(row)
}

func (r shareRepository) Update(ctx context.Context, share sessions.Share, expectedVersion int64) error {
	if err := share.Validate(); err != nil {
		return err
	}

	rows, err := r.store.queries.UpdateShare(ctx, UpdateShareParams{
		Status:            string(share.Status),
		NewVersion:        share.Version,
		UpdatedAt:         millis(share.UpdatedAt),
		RequestedLifetime: share.RequestedLifetime.Milliseconds(),
		PinHash:           share.PINHash,
		RequireApproval:   boolToInt(share.RequireApproval),
		DownloadLimit:     nullInt64FromIntPtr(share.DownloadLimit),
		DownloadsUsed:     int64(share.DownloadsUsed),
		ActivatedAt:       nullMillis(share.ActivatedAt),
		ExpiresAt:         nullMillis(share.ExpiresAt),
		MaxExpiresAt:      nullMillis(share.MaxExpiresAt),
		TerminatedAt:      nullMillis(share.TerminatedAt),
		ID:                share.ID,
		ExpectedVersion:   expectedVersion,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: update share: %w", err)
	}
	if rows > 0 {
		return nil
	}

	if _, err := r.store.queries.GetShare(ctx, share.ID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sessions.ErrNotFound
		}
		return fmt.Errorf("sqlitedb: check share after update: %w", err)
	}
	return sessions.ErrConflict
}

func (r shareRepository) ListExpired(ctx context.Context, now time.Time, limit int) ([]sessions.Share, error) {
	if limit <= 0 {
		return []sessions.Share{}, nil
	}

	rows, err := r.store.queries.ListExpiredShares(ctx, ListExpiredSharesParams{
		ExpiresAt: sql.NullInt64{Int64: millis(now), Valid: true},
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list expired shares: %w", err)
	}

	shares := make([]sessions.Share, 0, len(rows))
	for _, row := range rows {
		share, err := shareFromRow(row)
		if err != nil {
			return nil, err
		}
		shares = append(shares, share)
	}
	return shares, nil
}

func shareFromRow(row Share) (sessions.Share, error) {
	share := sessions.Share{
		ID:                row.ID,
		Status:            sessions.Status(row.Status),
		Version:           row.Version,
		CreatedAt:         timeFromMillis(row.CreatedAt),
		UpdatedAt:         timeFromMillis(row.UpdatedAt),
		UploadDeadline:    timeFromMillis(row.UploadDeadline),
		RequestedLifetime: time.Duration(row.RequestedLifetime) * time.Millisecond,
		PINHash:           row.PinHash,
		RequireApproval:   row.RequireApproval != 0,
		DownloadLimit:     intPtrFromNull(row.DownloadLimit),
		DownloadsUsed:     int(row.DownloadsUsed),
		ActivatedAt:       timePtrFromNull(row.ActivatedAt),
		ExpiresAt:         timePtrFromNull(row.ExpiresAt),
		MaxExpiresAt:      timePtrFromNull(row.MaxExpiresAt),
		TerminatedAt:      timePtrFromNull(row.TerminatedAt),
	}
	if err := share.Validate(); err != nil {
		return sessions.Share{}, fmt.Errorf("sqlitedb: invalid stored share %q: %w", row.ID, err)
	}
	return share, nil
}

func millis(t time.Time) int64 {
	return t.UTC().UnixMilli()
}

func timeFromMillis(value int64) time.Time {
	return time.UnixMilli(value).UTC()
}

func nullMillis(t *time.Time) sql.NullInt64 {
	if t == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: millis(*t), Valid: true}
}

func timePtrFromNull(value sql.NullInt64) *time.Time {
	if !value.Valid {
		return nil
	}
	t := timeFromMillis(value.Int64)
	return &t
}

func (r shareRepository) LockByID(ctx context.Context, id string) (sessions.Share, error) {
	row, err := r.store.queries.LockShare(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return sessions.Share{}, sessions.ErrNotFound
		}
		return sessions.Share{}, fmt.Errorf("sqlitedb: lock share: %w", err)
	}
	return shareFromRow(row)
}

func (r shareRepository) ListDeletionPending(ctx context.Context, limit int) ([]sessions.Share, error) {
	if limit <= 0 {
		return []sessions.Share{}, nil
	}
	rows, err := r.store.queries.ListDeletionPendingShares(ctx, int64(limit))
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list deletion pending shares: %w", err)
	}
	shares := make([]sessions.Share, 0, len(rows))
	for _, row := range rows {
		share, err := shareFromRow(row)
		if err != nil {
			return nil, err
		}
		shares = append(shares, share)
	}
	return shares, nil
}

func (r shareRepository) ListPendingPastDeadline(ctx context.Context, now time.Time, limit int) ([]sessions.Share, error) {
	if limit <= 0 {
		return []sessions.Share{}, nil
	}
	rows, err := r.store.queries.ListPendingSharesPastDeadline(ctx, ListPendingSharesPastDeadlineParams{
		UploadDeadline: millis(now),
		RowLimit:       int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list pending past deadline: %w", err)
	}
	shares := make([]sessions.Share, 0, len(rows))
	for _, row := range rows {
		share, err := shareFromRow(row)
		if err != nil {
			return nil, err
		}
		shares = append(shares, share)
	}
	return shares, nil
}

func boolToInt(v bool) int64 {
	if v {
		return 1
	}
	return 0
}

func nullInt64FromIntPtr(v *int) sql.NullInt64 {
	if v == nil {
		return sql.NullInt64{}
	}
	return sql.NullInt64{Int64: int64(*v), Valid: true}
}

func isUniqueViolation(err error) bool {
	return strings.Contains(err.Error(), "UNIQUE constraint failed")
}
