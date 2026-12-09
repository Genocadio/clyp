package postgresdb

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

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
		RecipientCapabilityID: nullText(transfer.RecipientCapabilityID),
		Route:                 transfer.Route,
		RelayOnly:             transfer.RelayOnly,
		State:                 transfer.State,
		CreatedAt:             timestamp(transfer.CreatedAt),
		UpdatedAt:             timestamp(transfer.UpdatedAt),
		ExpiresAt:             timestamp(transfer.ExpiresAt),
		FileName:              fileName,
		FileContentType:       contentType,
		FileSize:              fileSize,
		FileSha256:            fileSHA256,
		DirectItemID:          nullText(transfer.DirectItemID),
		FallbackUploadID:      nullText(transfer.FallbackUploadID),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbpkg.ErrTransferSessionConflict
		}
		return fmt.Errorf("postgresdb: create transfer session: %w", err)
	}
	return nil
}

func (r transferRepository) GetSessionByID(ctx context.Context, id string) (dbpkg.TransferSession, error) {
	row, err := r.store.queries.GetTransferSession(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbpkg.TransferSession{}, dbpkg.ErrTransferSessionNotFound
		}
		return dbpkg.TransferSession{}, fmt.Errorf("postgresdb: get transfer session: %w", err)
	}
	return transferSessionFromFields(
		row.ID, row.ShareID, row.OwnerCapabilityID, row.RecipientCapabilityID,
		row.Route, row.RelayOnly, row.State, row.CreatedAt, row.UpdatedAt,
		row.ExpiresAt, row.FileName, row.FileContentType, row.FileSize, row.FileSha256,
		row.DirectItemID, row.FallbackUploadID,
	)
}

func (r transferRepository) LockSessionByID(ctx context.Context, id string) (dbpkg.TransferSession, error) {
	row, err := r.store.queries.LockTransferSession(ctx, id)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbpkg.TransferSession{}, dbpkg.ErrTransferSessionNotFound
		}
		return dbpkg.TransferSession{}, fmt.Errorf("postgresdb: lock transfer session: %w", err)
	}
	return transferSessionFromFields(
		row.ID, row.ShareID, row.OwnerCapabilityID, row.RecipientCapabilityID,
		row.Route, row.RelayOnly, row.State, row.CreatedAt, row.UpdatedAt,
		row.ExpiresAt, row.FileName, row.FileContentType, row.FileSize, row.FileSha256,
		row.DirectItemID, row.FallbackUploadID,
	)
}

func (r transferRepository) ListUnexpiredSessions(ctx context.Context, now time.Time) ([]dbpkg.TransferSession, error) {
	rows, err := r.store.queries.ListUnexpiredTransferSessions(ctx, timestamp(now))
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list transfer sessions: %w", err)
	}
	result := make([]dbpkg.TransferSession, 0, len(rows))
	for _, row := range rows {
		transfer, err := transferSessionFromFields(
			row.ID, row.ShareID, row.OwnerCapabilityID, row.RecipientCapabilityID,
			row.Route, row.RelayOnly, row.State, row.CreatedAt, row.UpdatedAt,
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
		RecipientCapabilityID: nullText(transfer.RecipientCapabilityID),
		Route:                 transfer.Route,
		RelayOnly:             transfer.RelayOnly,
		State:                 transfer.State,
		UpdatedAt:             timestamp(transfer.UpdatedAt),
		ExpiresAt:             timestamp(transfer.ExpiresAt),
		FileName:              fileName,
		FileContentType:       contentType,
		FileSize:              fileSize,
		FileSha256:            fileSHA256,
		DirectItemID:          nullText(transfer.DirectItemID),
		FallbackUploadID:      nullText(transfer.FallbackUploadID),
		ID:                    transfer.ID,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: update transfer session: %w", err)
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
		CreatedAt:    timestamp(request.CreatedAt),
		ExpiresAt:    timestamp(request.ExpiresAt),
		DecidedAt:    nullTimestamp(request.DecidedAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbpkg.ErrTransferJoinRequestConflict
		}
		return fmt.Errorf("postgresdb: create transfer join request: %w", err)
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
		if errors.Is(err, pgx.ErrNoRows) {
			return dbpkg.TransferJoinRequest{}, dbpkg.ErrTransferJoinRequestNotFound
		}
		return dbpkg.TransferJoinRequest{}, fmt.Errorf("postgresdb: get transfer join request by capability: %w", err)
	}
	return transferJoinRequestFromRow(row), nil
}

