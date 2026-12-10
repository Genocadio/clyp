package transfers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/uploads"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

var (
	ErrReceiptMismatch     = errors.New("transfers: recipient receipt does not match the declared file")
	ErrTransferInactive    = errors.New("transfers: transfer is not eligible for direct completion")
	ErrJoinRequestNotFound = errors.New("transfers: recipient join request not found")
	ErrJoinRequestExpired  = errors.New("transfers: recipient join request expired")
	ErrJoinRequestConflict = errors.New("transfers: recipient join request state conflict")
	ErrJoinRequestCapacity = errors.New("transfers: recipient join request capacity reached")
	ErrTicketNotFound      = errors.New("transfers: signaling ticket not found")
	ErrTicketExpired       = errors.New("transfers: signaling ticket expired")
)

type Repository interface {
	dbpkg.Repository
	dbpkg.Transactioner
}

type DirectReservationTx interface {
	ReserveDirectInTx(context.Context, dbpkg.Repository, string, string, string, time.Time, time.Time) (downloads.Lease, bool, error)
}

type Limits struct {
	MaxFileSize      int64
	MaxShareSize     int64
	MaxFilesPerShare int
}

type Service struct {
	repo         Repository
	limits       Limits
	now          func() time.Time
	reservations DirectReservationTx
}

func NewService(repo Repository, limits Limits, now func() time.Time, reservations ...DirectReservationTx) *Service {
	if now == nil {
		now = time.Now
	}
	service := &Service{repo: repo, limits: limits, now: now}
	if len(reservations) > 0 {
		service.reservations = reservations[0]
	}
	return service
}

// CreateSession persists the durable transfer record after Hub construction.
func (s *Service) CreateSession(ctx context.Context, session Session) error {
	if !validSessionRecord(session) || session.OwnerCapabilityID == "" {
		return ErrTransferInactive
	}
	now := s.now().UTC()
	return s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		owner, err := tx.Capabilities().LockByID(ctx, session.OwnerCapabilityID)
		if err != nil {
			return err
		}
		if owner.ShareID != session.ShareID || owner.Kind != capabilities.KindManagement ||
			!owner.Has(capabilities.PermissionInvite) || !owner.Active(now) {
			return shares.ErrUnauthenticated
		}
		share, err := tx.Shares().LockByID(ctx, session.ShareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) {
			return shares.ErrContentUnavailable
		}
		return tx.Transfers().CreateSession(ctx, transferRecord(session))
	})
}

// CreateSessionWithSenderTicket stores a new session and its first signaling
// ticket in one transaction. A ticket row refers to the session row, and a
// failed ticket insert must not leave a pending session behind, so either both
// rows are written or neither is.
func (s *Service) CreateSessionWithSenderTicket(ctx context.Context, session Session, ticket SenderTicket) error {
	if !validSessionRecord(session) || session.OwnerCapabilityID == "" {
		return ErrTransferInactive
	}
	if ticket.CapabilityID == "" || ticket.ShareID != session.ShareID || !ticket.ExpiresAt.After(session.CreatedAt) {
		return ErrTransferInactive
	}
	now := s.now().UTC()
	return s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		owner, err := tx.Capabilities().LockByID(ctx, session.OwnerCapabilityID)
		if err != nil {
			return err
		}
		if owner.ShareID != session.ShareID || owner.Kind != capabilities.KindManagement ||
			!owner.Has(capabilities.PermissionInvite) || !owner.Active(now) {
			return shares.ErrUnauthenticated
		}
		share, err := tx.Shares().LockByID(ctx, session.ShareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) {
			return shares.ErrContentUnavailable
		}
		if err := tx.Transfers().CreateSession(ctx, transferRecord(session)); err != nil {
			return err
		}
		return tx.Transfers().CreateTicket(ctx, dbpkg.TransferTicket{
			TokenHash:       ticket.Hash,
			TransferID:      session.ID,
			CapabilityID:    ticket.CapabilityID,
			ShareID:         ticket.ShareID,
			ParentTokenHash: ticket.ParentTokenHash,
			Role:            "sender",
			Kind:            ticket.Kind,
			Permission:      ticket.Permission,
			ExpiresAt:       ticket.ExpiresAt,
		})
	})
}

