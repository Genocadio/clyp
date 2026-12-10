package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"clyp.app/backend/internal/uploads"
)

type uploadRepository struct {
	store *Store
}

var _ uploads.Repository = uploadRepository{}

func (r uploadRepository) Create(ctx context.Context, upload uploads.Upload) error {
	if err := upload.Validate(); err != nil {
		return err
	}

	err := r.store.queries.CreateUpload(ctx, CreateUploadParams{
		ID:            upload.ID,
		ShareID:       upload.ShareID,
		Name:          upload.Name,
		ContentType:   upload.ContentType,
		Size:          upload.Size,
		UploadedBytes: upload.Offset,
		StorageKey:    upload.StorageKey,
		Status:        string(upload.Status),
		ItemID:        nullString(upload.ItemID),
		CreatedAt:     millis(upload.CreatedAt),
		UpdatedAt:     millis(upload.UpdatedAt),
		CompletedAt:   nullMillis(upload.CompletedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return uploads.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create upload: %w", err)
	}
	return nil
}

func (r uploadRepository) GetByID(ctx context.Context, id string) (uploads.Upload, error) {
	row, err := r.store.queries.GetUpload(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return uploads.Upload{}, uploads.ErrNotFound
		}
		return uploads.Upload{}, fmt.Errorf("sqlitedb: get upload: %w", err)
	}
	return uploadFromRow(row)
}

func (r uploadRepository) ListByShare(ctx context.Context, shareID string) ([]uploads.Upload, error) {
	rows, err := r.store.queries.ListUploadsByShare(ctx, shareID)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list uploads: %w", err)
	}

	result := make([]uploads.Upload, 0, len(rows))
	for _, row := range rows {
		upload, err := uploadFromRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, upload)
	}
	return result, nil
}

func (r uploadRepository) UpdateProgress(ctx context.Context, id string, offset int64, now time.Time) error {
	rows, err := r.store.queries.UpdateUploadProgress(ctx, UpdateUploadProgressParams{
		UploadedBytes: offset,
		UpdatedAt:     millis(now),
		ID:            id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: update upload progress: %w", err)
	}
	if rows > 0 {
		return nil
	}
	return r.transitionFailure(ctx, id, "update progress")
}

func (r uploadRepository) Complete(ctx context.Context, id, itemID string, now time.Time) error {
	rows, err := r.store.queries.CompleteUpload(ctx, CompleteUploadParams{
		ItemID:      nullString(itemID),
		UpdatedAt:   millis(now),
		CompletedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:          id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: complete upload: %w", err)
	}
	if rows > 0 {
		return nil
	}
	return r.transitionFailure(ctx, id, "complete")
}

func (r uploadRepository) Abort(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.AbortUpload(ctx, AbortUploadParams{
		UpdatedAt: millis(now),
		ID:        id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: abort upload: %w", err)
	}
	if rows > 0 {
		return nil
	}

	upload, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	if upload.Status == uploads.StatusAborted {
		return nil
	}
	return uploads.ErrInvalidTransition
}

func (r uploadRepository) ListAbandoned(ctx context.Context, before time.Time, limit int) ([]uploads.Upload, error) {
	if limit <= 0 {
		return []uploads.Upload{}, nil
	}
	rows, err := r.store.queries.ListAbandonedUploads(ctx, ListAbandonedUploadsParams{
		UpdatedBefore: millis(before),
		RowLimit:      int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list abandoned uploads: %w", err)
	}

	result := make([]uploads.Upload, 0, len(rows))
	for _, row := range rows {
		upload, err := uploadFromRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, upload)
	}
	return result, nil
}

func (r uploadRepository) ListStorageKeys(ctx context.Context) ([]string, error) {
	keys, err := r.store.queries.ListUploadStorageKeys(ctx)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list upload storage keys: %w", err)
	}
	return keys, nil
}

func (r uploadRepository) DeleteByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteUploadsByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete uploads: %w", err)
	}
	return nil
}

func (r uploadRepository) DeleteByItemID(ctx context.Context, itemID string) error {
	if _, err := r.store.queries.db.ExecContext(ctx, `DELETE FROM uploads WHERE item_id = ?`, itemID); err != nil {
		return fmt.Errorf("sqlitedb: delete upload for item: %w", err)
	}
	return nil
}

func (r uploadRepository) transitionFailure(ctx context.Context, id, action string) error {
	upload, err := r.GetByID(ctx, id)
	if err != nil {
		return err
	}
	return fmt.Errorf("%w: cannot %s upload in status %s", uploads.ErrInvalidTransition, action, upload.Status)
}

func uploadFromRow(row Upload) (uploads.Upload, error) {
	upload := uploads.Upload{
		ID:          row.ID,
		ShareID:     row.ShareID,
		Name:        row.Name,
		ContentType: row.ContentType,
		Size:        row.Size,
		Offset:      row.UploadedBytes,
		StorageKey:  row.StorageKey,
		Status:      uploads.Status(row.Status),
		ItemID:      stringFromNull(row.ItemID),
		CreatedAt:   timeFromMillis(row.CreatedAt),
		UpdatedAt:   timeFromMillis(row.UpdatedAt),
		CompletedAt: timePtrFromNull(row.CompletedAt),
	}
	if err := upload.Validate(); err != nil {
		return uploads.Upload{}, fmt.Errorf("sqlitedb: invalid stored upload %q: %w", row.ID, err)
	}
	return upload, nil
}

func nullString(value string) sql.NullString {
	if value == "" {
		return sql.NullString{}
	}
	return sql.NullString{String: value, Valid: true}
}

func stringFromNull(value sql.NullString) string {
	if !value.Valid {
		return ""
	}
	return value.String
}

// Uploads returns the upload repository.
func (s *Store) Uploads() uploads.Repository {
	return uploadRepository{store: s}
}
