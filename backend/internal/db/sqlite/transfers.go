package sqlitedb

import (
	"context"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"time"

	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/sessions"
)

type transferRepository struct {
	store *Store
}

var _ dbpkg.TransferRepository = transferRepository{}

func (r transferRepository) CreateSession(ctx context.Context, transfer dbpkg.TransferSession) error {
	fileName, contentType, fileSize, fileSHA256 := transferFileValues(transfer.File)
	err := r.store.queries.CreateTransferSession(ctx, CreateTransferSessionParams{
		ID:                    transfer.ID,
		ShareID:               transfer.ShareID,
		OwnerCapabilityID:     transfer.OwnerCapabilityID,
		RecipientCapabilityID: nullString(transfer.RecipientCapabilityID),
		Route:                 transfer.Route,
		RelayOnly:             boolToInt(transfer.RelayOnly),
		State:                 transfer.State,
		CreatedAt:             millis(transfer.CreatedAt),
		UpdatedAt:             millis(transfer.UpdatedAt),
		ExpiresAt:             millis(transfer.ExpiresAt),
		FileName:              fileName,
		FileContentType:       contentType,
		FileSize:              fileSize,
		FileSha256:            fileSHA256,
		DirectItemID:          nullString(transfer.DirectItemID),
		FallbackUploadID:      nullString(transfer.FallbackUploadID),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbpkg.ErrTransferSessionConflict
		}
		return fmt.Errorf("sqlitedb: create transfer session: %w", err)
	}
	return nil
}

func (r transferRepository) GetSessionByID(ctx context.Context, id string) (dbpkg.TransferSession, error) {
	row, err := r.store.queries.GetTransferSession(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return dbpkg.TransferSession{}, dbpkg.ErrTransferSessionNotFound
		}
		return dbpkg.TransferSession{}, fmt.Errorf("sqlitedb: get transfer session: %w", err)
	}
	return transferSessionFromFields(
		row.ID, row.ShareID, row.OwnerCapabilityID, row.RecipientCapabilityID,
		row.Route, row.RelayOnly != 0, row.State, row.CreatedAt, row.UpdatedAt,
		row.ExpiresAt, row.FileName, row.FileContentType, row.FileSize, row.FileSha256,
		row.DirectItemID, row.FallbackUploadID,
	)
}

func (r transferRepository) LockSessionByID(ctx context.Context, id string) (dbpkg.TransferSession, error) {
	row, err := r.store.queries.LockTransferSession(ctx, id)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return dbpkg.TransferSession{}, dbpkg.ErrTransferSessionNotFound
		}
		return dbpkg.TransferSession{}, fmt.Errorf("sqlitedb: lock transfer session: %w", err)
	}
	return transferSessionFromFields(
		row.ID, row.ShareID, row.OwnerCapabilityID, row.RecipientCapabilityID,
		row.Route, row.RelayOnly != 0, row.State, row.CreatedAt, row.UpdatedAt,
		row.ExpiresAt, row.FileName, row.FileContentType, row.FileSize, row.FileSha256,
		row.DirectItemID, row.FallbackUploadID,
	)
}

func (r transferRepository) ListUnexpiredSessions(ctx context.Context, now time.Time) ([]dbpkg.TransferSession, error) {
	rows, err := r.store.queries.ListUnexpiredTransferSessions(ctx, millis(now))
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list transfer sessions: %w", err)
	}
	result := make([]dbpkg.TransferSession, 0, len(rows))
	for _, row := range rows {
		transfer, err := transferSessionFromFields(
			row.ID, row.ShareID, row.OwnerCapabilityID, row.RecipientCapabilityID,
			row.Route, row.RelayOnly != 0, row.State, row.CreatedAt, row.UpdatedAt,
			row.ExpiresAt, row.FileName, row.FileContentType, row.FileSize, row.FileSha256,
			row.DirectItemID, row.FallbackUploadID,
		)
		if err != nil {
			return nil, err
		}
		result = append(result, transfer)
	}
	return result, nil
}