// LoadSessions restores unexpired durable transfer state into the local Hub.
func (s *Service) LoadSessions(ctx context.Context) ([]Session, error) {
	records, err := s.repo.Transfers().ListUnexpiredSessions(ctx, s.now().UTC())
	if err != nil {
		return nil, err
	}
	result := make([]Session, 0, len(records))
	for _, record := range records {
		session := sessionFromRecord(record)
		if !validSessionRecord(session) {
			return nil, fmt.Errorf("transfers: invalid persisted session %q", session.ID)
		}
		result = append(result, session)
	}
	return result, nil
}

// SaveSession persists a lifecycle transition made by the in-memory signaling
// Hub.
func (s *Service) SaveSession(ctx context.Context, session Session) error {
	if !validSessionRecord(session) {
		return ErrTransferInactive
	}
	return s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		existing, err := tx.Transfers().LockSessionByID(ctx, session.ID)
		if err != nil {
			return err
		}
		if existing.ShareID != session.ShareID || existing.OwnerCapabilityID != session.OwnerCapabilityID ||
			existing.Route != string(session.Route) || existing.RelayOnly != session.RelayOnly ||
			existing.CreatedAt.UnixMilli() != session.CreatedAt.UnixMilli() ||
			existing.ExpiresAt.UnixMilli() != session.ExpiresAt.UnixMilli() ||
			!sameFileMetadata(existing.File, session.File) {
			return ErrTransferInactive
		}
		if session.UpdatedAt.Before(existing.UpdatedAt) {
			return ErrTransferInactive
		}
		if !canPersistTransition(SessionState(existing.State), session.State) {
			return ErrTransferInactive
		}
		if existing.RecipientCapabilityID != "" {
			if session.RecipientCapabilityID != "" && session.RecipientCapabilityID != existing.RecipientCapabilityID {
				return ErrTransferInactive
			}
			session.RecipientCapabilityID = existing.RecipientCapabilityID
		}
		if existing.DirectItemID != "" {
			if session.DirectItemID != "" && session.DirectItemID != existing.DirectItemID {
				return ErrTransferInactive
			}
			session.DirectItemID = existing.DirectItemID
		}
		if existing.FallbackUploadID != "" {
			if session.FallbackUploadID != "" && session.FallbackUploadID != existing.FallbackUploadID {
				return ErrTransferInactive
			}
			session.FallbackUploadID = existing.FallbackUploadID
		}
		return tx.Transfers().UpdateSession(ctx, transferRecord(session))
	})
}

// RequestRecipientJoin persists an idempotent, expiring approval request.
func (s *Service) RequestRecipientJoin(ctx context.Context, transferID string, capability capabilities.Capability) (JoinRequest, error) {
	now := s.now().UTC()
	var result JoinRequest
	err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		session, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		share, err := tx.Shares().GetByID(ctx, session.ShareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) || !sessionCanJoin(session, now) {
			return ErrTransferInactive
		}
		storedCapability, err := tx.Capabilities().LockByID(ctx, capability.ID)
		if err != nil {
			if errors.Is(err, capabilities.ErrNotFound) {
				return shares.ErrUnauthenticated
			}
			return err
		}
		if storedCapability.TokenHash != capability.TokenHash ||
			storedCapability.ShareID != session.ShareID ||
			storedCapability.Kind != capabilities.KindRecipient ||
			!storedCapability.Has(capabilities.PermissionDownload) ||
			!storedCapability.Active(now) {
			return shares.ErrUnauthenticated
		}
		if session.RecipientCapabilityID != "" && session.RecipientCapabilityID != storedCapability.ID {
			return shares.ErrUnauthenticated
		}
		existing, err := tx.Transfers().GetJoinRequestByCapability(ctx, transferID, storedCapability.ID)
		if err == nil {
			if existing.Status == string(JoinRequestPending) && !now.Before(existing.ExpiresAt) {
				existing.Status = string(JoinRequestExpired)
				existing.DecidedAt = timePointer(now)
				if err := tx.Transfers().UpdateJoinRequest(ctx, existing, string(JoinRequestPending)); err != nil {
					return err
				}
			}
			result = joinRequestFromRecord(existing)
			return nil
		}
		if !errors.Is(err, dbpkg.ErrTransferJoinRequestNotFound) {
			return err
		}
		count, err := tx.Transfers().CountJoinRequests(ctx, transferID)
		if err != nil {
			return err
		}
		if count >= 10 {
			return ErrJoinRequestCapacity
		}
		requestID, err := id.New("jnr")
		if err != nil {
			return err
		}
		expiresAt := now.Add(2 * time.Minute)
		if session.ExpiresAt.Before(expiresAt) {
			expiresAt = session.ExpiresAt
		}
		record := dbpkg.TransferJoinRequest{
			ID:           requestID,
			TransferID:   transferID,
			CapabilityID: storedCapability.ID,
			Status:       string(JoinRequestPending),
			CreatedAt:    now,
			ExpiresAt:    expiresAt,
		}
		if err := tx.Transfers().CreateJoinRequest(ctx, record); err != nil {
			return err
		}
		result = joinRequestFromRecord(record)
		return nil
	})
	if err != nil {
		if errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
			return JoinRequest{}, ErrTransferInactive
		}
		return JoinRequest{}, err
	}
	return result, nil
}

