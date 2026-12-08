package postgresdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"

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
		CreatedAt:         timestamp(share.CreatedAt),
		UpdatedAt:         timestamp(share.UpdatedAt),
		UploadDeadline:    timestamp(share.UploadDeadline),
		RequestedLifetime: share.RequestedLifetime.Milliseconds(),
		PinHash:           share.PINHash,
		RequireApproval:   share.RequireApproval,
		DownloadLimit:     nullInt32FromIntPtr(share.DownloadLimit),
		DownloadsUsed:     int32(share.DownloadsUsed),
		ActivatedAt:       nullTimestamp(share.ActivatedAt),
		ExpiresAt:         nullTimestamp(share.ExpiresAt),
		MaxExpiresAt:      nullTimestamp(share.MaxExpiresAt),
		TerminatedAt:      nullTimestamp(share.TerminatedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return sessions.ErrConflict
		}
		return fmt.Errorf("postgresdb: create share: %w", err)
	}
	return nil
}

func (r shareRepository) GetByID(ctx context.Context, id string) (sessions.Share, error) {
	row, err := r.store.queries.GetShare(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sessions.Share{}, sessions.ErrNotFound
		}
		return sessions.Share{}, fmt.Errorf("postgresdb: get share: %w", err)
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
		UpdatedAt:         timestamp(share.UpdatedAt),
		RequestedLifetime: share.RequestedLifetime.Milliseconds(),
		PinHash:           share.PINHash,
		RequireApproval:   share.RequireApproval,
		DownloadLimit:     nullInt32FromIntPtr(share.DownloadLimit),
		DownloadsUsed:     int32(share.DownloadsUsed),
		ActivatedAt:       nullTimestamp(share.ActivatedAt),
		ExpiresAt:         nullTimestamp(share.ExpiresAt),
		MaxExpiresAt:      nullTimestamp(share.MaxExpiresAt),
		TerminatedAt:      nullTimestamp(share.TerminatedAt),
		ID:                share.ID,
		ExpectedVersion:   expectedVersion,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: update share: %w", err)
	}
	if rows > 0 {
		return nil
	}

	if _, err := r.store.queries.GetShare(ctx, share.ID); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sessions.ErrNotFound
		}
		return fmt.Errorf("postgresdb: check share after update: %w", err)
	}
	return sessions.ErrConflict
}

func (r shareRepository) ListExpired(ctx context.Context, now time.Time, limit int) ([]sessions.Share, error) {
	if limit <= 0 {
		return []sessions.Share{}, nil
	}

	rows, err := r.store.queries.ListExpiredShares(ctx, ListExpiredSharesParams{
		ExpiresAt: timestamp(now),
		RowLimit:  int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list expired shares: %w", err)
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
		CreatedAt:         timeFromTimestamp(row.CreatedAt),
		UpdatedAt:         timeFromTimestamp(row.UpdatedAt),
		UploadDeadline:    timeFromTimestamp(row.UploadDeadline),
		RequestedLifetime: time.Duration(row.RequestedLifetime) * time.Millisecond,
		PINHash:           row.PinHash,
		RequireApproval:   row.RequireApproval,
		DownloadLimit:     intPtrFromNullInt32(row.DownloadLimit),
		DownloadsUsed:     int(row.DownloadsUsed),
		ActivatedAt:       timePtrFromTimestamp(row.ActivatedAt),
		ExpiresAt:         timePtrFromTimestamp(row.ExpiresAt),
		MaxExpiresAt:      timePtrFromTimestamp(row.MaxExpiresAt),
		TerminatedAt:      timePtrFromTimestamp(row.TerminatedAt),
	}
	if err := share.Validate(); err != nil {
		return sessions.Share{}, fmt.Errorf("postgresdb: invalid stored share %q: %w", row.ID, err)
	}
	return share, nil
}

func (r shareRepository) LockByID(ctx context.Context, id string) (sessions.Share, error) {
	row, err := r.store.queries.LockShare(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return sessions.Share{}, sessions.ErrNotFound
		}
		return sessions.Share{}, fmt.Errorf("postgresdb: lock share: %w", err)
	}
	return shareFromRow(row)
}

func (r shareRepository) ListDeletionPending(ctx context.Context, limit int) ([]sessions.Share, error) {
	if limit <= 0 {
		return []sessions.Share{}, nil
	}
	rows, err := r.store.queries.ListDeletionPendingShares(ctx, int32(limit))
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list deletion pending shares: %w", err)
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
		UploadDeadline: timestamp(now),
		RowLimit:       int32(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list pending past deadline: %w", err)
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

func nullInt32FromIntPtr(v *int) pgtype.Int4 {
	if v == nil {
		return pgtype.Int4{}
	}
	return pgtype.Int4{Int32: int32(*v), Valid: true}
}

func intPtrFromNullInt32(v pgtype.Int4) *int {
	if !v.Valid {
		return nil
	}
	n := int(v.Int32)
	return &n
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code == "23505"
	}
	return false
}