func (r transferRepository) UpdateSession(ctx context.Context, transfer dbpkg.TransferSession) error {
	fileName, contentType, fileSize, fileSHA256 := transferFileValues(transfer.File)
	rows, err := r.store.queries.UpdateTransferSession(ctx, UpdateTransferSessionParams{
		RecipientCapabilityID: nullString(transfer.RecipientCapabilityID),
		Route:                 transfer.Route,
		RelayOnly:             boolToInt(transfer.RelayOnly),
		State:                 transfer.State,
		UpdatedAt:             millis(transfer.UpdatedAt),
		ExpiresAt:             millis(transfer.ExpiresAt),
		FileName:              fileName,
		FileContentType:       contentType,
		FileSize:              fileSize,
		FileSha256:            fileSHA256,
		DirectItemID:          nullString(transfer.DirectItemID),
		FallbackUploadID:      nullString(transfer.FallbackUploadID),
		ID:                    transfer.ID,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: update transfer session: %w", err)
	}
	if rows == 0 {
		return dbpkg.ErrTransferSessionNotFound
	}
	return nil
}

func (r transferRepository) CreateJoinRequest(ctx context.Context, request dbpkg.TransferJoinRequest) error {
	err := r.store.queries.CreateTransferJoinRequest(ctx, CreateTransferJoinRequestParams{
		ID:           request.ID,
		TransferID:   request.TransferID,
		CapabilityID: request.CapabilityID,
		Status:       request.Status,
		CreatedAt:    millis(request.CreatedAt),
		ExpiresAt:    millis(request.ExpiresAt),
		DecidedAt:    nullMillis(request.DecidedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbpkg.ErrTransferJoinRequestConflict
		}
		return fmt.Errorf("sqlitedb: create transfer join request: %w", err)
	}
	return nil
}

func (r transferRepository) GetJoinRequest(ctx context.Context, transferID, id string) (dbpkg.TransferJoinRequest, error) {
	row, err := r.store.queries.GetTransferJoinRequest(ctx, GetTransferJoinRequestParams{TransferID: transferID, ID: id})
	if err != nil {
		return transferJoinRequestNotFound(err, "get")
	}
	return transferJoinRequestFromRow(row), nil
}

func (r transferRepository) LockJoinRequest(ctx context.Context, transferID, id string) (dbpkg.TransferJoinRequest, error) {
	row, err := r.store.queries.LockTransferJoinRequest(ctx, LockTransferJoinRequestParams{TransferID: transferID, ID: id})
	if err != nil {
		return transferJoinRequestNotFound(err, "lock")
	}
	return transferJoinRequestFromRow(row), nil
}

func (r transferRepository) GetJoinRequestByCapability(ctx context.Context, transferID, capabilityID string) (dbpkg.TransferJoinRequest, error) {
	row, err := r.store.queries.GetTransferJoinRequestByCapability(ctx, GetTransferJoinRequestByCapabilityParams{
		TransferID: transferID, CapabilityID: capabilityID,
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return dbpkg.TransferJoinRequest{}, dbpkg.ErrTransferJoinRequestNotFound
		}
		return dbpkg.TransferJoinRequest{}, fmt.Errorf("sqlitedb: get transfer join request by capability: %w", err)
	}
	return transferJoinRequestFromRow(row), nil
}

func (r transferRepository) ListPendingJoinRequests(ctx context.Context, transferID string, now time.Time) ([]dbpkg.TransferJoinRequest, error) {
	rows, err := r.store.queries.ListPendingTransferJoinRequests(ctx, ListPendingTransferJoinRequestsParams{
		TransferID: transferID,
		Now:        millis(now),
	})
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: list pending transfer join requests: %w", err)
	}
	result := make([]dbpkg.TransferJoinRequest, 0, len(rows))
	for _, row := range rows {
		result = append(result, transferJoinRequestFromRow(row))
	}
	return result, nil
}

func (r transferRepository) CountJoinRequests(ctx context.Context, transferID string) (int, error) {
	count, err := r.store.queries.CountTransferJoinRequests(ctx, transferID)
	if err != nil {
		return 0, fmt.Errorf("sqlitedb: count transfer join requests: %w", err)
	}
	return int(count), nil
}

func (r transferRepository) UpdateJoinRequest(ctx context.Context, request dbpkg.TransferJoinRequest, expectedStatus string) error {
	rows, err := r.store.queries.UpdateTransferJoinRequest(ctx, UpdateTransferJoinRequestParams{
		Status:         request.Status,
		DecidedAt:      nullMillis(request.DecidedAt),
		TransferID:     request.TransferID,
		ID:             request.ID,
		ExpectedStatus: expectedStatus,
	})
	if err != nil {
		return fmt.Errorf("sqlitedb: update transfer join request: %w", err)
	}
	if rows == 0 {
		return dbpkg.ErrTransferJoinRequestConflict
	}
	return nil
}

func (r transferRepository) ExpirePendingJoinRequests(ctx context.Context, transferID string, now time.Time) error {
	if err := r.store.queries.ExpirePendingTransferJoinRequests(ctx, ExpirePendingTransferJoinRequestsParams{
		Now:        sql.NullInt64{Int64: millis(now), Valid: true},
		TransferID: transferID,
	}); err != nil {
		return fmt.Errorf("sqlitedb: expire transfer join requests: %w", err)
	}
	return nil
}

func (r transferRepository) CreateTicket(ctx context.Context, ticket dbpkg.TransferTicket) error {
	err := r.store.queries.CreateTransferTicket(ctx, CreateTransferTicketParams{
		TokenHash:       hex.EncodeToString(ticket.TokenHash[:]),
		TransferID:      ticket.TransferID,
		CapabilityID:    ticket.CapabilityID,
		ShareID:         ticket.ShareID,
		ParentTokenHash: hex.EncodeToString(ticket.ParentTokenHash[:]),
		Role:            ticket.Role,
		Kind:            ticket.Kind,
		Permission:      ticket.Permission,
		ExpiresAt:       millis(ticket.ExpiresAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbpkg.ErrTransferSessionConflict
		}
		return fmt.Errorf("sqlitedb: create transfer ticket: %w", err)
	}
	return nil
}

func (r transferRepository) ConsumeTicket(ctx context.Context, hash [32]byte, now time.Time) (dbpkg.TransferTicket, error) {
	row, err := r.store.queries.ConsumeTransferTicket(ctx, ConsumeTransferTicketParams{
		ConsumedAt: sql.NullInt64{Int64: millis(now), Valid: true},
		TokenHash:  hex.EncodeToString(hash[:]),
	})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return dbpkg.TransferTicket{}, dbpkg.ErrTransferSessionNotFound
		}
		return dbpkg.TransferTicket{}, fmt.Errorf("sqlitedb: consume transfer ticket: %w", err)
	}
	return transferTicketFromFields(row.TokenHash, row.TransferID, row.CapabilityID, row.ShareID,
		row.ParentTokenHash, row.Role, row.Kind, row.Permission, row.ExpiresAt, row.ConsumedAt)
}