// ListPendingRecipientJoins returns requests visible to the transfer owner.
func (s *Service) ListPendingRecipientJoins(ctx context.Context, transferID, ownerCapabilityID string) ([]JoinRequest, error) {
	now := s.now().UTC()
	var result []JoinRequest
	err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		session, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		if session.OwnerCapabilityID != ownerCapabilityID || !sessionCanJoin(session, now) {
			return ErrTransferInactive
		}
		if _, err := activeOwner(ctx, tx, ownerCapabilityID, session.ShareID, now); err != nil {
			return err
		}
		share, err := tx.Shares().GetByID(ctx, session.ShareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) {
			return shares.ErrContentUnavailable
		}
		if err := tx.Transfers().ExpirePendingJoinRequests(ctx, transferID, now); err != nil {
			return err
		}
		requests, err := tx.Transfers().ListPendingJoinRequests(ctx, transferID, now)
		if err != nil {
			return err
		}
		result = make([]JoinRequest, 0, len(requests))
		for _, request := range requests {
			result = append(result, joinRequestFromRecord(request))
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
			return nil, ErrTransferInactive
		}
		return nil, err
	}
	return result, nil
}

// ApproveRecipientJoin atomically approves, binds, and reserves the delivery.
func (s *Service) ApproveRecipientJoin(ctx context.Context, transferID, requestID, ownerCapabilityID string) (JoinRequest, error) {
	if s.reservations == nil {
		return JoinRequest{}, errors.New("transfers: transactional reservation service is required")
	}
	now := s.now().UTC()
	var result JoinRequest
	var deferredErr error
	err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		session, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		if session.OwnerCapabilityID != ownerCapabilityID {
			return ErrTransferInactive
		}
		if _, err := activeOwner(ctx, tx, ownerCapabilityID, session.ShareID, now); err != nil {
			return err
		}
		share, err := tx.Shares().LockByID(ctx, session.ShareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) {
			return shares.ErrContentUnavailable
		}
		request, err := tx.Transfers().LockJoinRequest(ctx, transferID, requestID)
		if err != nil {
			return err
		}
		if request.Status == string(JoinRequestApproved) &&
			session.RecipientCapabilityID == request.CapabilityID {
			result = joinRequestFromRecord(request)
			return nil
		}
		if !sessionCanJoin(session, now) {
			return ErrTransferInactive
		}
		if request.Status == string(JoinRequestExpired) ||
			(request.Status == string(JoinRequestPending) && !now.Before(request.ExpiresAt)) {
			if request.Status == string(JoinRequestPending) {
				request.Status = string(JoinRequestExpired)
				request.DecidedAt = timePointer(now)
				if err := tx.Transfers().UpdateJoinRequest(ctx, request, string(JoinRequestPending)); err != nil {
					return err
				}
			}
			deferredErr = ErrJoinRequestExpired
			return nil
		}
		if request.Status != string(JoinRequestPending) {
			return ErrJoinRequestConflict
		}
		if session.RecipientCapabilityID != "" && session.RecipientCapabilityID != request.CapabilityID {
			return ErrJoinRequestConflict
		}
		recipient, err := tx.Capabilities().LockByID(ctx, request.CapabilityID)
		if err != nil {
			if errors.Is(err, capabilities.ErrNotFound) {
				return shares.ErrUnauthenticated
			}
			return err
		}
		if recipient.ShareID != session.ShareID ||
			recipient.Kind != capabilities.KindRecipient ||
			!recipient.Has(capabilities.PermissionDownload) || !recipient.Active(now) {
			return shares.ErrUnauthenticated
		}
		if _, _, err := s.reservations.ReserveDirectInTx(
			ctx, tx, session.ShareID, transferID, recipient.ID, session.ExpiresAt, now,
		); err != nil {
			return err
		}
		session.RecipientCapabilityID = recipient.ID
		session.UpdatedAt = now
		if err := tx.Transfers().UpdateSession(ctx, session); err != nil {
			return err
		}
		request.Status = string(JoinRequestApproved)
		request.DecidedAt = timePointer(now)
		if err := tx.Transfers().UpdateJoinRequest(ctx, request, string(JoinRequestPending)); err != nil {
			return err
		}
		result = joinRequestFromRecord(request)
		return nil
	})
	if err != nil {
		if errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
			return JoinRequest{}, ErrTransferInactive
		}
		if errors.Is(err, dbpkg.ErrTransferJoinRequestNotFound) {
			return JoinRequest{}, ErrJoinRequestNotFound
		}
		if errors.Is(err, dbpkg.ErrTransferJoinRequestConflict) || errors.Is(err, dbpkg.ErrTransferSessionConflict) {
			return JoinRequest{}, ErrJoinRequestConflict
		}
		return JoinRequest{}, err
	}
	if deferredErr != nil {
		return JoinRequest{}, deferredErr
	}
	return result, nil
}