func (r transferRepository) ListPendingJoinRequests(ctx context.Context, transferID string, now time.Time) ([]dbpkg.TransferJoinRequest, error) {
	rows, err := r.store.queries.ListPendingTransferJoinRequests(ctx, ListPendingTransferJoinRequestsParams{
		TransferID: transferID,
		Now:        timestamp(now),
	})
	if err != nil {
		return nil, fmt.Errorf("postgresdb: list pending transfer join requests: %w", err)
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
		return 0, fmt.Errorf("postgresdb: count transfer join requests: %w", err)
	}
	return int(count), nil
}

func (r transferRepository) UpdateJoinRequest(ctx context.Context, request dbpkg.TransferJoinRequest, expectedStatus string) error {
	rows, err := r.store.queries.UpdateTransferJoinRequest(ctx, UpdateTransferJoinRequestParams{
		Status:         request.Status,
		DecidedAt:      nullTimestamp(request.DecidedAt),
		TransferID:     request.TransferID,
		ID:             request.ID,
		ExpectedStatus: expectedStatus,
	})
	if err != nil {
		return fmt.Errorf("postgresdb: update transfer join request: %w", err)
	}
	if rows == 0 {
		return dbpkg.ErrTransferJoinRequestConflict
	}
	return nil
}

func (r transferRepository) ExpirePendingJoinRequests(ctx context.Context, transferID string, now time.Time) error {
	if err := r.store.queries.ExpirePendingTransferJoinRequests(ctx, ExpirePendingTransferJoinRequestsParams{
		Now:        timestamp(now),
		TransferID: transferID,
	}); err != nil {
		return fmt.Errorf("postgresdb: expire transfer join requests: %w", err)
	}
	return nil
}

func (r transferRepository) CreateTicket(ctx context.Context, ticket dbpkg.TransferTicket) error {
	err := r.store.queries.CreateTransferTicket(ctx, CreateTransferTicketParams{
		TokenHash:       ticket.TokenHash[:],
		TransferID:      ticket.TransferID,
		CapabilityID:    ticket.CapabilityID,
		ShareID:         ticket.ShareID,
		ParentTokenHash: ticket.ParentTokenHash[:],
		Role:            ticket.Role,
		Kind:            ticket.Kind,
		Permission:      ticket.Permission,
		ExpiresAt:       timestamp(ticket.ExpiresAt),
	})
	if err != nil {
		if isUniqueViolation(err) {
			return dbpkg.ErrTransferSessionConflict
		}
		return fmt.Errorf("postgresdb: create transfer ticket: %w", err)
	}
	return nil
}

func (r transferRepository) ConsumeTicket(ctx context.Context, hash [32]byte, now time.Time) (dbpkg.TransferTicket, error) {
	row, err := r.store.queries.ConsumeTransferTicket(ctx, ConsumeTransferTicketParams{
		ConsumedAt: timestamp(now),
		TokenHash:  hash[:],
	})
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return dbpkg.TransferTicket{}, dbpkg.ErrTransferSessionNotFound
		}
		return dbpkg.TransferTicket{}, fmt.Errorf("postgresdb: consume transfer ticket: %w", err)
	}
	return transferTicketFromFields(row.TokenHash, row.TransferID, row.CapabilityID, row.ShareID,
		row.ParentTokenHash, row.Role, row.Kind, row.Permission, row.ExpiresAt, row.ConsumedAt)
}