func (r transferRepository) DeleteExpiredTickets(ctx context.Context, now time.Time) error {
	if err := r.store.queries.DeleteExpiredTransferTickets(ctx, millis(now)); err != nil {
		return fmt.Errorf("sqlitedb: delete expired transfer tickets: %w", err)
	}
	return nil
}

func (s *Store) Transfers() dbpkg.TransferRepository {
	return transferRepository{store: s}
}

func transferSessionFromFields(
	id, shareID, ownerCapabilityID, recipientCapabilityID, route string,
	relayOnly bool, state string, createdAt, updatedAt, expiresAt int64,
	fileName, contentType sql.NullString, fileSize sql.NullInt64, fileSHA256 sql.NullString,
	directItemID string,
	fallbackUploadID string,
) (dbpkg.TransferSession, error) {
	var file *sessions.FileMetadata
	if fileName.Valid || contentType.Valid || fileSize.Valid || fileSHA256.Valid {
		if !fileName.Valid || !contentType.Valid || !fileSize.Valid || !fileSHA256.Valid {
			return dbpkg.TransferSession{}, fmt.Errorf("sqlitedb: transfer session %q has incomplete file metadata", id)
		}
		file = &sessions.FileMetadata{
			Name:        fileName.String,
			ContentType: contentType.String,
			Size:        fileSize.Int64,
			SHA256:      fileSHA256.String,
		}
		if err := file.Validate(); err != nil {
			return dbpkg.TransferSession{}, fmt.Errorf("sqlitedb: invalid file metadata for transfer %q: %w", id, err)
		}
	}
	return dbpkg.TransferSession{
		ID:                    id,
		ShareID:               shareID,
		OwnerCapabilityID:     ownerCapabilityID,
		RecipientCapabilityID: recipientCapabilityID,
		Route:                 route,
		RelayOnly:             relayOnly,
		State:                 state,
		CreatedAt:             timeFromMillis(createdAt),
		UpdatedAt:             timeFromMillis(updatedAt),
		ExpiresAt:             timeFromMillis(expiresAt),
		File:                  file,
		DirectItemID:          directItemID,
		FallbackUploadID:      fallbackUploadID,
	}, nil
}