// RejectRecipientJoin rejects a pending request and allows identical retries.
func (s *Service) RejectRecipientJoin(ctx context.Context, transferID, requestID, ownerCapabilityID string) (JoinRequest, error) {
	now := s.now().UTC()
	var result JoinRequest
	var deferredErr error
	err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		session, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		if session.OwnerCapabilityID != ownerCapabilityID || !sessionCanJoin(session, now) {
			return ErrTransferInactive
		}
		if _, err := activeOwner(ctx, tx, ownerCapabilityID, session.ShareID, now); err != nil {
			return err
		}
		request, err := tx.Transfers().LockJoinRequest(ctx, transferID, requestID)
		if err != nil {
			return err
		}
		if request.Status == string(JoinRequestRejected) {
			result = joinRequestFromRecord(request)
			return nil
		}
		if request.Status == string(JoinRequestExpired) ||
			(request.Status == string(JoinRequestPending) && !now.Before(request.ExpiresAt)) {
			if request.Status == string(JoinRequestPending) {
				request.Status = string(JoinRequestExpired)
				request.DecidedAt = timePointer(now)
				if err := tx.Transfers().UpdateJoinRequest(ctx, request, string(JoinRequestPending)); err != nil {
					return err
				}
			}
			deferredErr = ErrJoinRequestExpired
			return nil
		}
		if request.Status != string(JoinRequestPending) {
			return ErrJoinRequestConflict
		}
		request.Status = string(JoinRequestRejected)
		request.DecidedAt = timePointer(now)
		if err := tx.Transfers().UpdateJoinRequest(ctx, request, string(JoinRequestPending)); err != nil {
			return err
		}
		result = joinRequestFromRecord(request)
		return nil
	})
	if err != nil {
		if errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
			return JoinRequest{}, ErrTransferInactive
		}
		if errors.Is(err, dbpkg.ErrTransferJoinRequestNotFound) {
			return JoinRequest{}, ErrJoinRequestNotFound
		}
		if errors.Is(err, dbpkg.ErrTransferJoinRequestConflict) {
			return JoinRequest{}, ErrJoinRequestConflict
		}
		return JoinRequest{}, err
	}
	if deferredErr != nil {
		return JoinRequest{}, deferredErr
	}
	return result, nil
}

