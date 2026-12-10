package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"clyp.app/backend/internal/access"
)

type accessRepository struct {
	store *Store
}

var _ access.Repository = accessRepository{}

func (r accessRepository) CreateCode(ctx context.Context, code access.Code) error {
	if err := code.Validate(); err != nil {
		return err
	}
	err := r.store.queries.CreateAccessCode(ctx, CreateAccessCodeParams{
		ID:         code.ID,
		ShareID:    code.ShareID,
		KeyVersion: int64(code.KeyVersion),
		LookupHash: code.LookupHash,
		CreatedAt:  millis(code.CreatedAt),
		ExpiresAt:  millis(code.ExpiresAt),
		RevokedAt:  nullMillis(code.RevokedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return access.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create access code: %w", err)
	}
	return nil
}

func (r accessRepository) GetCodeByID(ctx context.Context, id string) (access.Code, error) {
	row, err := r.store.queries.GetAccessCodeByID(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.Code{}, access.ErrNotFound
		}
		return access.Code{}, fmt.Errorf("sqlitedb: get access code: %w", err)
	}
	return codeFromRow(row)
}

func (r accessRepository) GetCodeByLookup(ctx context.Context, lookupHash string) (access.Code, error) {
	row, err := r.store.queries.GetAccessCodeByLookup(ctx, lookupHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.Code{}, access.ErrNotFound
		}
		return access.Code{}, fmt.Errorf("sqlitedb: get access code by lookup: %w", err)
	}
	return codeFromRow(row)
}

func (r accessRepository) RevokeCode(ctx context.Context, id string, now time.Time) error {
	rows, err := r.store.queries.RevokeAccessCode(ctx, RevokeAccessCodeParams{
		RevokedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		ID:        id,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: revoke access code: %w", err)
	}
	if rows > 0 {
		return nil
	}
	if _, err := r.store.queries.GetAccessCodeByID(ctx, id); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.ErrNotFound
		}
		return fmt.Errorf("sqlitedb: check access code after revoke: %w", err)
	}
	return nil
}

func (r accessRepository) DeleteCodesByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteAccessCodesByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete access codes: %w", err)
	}
	return nil
}

func (r accessRepository) DeleteCode(ctx context.Context, id string) error {
	rows, err := r.store.queries.DeleteAccessCode(ctx, id)
	if err != nil {
		return fmt.Errorf("sqlitedb: delete access code: %w", err)
	}
	if rows == 0 {
		return access.ErrNotFound
	}
	return nil
}

func (r accessRepository) ListExpiredCodes(ctx context.Context, now time.Time, limit int) ([]access.Code, error) {
	if limit <= 0 {
		return []access.Code{}, nil
	}
	rows, err := r.store.queries.ListExpiredAccessCodes(ctx, ListExpiredAccessCodesParams{
		ExpiresAt: millis(now),
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list expired access codes: %w", err)
	}
	result := make([]access.Code, 0, len(rows))
	for _, row := range rows {
		code, err := codeFromRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, code)
	}
	return result, nil
}

func (r accessRepository) CreateRequest(ctx context.Context, request access.Request) error {
	if err := request.Validate(); err != nil {
		return err
	}
	err := r.store.queries.CreateAccessRequest(ctx, CreateAccessRequestParams{
		ID:         request.ID,
		ShareID:    request.ShareID,
		CodeID:     request.CodeID,
		Status:     string(request.Status),
		CreatedAt:  millis(request.CreatedAt),
		ExpiresAt:  millis(request.ExpiresAt),
		DecidedAt:  nullMillis(request.DecidedAt),
		ConsumedAt: nullMillis(request.ConsumedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return access.ErrConflict
		}
		return fmt.Errorf("sqlitedb: create access request: %w", err)
	}
	return nil
}

func (r accessRepository) GetRequestByID(ctx context.Context, id string) (access.Request, error) {
	row, err := r.store.queries.GetAccessRequest(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.Request{}, access.ErrNotFound
		}
		return access.Request{}, fmt.Errorf("sqlitedb: get access request: %w", err)
	}
	return requestFromRow(row)
}

func (r accessRepository) ListRequestsByShare(ctx context.Context, shareID string) ([]access.Request, error) {
	rows, err := r.store.db.QueryContext(ctx, `
		SELECT id, share_id, code_id, status, created_at, expires_at, decided_at, consumed_at
		FROM access_requests
		WHERE share_id = ?
		ORDER BY created_at DESC`, shareID)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list access requests: %w", err)
	}
	defer rows.Close()

	result := make([]access.Request, 0)
	for rows.Next() {
		var row AccessRequest
		if err := rows.Scan(&row.ID, &row.ShareID, &row.CodeID, &row.Status, &row.CreatedAt, &row.ExpiresAt, &row.DecidedAt, &row.ConsumedAt); err != nil {
			return nil, fmt.Errorf("sqlitedb: scan access request: %w", err)
		}
		request, err := requestFromRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, request)
	}
	return result, rows.Err()
}