func (r transferRepository) DeleteExpiredTickets(ctx context.Context, now time.Time) error {
	if err := r.store.queries.DeleteExpiredTransferTickets(ctx, timestamp(now)); err != nil {
		return fmt.Errorf("postgresdb: delete expired transfer tickets: %w", err)
	}
	return nil
}

func (s *Store) Transfers() dbpkg.TransferRepository {
	return transferRepository{store: s}
}

func transferSessionFromFields(
	id, shareID, ownerCapabilityID, recipientCapabilityID, route string,
	relayOnly bool, state string, createdAt, updatedAt, expiresAt pgtype.Timestamptz,
	fileName, contentType pgtype.Text, fileSize pgtype.Int8, fileSHA256 pgtype.Text,
	directItemID string,
	fallbackUploadID string,
) (dbpkg.TransferSession, error) {
	var file *sessions.FileMetadata
	if fileName.Valid || contentType.Valid || fileSize.Valid || fileSHA256.Valid {
		if !fileName.Valid || !contentType.Valid || !fileSize.Valid || !fileSHA256.Valid {
			return dbpkg.TransferSession{}, fmt.Errorf("postgresdb: transfer session %q has incomplete file metadata", id)
		}
		file = &sessions.FileMetadata{
			Name:        fileName.String,
			ContentType: contentType.String,
			Size:        fileSize.Int64,
			SHA256:      fileSHA256.String,
		}
		if err := file.Validate(); err != nil {
			return dbpkg.TransferSession{}, fmt.Errorf("postgresdb: invalid file metadata for transfer %q: %w", id, err)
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
		CreatedAt:             timeFromTimestamp(createdAt),
		UpdatedAt:             timeFromTimestamp(updatedAt),
		ExpiresAt:             timeFromTimestamp(expiresAt),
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
		CreatedAt:    timeFromTimestamp(row.CreatedAt),
		ExpiresAt:    timeFromTimestamp(row.ExpiresAt),
		DecidedAt:    timePtrFromTimestamp(row.DecidedAt),
	}
}

func transferJoinRequestNotFound(err error, action string) (dbpkg.TransferJoinRequest, error) {
	if errors.Is(err, pgx.ErrNoRows) {
		return dbpkg.TransferJoinRequest{}, dbpkg.ErrTransferJoinRequestNotFound
	}
	return dbpkg.TransferJoinRequest{}, fmt.Errorf("postgresdb: %s transfer join request: %w", action, err)
}

func transferTicketFromFields(tokenHash []byte, transferID, capabilityID, shareID string, parentTokenHash []byte, role, kind, permission string,
	expiresAt pgtype.Timestamptz, consumedAt pgtype.Timestamptz,
) (dbpkg.TransferTicket, error) {
	if len(tokenHash) != 32 {
		return dbpkg.TransferTicket{}, fmt.Errorf("postgresdb: invalid transfer ticket hash")
	}
	if len(parentTokenHash) != 32 {
		return dbpkg.TransferTicket{}, fmt.Errorf("postgresdb: invalid parent capability ticket hash")
	}
	var hash [32]byte
	var parentHash [32]byte
	copy(hash[:], tokenHash)
	copy(parentHash[:], parentTokenHash)
	return dbpkg.TransferTicket{
		TokenHash: hash, TransferID: transferID, CapabilityID: capabilityID,
		ShareID: shareID, ParentTokenHash: parentHash, Role: role, Kind: kind, Permission: permission,
		ExpiresAt: timeFromTimestamp(expiresAt), ConsumedAt: timePtrFromTimestamp(consumedAt),
	}, nil
}

func transferFileValues(file *sessions.FileMetadata) (pgtype.Text, pgtype.Text, pgtype.Int8, pgtype.Text) {
	if file == nil {
		return pgtype.Text{}, pgtype.Text{}, pgtype.Int8{}, pgtype.Text{}
	}
	return nullText(file.Name), nullText(file.ContentType),
		pgtype.Int8{Int64: file.Size, Valid: true}, nullText(file.SHA256)
}