// PersistTicket stores a hashed one-use signaling ticket without plaintext.
func (s *Service) PersistTicket(ctx context.Context, transferID string, hash [32]byte, role, capabilityID, shareID string, tokenHash [32]byte, kind, permission string, expiresAt time.Time) error {
	now := s.now().UTC()
	return s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		session, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		if session.ShareID != shareID || !now.Before(expiresAt) || !now.Before(session.ExpiresAt) {
			return ErrTransferInactive
		}
		capability, err := tx.Capabilities().LockByID(ctx, capabilityID)
		if err != nil {
			return err
		}
		if capability.ShareID != session.ShareID || capability.TokenHash != tokenHash ||
			!capability.Active(now) {
			return shares.ErrUnauthenticated
		}
		return tx.Transfers().CreateTicket(ctx, dbpkg.TransferTicket{
			TokenHash: hash, TransferID: transferID, CapabilityID: capability.ID,
			ShareID: capability.ShareID, ParentTokenHash: tokenHash,
			Role: role, Kind: kind,
			Permission: permission, ExpiresAt: expiresAt,
		})
	})
}

// ConsumeTicket atomically consumes a hashed ticket and returns the persisted
// participant principal.
func (s *Service) ConsumeTicket(ctx context.Context, transferID string, hash [32]byte, now time.Time) (capabilityID, shareID, role, kind, permission string, tokenHash [32]byte, err error) {
	now = now.UTC()
	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		ticket, err := tx.Transfers().ConsumeTicket(ctx, hash, now)
		if err != nil {
			if errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
				return ErrTicketNotFound
			}
			return err
		}
		if ticket.TransferID != transferID || !now.Before(ticket.ExpiresAt) {
			return ErrTicketExpired
		}
		session, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		if session.ShareID != ticket.ShareID || !now.Before(session.ExpiresAt) ||
			session.State == string(StateCancelled) || session.State == string(StateCompleted) ||
			session.State == string(StateFallback) || session.State == string(StateFailed) ||
			session.State == string(StateExpired) {
			return ErrTransferInactive
		}
		capability, err := tx.Capabilities().LockByID(ctx, ticket.CapabilityID)
		if err != nil {
			return err
		}
		if capability.ShareID != ticket.ShareID || capability.TokenHash != ticket.ParentTokenHash ||
			!capability.Active(now) {
			return shares.ErrUnauthenticated
		}
		if ticket.Role == "recipient" &&
			(session.RecipientCapabilityID == "" || session.RecipientCapabilityID != capability.ID) {
			return ErrTransferInactive
		}
		if ticket.Role == "sender" && capability.ID != session.OwnerCapabilityID {
			return ErrTransferInactive
		}
		capabilityID = capability.ID
		shareID = capability.ShareID
		tokenHash = capability.TokenHash
		role = ticket.Role
		kind = ticket.Kind
		permission = ticket.Permission
		return nil
	})
	return
}