func (r accessRepository) GetOpenRequestByCode(ctx context.Context, codeID string, now time.Time) (access.Request, error) {
	row, err := r.store.queries.GetOpenAccessRequestByCode(ctx, GetOpenAccessRequestByCodeParams{
		CodeID:    codeID,
		ExpiresAt: millis(now),
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return access.Request{}, access.ErrNotFound
		}
		return access.Request{}, fmt.Errorf("sqlitedb: get open access request: %w", err)
	}
	return requestFromRow(row)
}

func (r accessRepository) ApproveRequest(ctx context.Context, id string, now time.Time) error {
	return r.transitionRequest(ctx, "approve", id, func() (int64, error) {
		return r.store.queries.ApproveAccessRequest(ctx, ApproveAccessRequestParams{
			DecidedAt: sql.NullInt64{Int64: millis(now), Valid: true},
			ID:        id,
		})
	}, access.RequestApproved)
}

func (r accessRepository) RejectRequest(ctx context.Context, id string, now time.Time) error {
	return r.transitionRequest(ctx, "reject", id, func() (int64, error) {
		return r.store.queries.RejectAccessRequest(ctx, RejectAccessRequestParams{
			DecidedAt: sql.NullInt64{Int64: millis(now), Valid: true},
			ID:        id,
		})
	}, access.RequestRejected)
}

func (r accessRepository) ConsumeRequest(ctx context.Context, id string, now time.Time) error {
	return r.transitionRequest(ctx, "consume", id, func() (int64, error) {
		return r.store.queries.ConsumeAccessRequest(ctx, ConsumeAccessRequestParams{
			ConsumedAt: sql.NullInt64{Int64: millis(now), Valid: true},
			ID:         id,
		})
	}, access.RequestConsumed)
}

func (r accessRepository) ExpireRequest(ctx context.Context, id string, _ time.Time) error {
	return r.transitionRequest(ctx, "expire", id, func() (int64, error) {
		return r.store.queries.ExpireAccessRequest(ctx, id)
	}, access.RequestExpired)
}

func (r accessRepository) DeleteRequestsByShare(ctx context.Context, shareID string) error {
	if err := r.store.queries.DeleteAccessRequestsByShare(ctx, shareID); err != nil {
		return fmt.Errorf("sqlitedb: delete access requests: %w", err)
	}
	return nil
}

func (r accessRepository) ListExpiredRequests(ctx context.Context, now time.Time, limit int) ([]access.Request, error) {
	if limit <= 0 {
		return []access.Request{}, nil
	}
	rows, err := r.store.queries.ListExpiredAccessRequests(ctx, ListExpiredAccessRequestsParams{
		ExpiresAt: millis(now),
		RowLimit:  int64(limit),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list expired access requests: %w", err)
	}
	result := make([]access.Request, 0, len(rows))
	for _, row := range rows {
		request, err := requestFromRow(row)
		if err != nil {
			return nil, err
		}
		result = append(result, request)
	}
	return result, nil
}

func (r accessRepository) transitionRequest(ctx context.Context, action, id string, update func() (int64, error), desired access.RequestStatus) error {
	rows, err := update()
	if err != nil {
		return fmt.Errorf("sqlitedb: %s access request: %w", action, err)
	}
	if rows > 0 {
		return nil
	}
	current, err := r.GetRequestByID(ctx, id)
	if err != nil {
		return err
	}
	if current.Status == desired {
		return nil
	}
	return fmt.Errorf("%w: cannot %s request in status %s", access.ErrInvalidTransition, action, current.Status)
}

func codeFromRow(row AccessCode) (access.Code, error) {
	code := access.Code{
		ID:         row.ID,
		ShareID:    row.ShareID,
		KeyVersion: int(row.KeyVersion),
		LookupHash: row.LookupHash,
		CreatedAt:  timeFromMillis(row.CreatedAt),
		ExpiresAt:  timeFromMillis(row.ExpiresAt),
		RevokedAt:  timePtrFromNull(row.RevokedAt),
	}
	if err := code.Validate(); err != nil {
		return access.Code{}, fmt.Errorf("sqlitedb: invalid stored access code %q: %w", row.ID, err)
	}
	return code, nil
}

func requestFromRow(row AccessRequest) (access.Request, error) {
	request := access.Request{
		ID:         row.ID,
		ShareID:    row.ShareID,
		CodeID:     row.CodeID,
		Status:     access.RequestStatus(row.Status),
		CreatedAt:  timeFromMillis(row.CreatedAt),
		ExpiresAt:  timeFromMillis(row.ExpiresAt),
		DecidedAt:  timePtrFromNull(row.DecidedAt),
		ConsumedAt: timePtrFromNull(row.ConsumedAt),
	}
	if err := request.Validate(); err != nil {
		return access.Request{}, fmt.Errorf("sqlitedb: invalid stored access request %q: %w", row.ID, err)
	}
	return request, nil
}

// Access returns the numeric-code and approval repository.
func (s *Store) Access() access.Repository {
	return accessRepository{store: s}
}