func transferJoinRequestFromRow(row TransferJoinRequest) dbpkg.TransferJoinRequest {
	return dbpkg.TransferJoinRequest{
		ID:           row.ID,
		TransferID:   row.TransferID,
		CapabilityID: row.CapabilityID,
		Status:       row.Status,
		CreatedAt:    timeFromMillis(row.CreatedAt),
		ExpiresAt:    timeFromMillis(row.ExpiresAt),
		DecidedAt:    timePtrFromNull(row.DecidedAt),
	}
}

func transferJoinRequestNotFound(err error, action string) (dbpkg.TransferJoinRequest, error) {
	if errors.Is(err, sql.ErrNoRows) {
		return dbpkg.TransferJoinRequest{}, dbpkg.ErrTransferJoinRequestNotFound
	}
	return dbpkg.TransferJoinRequest{}, fmt.Errorf("sqlitedb: %s transfer join request: %w", action, err)
}

func transferTicketFromFields(tokenHash, transferID, capabilityID, shareID, parentTokenHash, role, kind, permission string,
	expiresAt int64, consumedAt sql.NullInt64,
) (dbpkg.TransferTicket, error) {
	raw, err := hex.DecodeString(tokenHash)
	if err != nil || len(raw) != 32 {
		return dbpkg.TransferTicket{}, fmt.Errorf("sqlitedb: invalid transfer ticket hash")
	}
	parentRaw, err := hex.DecodeString(parentTokenHash)
	if err != nil || len(parentRaw) != 32 {
		return dbpkg.TransferTicket{}, fmt.Errorf("sqlitedb: invalid parent capability ticket hash")
	}
	var hash [32]byte
	var parentHash [32]byte
	copy(hash[:], raw)
	copy(parentHash[:], parentRaw)
	return dbpkg.TransferTicket{
		TokenHash: hash, TransferID: transferID, CapabilityID: capabilityID,
		ShareID: shareID, ParentTokenHash: parentHash, Role: role, Kind: kind, Permission: permission,
		ExpiresAt: timeFromMillis(expiresAt), ConsumedAt: timePtrFromNull(consumedAt),
	}, nil
}

func transferFileValues(file *sessions.FileMetadata) (sql.NullString, sql.NullString, sql.NullInt64, sql.NullString) {
	if file == nil {
		return sql.NullString{}, sql.NullString{}, sql.NullInt64{}, sql.NullString{}
	}
	return sql.NullString{String: file.Name, Valid: true},
		sql.NullString{String: file.ContentType, Valid: true},
		sql.NullInt64{Int64: file.Size, Valid: true},
		sql.NullString{String: file.SHA256, Valid: true}
}