// CompleteDirect records the receiver's confirmation exactly once. The
// confirmation carries the sender-declared SHA-256; the server does not see or
// independently verify browser-to-browser file bytes.
func (s *Service) CompleteDirect(ctx context.Context, session Session, recipientCapabilityID, confirmedSHA256 string) (sessions.Item, sessions.Share, error) {
	if session.File == nil || (session.State != StateConnected && session.State != StateCompleted) ||
		session.RecipientCapabilityID == "" || session.RecipientCapabilityID != recipientCapabilityID {
		return sessions.Item{}, sessions.Share{}, ErrTransferInactive
	}
	if session.State == StateCompleted && session.DirectItemID == "" {
		return sessions.Item{}, sessions.Share{}, ErrTransferInactive
	}
	metadata := *session.File
	if err := metadata.Validate(); err != nil {
		return sessions.Item{}, sessions.Share{}, ErrTransferInactive
	}
	if !strings.EqualFold(strings.TrimSpace(confirmedSHA256), metadata.SHA256) {
		return sessions.Item{}, sessions.Share{}, ErrReceiptMismatch
	}
	if s.limits.MaxFileSize > 0 && metadata.Size > s.limits.MaxFileSize {
		return sessions.Item{}, sessions.Share{}, uploadservice.ErrFileTooLarge
	}

	now := s.now().UTC()
	item, err := sessions.NewDirectItem(session.ShareID, session.ID, metadata, now)
	if err != nil {
		return sessions.Item{}, sessions.Share{}, err
	}
	item.RecipientCapabilityID = recipientCapabilityID

	var resultItem sessions.Item
	var resultShare sessions.Share
	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		persisted, err := tx.Transfers().LockSessionByID(ctx, session.ID)
		if err != nil {
			return err
		}
		persistedSession := sessionFromRecord(persisted)
		if persisted.ShareID != session.ShareID ||
			persisted.RecipientCapabilityID != recipientCapabilityID ||
			(persistedSession.State != StateConnected && persistedSession.State != StateCompleted) ||
			persisted.File == nil || *persisted.File != metadata {
			return ErrTransferInactive
		}

		share, err := tx.Shares().LockByID(ctx, session.ShareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) {
			return shares.ErrContentUnavailable
		}

		reservation, err := tx.Downloads().GetByTransferID(ctx, session.ID)
		if err != nil {
			if errors.Is(err, downloads.ErrNotFound) {
				return ErrTransferInactive
			}
			return err
		}
		if reservation.ShareID != session.ShareID ||
			reservation.CapabilityID != recipientCapabilityID ||
			reservation.Route != downloads.RouteDirect ||
			(reservation.Status != downloads.StatusActive && reservation.Status != downloads.StatusCompleted) {
			return ErrTransferInactive
		}

		existing, err := tx.Items().GetByTransferID(ctx, session.ID)
		switch {
		case err == nil:
			if reservation.Status != downloads.StatusCompleted ||
				persistedSession.State != StateCompleted ||
				persisted.DirectItemID != existing.ID ||
				existing.ShareID != session.ShareID ||
				existing.Kind != sessions.ItemKindFile ||
				existing.Delivery != sessions.DeliveryDirect ||
				existing.TransferID != session.ID ||
				existing.Name != metadata.Name ||
				existing.ContentType != metadata.ContentType ||
				existing.Size != metadata.Size ||
				existing.SHA256 != metadata.SHA256 {
				return ErrTransferInactive
			}
			if persistedSession.DirectItemID != "" && existing.ID != persistedSession.DirectItemID {
				return ErrTransferInactive
			}
			resultItem = existing
			resultShare = share
			return nil
		case errors.Is(err, sessions.ErrItemNotFound):
			if persistedSession.State == StateCompleted || !reservation.Active(now) {
				return ErrTransferInactive
			}
		default:
			return err
		}

		usage, err := transferContentUsage(ctx, tx, share.ID)
		if err != nil {
			return err
		}
		if s.limits.MaxFilesPerShare > 0 && usage.files >= s.limits.MaxFilesPerShare {
			return uploadservice.ErrTooManyFiles
		}
		if s.limits.MaxShareSize > 0 && (usage.size > s.limits.MaxShareSize ||
			metadata.Size > s.limits.MaxShareSize-usage.size) {
			return uploadservice.ErrShareQuotaExceeded
		}

		expectedVersion := share.Version
		if err := share.RecordDownload(now); err != nil {
			if errors.Is(err, sessions.ErrDownloadLimit) {
				return downloads.ErrDownloadLimitReached
			}
			return err
		}
		if err := tx.Items().Create(ctx, item); err != nil {
			return err
		}
		if err := tx.Downloads().Complete(ctx, reservation.ID, now); err != nil {
			return err
		}
		persisted.State = string(StateCompleted)
		persisted.UpdatedAt = now
		persisted.DirectItemID = item.ID
		if err := tx.Transfers().UpdateSession(ctx, persisted); err != nil {
			return err
		}
		if err := tx.Shares().Update(ctx, share, expectedVersion); err != nil {
			return err
		}
		resultItem = item
		resultShare = share
		return nil
	})
	if err != nil {
		return sessions.Item{}, sessions.Share{}, err
	}
	return resultItem, resultShare, nil
}

type transferUsage struct {
	files int
	size  int64
}

func transferContentUsage(ctx context.Context, repo dbpkg.Repository, shareID string) (transferUsage, error) {
	var usage transferUsage
	stored, err := repo.Uploads().ListByShare(ctx, shareID)
	if err != nil {
		return transferUsage{}, err
	}
	for _, upload := range stored {
		if upload.Status == uploads.StatusAborted {
			continue
		}
		usage.files++
		usage.size += upload.Size
	}
	items, err := repo.Items().ListByShare(ctx, shareID)
	if err != nil {
		return transferUsage{}, err
	}
	for _, item := range items {
		if item.Kind != sessions.ItemKindText && item.Delivery != sessions.DeliveryDirect {
			continue
		}
		usage.files++
		usage.size += item.Size
	}
	if usage.size < 0 {
		return transferUsage{}, fmt.Errorf("transfers: invalid content usage")
	}
	return usage, nil
}

func activeOwner(ctx context.Context, repo dbpkg.Repository, capabilityID, shareID string, now time.Time) (capabilities.Capability, error) {
	owner, err := repo.Capabilities().LockByID(ctx, capabilityID)
	if err != nil {
		if errors.Is(err, capabilities.ErrNotFound) {
			return capabilities.Capability{}, shares.ErrUnauthenticated
		}
		return capabilities.Capability{}, err
	}
	if owner.ShareID != shareID || owner.Kind != capabilities.KindManagement ||
		!owner.Has(capabilities.PermissionInvite) || !owner.Active(now) {
		return capabilities.Capability{}, shares.ErrUnauthenticated
	}
	return owner, nil
}

func sessionCanJoin(session dbpkg.TransferSession, now time.Time) bool {
	if !now.Before(session.ExpiresAt) {
		return false
	}
	switch SessionState(session.State) {
	case StatePending, StateSignaling, StateConnected:
		return RouteMode(session.Route) == RouteDirect || RouteMode(session.Route) == RouteHybrid
	default:
		return false
	}
}

func canPersistTransition(current, next SessionState) bool {
	if current == next {
		return true
	}
	switch current {
	case StatePending:
		return next == StateSignaling || next == StateFallback || next == StateCancelled || next == StateFailed || next == StateExpired
	case StateSignaling:
		return next == StateConnected || next == StateFallback || next == StateCancelled || next == StateFailed || next == StateExpired
	case StateConnected:
		return next == StateFallback || next == StateCompleted || next == StateCancelled || next == StateFailed || next == StateExpired
	case StateFallback:
		return next == StateCompleted || next == StateCancelled || next == StateFailed || next == StateExpired
	default:
		return false
	}
}

func validSessionRecord(session Session) bool {
	if session.ID == "" || session.ShareID == "" || session.OwnerCapabilityID == "" ||
		(session.Route != RouteDirect && session.Route != RouteHybrid) ||
		session.CreatedAt.IsZero() || session.UpdatedAt.IsZero() ||
		!session.ExpiresAt.After(session.CreatedAt) {
		return false
	}
	switch session.State {
	case StatePending, StateSignaling, StateConnected, StateFallback, StateCompleted, StateCancelled, StateFailed, StateExpired:
	default:
		return false
	}
	return session.File == nil || session.File.Validate() == nil
}

func sameFileMetadata(a, b *sessions.FileMetadata) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return *a == *b
}

func transferRecord(session Session) dbpkg.TransferSession {
	return dbpkg.TransferSession{
		ID:                    session.ID,
		ShareID:               session.ShareID,
		OwnerCapabilityID:     session.OwnerCapabilityID,
		RecipientCapabilityID: session.RecipientCapabilityID,
		Route:                 string(session.Route),
		RelayOnly:             session.RelayOnly,
		State:                 string(session.State),
		CreatedAt:             session.CreatedAt,
		UpdatedAt:             session.UpdatedAt,
		ExpiresAt:             session.ExpiresAt,
		File:                  session.File,
		DirectItemID:          session.DirectItemID,
		FallbackUploadID:      session.FallbackUploadID,
	}
}

func sessionFromRecord(record dbpkg.TransferSession) Session {
	return Session{
		ID:                    record.ID,
		ShareID:               record.ShareID,
		OwnerCapabilityID:     record.OwnerCapabilityID,
		RecipientCapabilityID: record.RecipientCapabilityID,
		Route:                 RouteMode(record.Route),
		RelayOnly:             record.RelayOnly,
		State:                 SessionState(record.State),
		CreatedAt:             record.CreatedAt,
		UpdatedAt:             record.UpdatedAt,
		ExpiresAt:             record.ExpiresAt,
		File:                  record.File,
		DirectItemID:          record.DirectItemID,
		FallbackUploadID:      record.FallbackUploadID,
	}
}

func joinRequestFromRecord(record dbpkg.TransferJoinRequest) JoinRequest {
	return JoinRequest{
		ID:           record.ID,
		Status:       JoinRequestStatus(record.Status),
		CreatedAt:    record.CreatedAt,
		ExpiresAt:    record.ExpiresAt,
		CapabilityID: record.CapabilityID,
	}
}

func timePointer(value time.Time) *time.Time {
	return &value
}
