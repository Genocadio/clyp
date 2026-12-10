package handlers

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/signaling"
	"clyp.app/backend/internal/transfers"
	"clyp.app/backend/internal/turn"
	"clyp.app/backend/internal/uploads"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

type transferHub interface {
	CreateSession(string, capabilities.Capability, transfers.RouteMode, time.Time, ...sessions.FileMetadata) (transfers.Session, signaling.Ticket, error)
	CreateSessionWithOptions(string, capabilities.Capability, transfers.RouteMode, bool, time.Time, ...sessions.FileMetadata) (transfers.Session, signaling.Ticket, error)
	CreateSessionForClient(string, string, capabilities.Capability, transfers.RouteMode, bool, time.Time, ...sessions.FileMetadata) (transfers.Session, signaling.Ticket, error)
	IssueTicket(string, capabilities.Capability, signaling.Role) (signaling.Ticket, error)
	BindApprovedRecipient(string, string) error
	RemoveSession(string)
	ValidateParticipant(string, capabilities.Capability, signaling.Role) error
	Session(string) (transfers.Session, error)
	CancelSession(string, string, capabilities.Capability) error
	CompleteSession(string, string, string) error
	ServeSignal(http.ResponseWriter, *http.Request, string, func(context.Context, signaling.Principal) error)
}

type directTransferCompleter interface {
	CompleteDirect(context.Context, transfers.Session, string, string) (sessions.Item, sessions.Share, error)
}

type durableTransferService interface {
	CreateSession(context.Context, transfers.Session) error
	LoadSessions(context.Context) ([]transfers.Session, error)
	SaveSession(context.Context, transfers.Session) error
	RequestRecipientJoin(context.Context, string, capabilities.Capability) (transfers.JoinRequest, error)
	ListPendingRecipientJoins(context.Context, string, string) ([]transfers.JoinRequest, error)
	ApproveRecipientJoin(context.Context, string, string, string) (transfers.JoinRequest, error)
	RejectRecipientJoin(context.Context, string, string, string) (transfers.JoinRequest, error)
}

type directReservationService interface {
	ReserveDirect(context.Context, string, string, string, time.Time) (downloads.Lease, bool, error)
	ReleaseByTransfer(context.Context, string) error
	TransferToServer(context.Context, string) error
}

type fallbackUploadCreator interface {
	CreateFallback(context.Context, string, string, string, uploadservice.CreateInput) (uploads.Upload, error)
	Abort(context.Context, string) (uploads.Upload, error)
}

type turnCredentialIssuer interface {
	IssueWithPolicy(string, time.Time, bool) ([]turn.ICEServer, error)
	SupportsRelayOnly() bool
}

type transferCapabilityValidator interface {
	ValidateCapabilityHash(context.Context, string, string, [32]byte, capabilities.Kind, capabilities.Permission) error
}

// TransferHandlers assembles the HTTP endpoints for short-lived signaling
// sessions and their durable metadata.
type TransferHandlers struct {
	hub          transferHub
	validator    transferCapabilityValidator
	completer    directTransferCompleter
	durable      durableTransferService
	reservations directReservationService
	fallback     fallbackUploadCreator
	turnIssuer   turnCredentialIssuer
	now          func() time.Time
}

// NewTransferHandlers constructs transfer handlers.
func NewTransferHandlers(hub transferHub, validator transferCapabilityValidator, completer directTransferCompleter, issuer turnCredentialIssuer, reservations directReservationService, fallbackCreators ...fallbackUploadCreator) *TransferHandlers {
	durable, _ := completer.(durableTransferService)
	var fallback fallbackUploadCreator
	if len(fallbackCreators) > 0 {
		fallback = fallbackCreators[0]
	}
	return &TransferHandlers{
		hub:          hub,
		validator:    validator,
		completer:    completer,
		durable:      durable,
		reservations: reservations,
		fallback:     fallback,
		turnIssuer:   issuer,
		now:          time.Now,
	}
}

type createTransferRequest struct {
	Route     transfers.RouteMode   `json:"route"`
	File      sessions.FileMetadata `json:"file"`
	RelayOnly bool                  `json:"relay_only,omitempty"`
}

type transferResponse struct {
	ID        string                 `json:"id"`
	ShareID   string                 `json:"share_id"`
	Route     transfers.RouteMode    `json:"route"`
	RelayOnly bool                   `json:"relay_only"`
	State     transfers.SessionState `json:"state"`
	ExpiresAt time.Time              `json:"expires_at"`
}

type createTransferResponse struct {
	Transfer     transferResponse `json:"transfer"`
	SenderTicket signaling.Ticket `json:"sender_ticket"`
}

type transferTicketResponse struct {
	Ticket signaling.Ticket `json:"ticket"`
}

type joinRequestEnvelope struct {
	Request transfers.JoinRequest `json:"request"`
}

type joinRequestsResponse struct {
	Requests []transfers.JoinRequest `json:"requests"`
}

type completeTransferRequest struct {
	SHA256 string `json:"sha256"`
}

type completeTransferResponse struct {
	Transfer transferResponse `json:"transfer"`
	Item     itemResponse     `json:"item"`
	Share    shareResponse    `json:"share"`
}

type iceServersResponse struct {
	ICEServers         []turn.ICEServer `json:"ice_servers"`
	ICETransportPolicy string           `json:"ice_transport_policy"`
}

// Create creates a short-lived signaling session for an active share.
func (h *TransferHandlers) Create(w http.ResponseWriter, r *http.Request) {
	if h.durable == nil {
		writeError(w, http.StatusServiceUnavailable, "transfer_storage_unavailable", "transfer persistence is unavailable")
		return
	}
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	if !activeTransferShare(management.Share, h.now()) {
		writeError(w, http.StatusGone, "content_unavailable", "share is not active")
		return
	}
	var request createTransferRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	if request.File.ContentType == "" {
		request.File.ContentType = "application/octet-stream"
	}
	if err := request.File.Validate(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_file", "file metadata is invalid")
		return
	}
	if request.RelayOnly && (h.turnIssuer == nil || !h.turnIssuer.SupportsRelayOnly()) {
		writeError(w, http.StatusServiceUnavailable, "turn_unavailable", "relay-only transfers are not configured")
		return
	}

	session, ticket, err := h.hub.CreateSessionForClient(
		middleware.ClientIPFromContext(r.Context()),
		management.Share.ID,
		management.Capability,
		request.Route,
		request.RelayOnly,
		*management.Share.ExpiresAt,
		request.File,
	)
	if err != nil {
		if errors.Is(err, signaling.ErrPersistence) {
			slog.ErrorContext(r.Context(), "persist new transfer session", "error", err)
		}
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, createTransferResponse{
		Transfer:     transferResponseFrom(session),
		SenderTicket: ticket,
	})
}

// ICECredentials returns configured ICE servers with transfer-limited TURN
// credentials to either authenticated participant.
func (h *TransferHandlers) ICECredentials(w http.ResponseWriter, r *http.Request) {
	if h.turnIssuer == nil {
		writeError(w, http.StatusServiceUnavailable, "turn_unavailable", "ICE server credentials are not configured")
		return
	}
	var share sessions.Share
	var capability capabilities.Capability
	var role signaling.Role
	if management, ok := middleware.ManagementFromContext(r.Context()); ok {
		share = management.Share
		capability = management.Capability
		role = signaling.RoleSender
	} else if recipient, ok := middleware.RecipientFromContext(r.Context()); ok {
		share = recipient.Share
		capability = recipient.Capability
		role = signaling.RoleRecipient
	} else {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing transfer participant context")
		return
	}
	if !activeTransferShare(share, h.now()) {
		writeError(w, http.StatusGone, "content_unavailable", "share is not active")
		return
	}
	if chi.URLParam(r, "id") != share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	if err := h.hub.ValidateParticipant(session.ID, capability, role); err != nil {
		writeTransferError(w, err)
		return
	}
	switch session.State {
	case transfers.StatePending, transfers.StateSignaling, transfers.StateConnected:
	default:
		writeTransferError(w, signaling.ErrSessionNotActive)
		return
	}
	servers, err := h.turnIssuer.IssueWithPolicy(session.ID, session.ExpiresAt, session.RelayOnly)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	policy := "all"
	if session.RelayOnly {
		policy = "relay"
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, iceServersResponse{ICEServers: servers, ICETransportPolicy: policy})
}

// SenderTicket issues a fresh one-time signaling ticket to the transfer owner.
func (h *TransferHandlers) SenderTicket(w http.ResponseWriter, r *http.Request) {
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	if !activeTransferShare(management.Share, h.now()) {
		writeError(w, http.StatusGone, "content_unavailable", "share is not active")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != management.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	ticket, err := h.hub.IssueTicket(session.ID, management.Capability, signaling.RoleSender)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, transferTicketResponse{Ticket: ticket})
}

// RequestRecipientJoin opens an approval request without binding the recipient
// or reserving download capacity.
func (h *TransferHandlers) RequestRecipientJoin(w http.ResponseWriter, r *http.Request) {
	if h.durable == nil {
		writeError(w, http.StatusServiceUnavailable, "transfer_storage_unavailable", "transfer persistence is unavailable")
		return
	}
	recipient, ok := middleware.RecipientFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
		return
	}
	if chi.URLParam(r, "id") != recipient.Share.ID || !activeTransferShare(recipient.Share, h.now()) {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != recipient.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	switch session.State {
	case transfers.StatePending, transfers.StateSignaling, transfers.StateConnected:
	default:
		writeTransferError(w, signaling.ErrSessionNotActive)
		return
	}
	request, err := h.durable.RequestRecipientJoin(r.Context(), session.ID, recipient.Capability)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	status := http.StatusAccepted
	if request.Status != transfers.JoinRequestPending {
		status = http.StatusOK
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, joinRequestEnvelope{Request: request})
}

// ListRecipientJoinRequests returns pending requests to the authenticated
// sender, including when the sender was offline when they were created.
func (h *TransferHandlers) ListRecipientJoinRequests(w http.ResponseWriter, r *http.Request) {
	if h.durable == nil {
		writeError(w, http.StatusServiceUnavailable, "transfer_storage_unavailable", "transfer persistence is unavailable")
		return
	}
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	if chi.URLParam(r, "id") != management.Share.ID || !activeTransferShare(management.Share, h.now()) {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != management.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	requests, err := h.durable.ListPendingRecipientJoins(r.Context(), session.ID, management.Capability.ID)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, joinRequestsResponse{Requests: requests})
}

// ApproveRecipientJoin atomically reserves capacity and commits recipient
// binding before synchronizing the local signaling room.
func (h *TransferHandlers) ApproveRecipientJoin(w http.ResponseWriter, r *http.Request) {
	if h.durable == nil {
		writeError(w, http.StatusServiceUnavailable, "transfer_storage_unavailable", "transfer persistence is unavailable")
		return
	}
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	if chi.URLParam(r, "id") != management.Share.ID || !activeTransferShare(management.Share, h.now()) {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != management.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	approved, err := h.durable.ApproveRecipientJoin(r.Context(), session.ID, chi.URLParam(r, "requestID"), management.Capability.ID)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if err := h.hub.BindApprovedRecipient(session.ID, approved.CapabilityID); err != nil {
		slog.ErrorContext(r.Context(), "sync approved transfer recipient", "transfer_id", session.ID, "error", err)
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, joinRequestEnvelope{Request: approved})
}

// RejectRecipientJoin rejects a pending recipient request.
func (h *TransferHandlers) RejectRecipientJoin(w http.ResponseWriter, r *http.Request) {
	if h.durable == nil {
		writeError(w, http.StatusServiceUnavailable, "transfer_storage_unavailable", "transfer persistence is unavailable")
		return
	}
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	if chi.URLParam(r, "id") != management.Share.ID || !activeTransferShare(management.Share, h.now()) {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != management.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	request, err := h.durable.RejectRecipientJoin(r.Context(), session.ID, chi.URLParam(r, "requestID"), management.Capability.ID)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, joinRequestEnvelope{Request: request})
}

// RecipientTicket issues a one-time signaling ticket only after sender approval.
func (h *TransferHandlers) RecipientTicket(w http.ResponseWriter, r *http.Request) {
	recipient, ok := middleware.RecipientFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
		return
	}
	if chi.URLParam(r, "id") != recipient.Share.ID || !activeTransferShare(recipient.Share, h.now()) {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	session, err := h.hub.Session(chi.URLParam(r, "transferID"))
	if err != nil || session.ShareID != recipient.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	switch session.State {
	case transfers.StatePending, transfers.StateSignaling, transfers.StateConnected:
	default:
		writeTransferError(w, signaling.ErrSessionNotActive)
		return
	}
	ticket, err := h.hub.IssueTicket(session.ID, recipient.Capability, signaling.RoleRecipient)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, transferTicketResponse{Ticket: ticket})
}

// Cancel cancels a signaling session created by the authenticated share owner.
func (h *TransferHandlers) Cancel(w http.ResponseWriter, r *http.Request) {
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	transferID := chi.URLParam(r, "transferID")
	session, sessionErr := h.hub.Session(transferID)
	if err := h.hub.CancelSession(
		transferID,
		management.Share.ID,
		management.Capability,
	); err != nil {
		writeTransferError(w, err)
		return
	}
	if sessionErr == nil && session.FallbackUploadID != "" && h.fallback != nil {
		if _, err := h.fallback.Abort(r.Context(), session.FallbackUploadID); err != nil {
			slog.ErrorContext(r.Context(), "abort fallback upload after transfer cancellation",
				"transfer_id", transferID,
				"fallback_upload_id", session.FallbackUploadID,
				"error", err,
			)
		}
	}
	if h.reservations != nil {
		if err := h.reservations.ReleaseByTransfer(r.Context(), chi.URLParam(r, "transferID")); err != nil {
			slog.ErrorContext(r.Context(), "release transfer reservation after cancellation",
				"transfer_id", chi.URLParam(r, "transferID"),
				"error", err,
			)
			writeError(w, http.StatusInternalServerError, "internal_error", "transfer was cancelled but its reservation could not be released")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

// StartFallback creates or returns the resumable upload correlated with a
// hybrid transfer after the sender has declared fallback.
func (h *TransferHandlers) StartFallback(w http.ResponseWriter, r *http.Request) {
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	if h.fallback == nil {
		writeError(w, http.StatusServiceUnavailable, "fallback_unavailable", "fallback upload service is unavailable")
		return
	}
	if chi.URLParam(r, "id") != management.Share.ID || !activeTransferShare(management.Share, h.now()) {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	var request createUploadRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	if request.Size == nil {
		writeError(w, http.StatusBadRequest, "invalid_size", "size is required")
		return
	}
	upload, err := h.fallback.CreateFallback(
		r.Context(),
		management.Share.ID,
		chi.URLParam(r, "transferID"),
		management.Capability.ID,
		uploadservice.CreateInput{Name: request.Name, Size: *request.Size, ContentType: request.ContentType},
	)
	if err != nil {
		writeUploadError(w, err)
		return
	}
	w.Header().Set("Location", "/v1/uploads/"+upload.ID)
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, createUploadResponse{
		Upload:   newUploadResponse(upload),
		Location: "/v1/uploads/" + upload.ID,
	})
}

// Complete records a recipient-confirmed direct transfer in the share.
func (h *TransferHandlers) Complete(w http.ResponseWriter, r *http.Request) {
	if h.completer == nil {
		writeError(w, http.StatusNotImplemented, "not_implemented", "direct transfer completion is unavailable")
		return
	}
	recipient, ok := middleware.RecipientFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
		return
	}
	var request completeTransferRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
		return
	}
	transferID := chi.URLParam(r, "transferID")
	session, err := h.hub.Session(transferID)
	if err != nil || chi.URLParam(r, "id") != recipient.Share.ID || session.ShareID != recipient.Share.ID {
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
		return
	}
	item, share, err := h.completer.CompleteDirect(r.Context(), session, recipient.Capability.ID, request.SHA256)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	if err := h.hub.CompleteSession(transferID, recipient.Capability.ID, item.ID); err != nil {
		writeTransferError(w, err)
		return
	}
	session, err = h.hub.Session(transferID)
	if err != nil {
		writeTransferError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, completeTransferResponse{
		Transfer: transferResponseFrom(session),
		Item:     newItemResponse(item),
		Share:    newShareResponse(share),
	})
}

// Signal serves the authenticated WebSocket signaling endpoint. Authentication
// starts with a one-use ticket in the first WebSocket message, never in the URL.
func (h *TransferHandlers) Signal(w http.ResponseWriter, r *http.Request) {
	transferID := chi.URLParam(r, "transferID")
	h.hub.ServeSignal(w, r, transferID, func(ctx context.Context, principal signaling.Principal) error {
		err := h.validator.ValidateCapabilityHash(
			ctx,
			principal.CapabilityID,
			principal.ShareID,
			principal.TokenHash,
			principal.Kind,
			principal.Permission,
		)
		if err == nil {
			return nil
		}
		if errors.Is(err, shares.ErrUnauthenticated) || errors.Is(err, shares.ErrContentUnavailable) {
			return signaling.ErrUnauthenticated
		}
		slog.Default().ErrorContext(ctx, "validate signaling participant", "error", err)
		return signaling.ErrValidationUnavailable
	})
	if h.reservations == nil {
		return
	}
	session, err := h.hub.Session(transferID)
	if err != nil {
		if !errors.Is(err, signaling.ErrNotFound) {
			slog.ErrorContext(r.Context(), "load transfer after signaling", "transfer_id", transferID, "error", err)
		}
		return
	}
	switch session.State {
	case transfers.StateCancelled:
		if err := h.reservations.ReleaseByTransfer(r.Context(), transferID); err != nil {
			slog.ErrorContext(r.Context(), "release transfer reservation after signaling cancellation",
				"transfer_id", transferID,
				"error", err,
			)
		}
	}
}

func activeTransferShare(share sessions.Share, now time.Time) bool {
	return share.Status == sessions.StatusActive && share.ExpiresAt != nil && now.Before(*share.ExpiresAt)
}

func transferResponseFrom(session transfers.Session) transferResponse {
	return transferResponse{
		ID:        session.ID,
		ShareID:   session.ShareID,
		Route:     session.Route,
		RelayOnly: session.RelayOnly,
		State:     session.State,
		ExpiresAt: session.ExpiresAt,
	}
}

func writeTransferError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, signaling.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "transfer not found")
	case errors.Is(err, signaling.ErrUnauthenticated), errors.Is(err, signaling.ErrNotTransferOwner):
		writeError(w, http.StatusForbidden, "forbidden", "transfer is not available to this capability")
	case errors.Is(err, signaling.ErrCapacity):
		writeError(w, http.StatusTooManyRequests, "capacity_exceeded", "too many active transfers")
	case errors.Is(err, signaling.ErrSessionNotActive):
		writeError(w, http.StatusGone, "transfer_unavailable", "transfer is no longer active")
	case errors.Is(err, signaling.ErrApprovalRequired):
		writeError(w, http.StatusForbidden, "approval_required", "sender approval is required before joining this transfer")
	case errors.Is(err, signaling.ErrValidationUnavailable):
		writeError(w, http.StatusServiceUnavailable, "validation_unavailable", "participant validation is unavailable")
	case errors.Is(err, signaling.ErrPersistence):
		writeError(w, http.StatusServiceUnavailable, "transfer_storage_unavailable", "transfer state could not be saved")
	case errors.Is(err, shares.ErrUnauthenticated):
		writeError(w, http.StatusForbidden, "forbidden", "transfer is not available to this capability")
	case errors.Is(err, transfers.ErrJoinRequestNotFound):
		writeError(w, http.StatusNotFound, "join_request_not_found", "recipient join request not found")
	case errors.Is(err, transfers.ErrJoinRequestExpired):
		writeError(w, http.StatusGone, "join_request_expired", "recipient join request has expired")
	case errors.Is(err, transfers.ErrJoinRequestConflict):
		writeError(w, http.StatusConflict, "join_request_conflict", "recipient join request is no longer pending")
	case errors.Is(err, transfers.ErrJoinRequestCapacity):
		writeError(w, http.StatusTooManyRequests, "join_request_limit", "this transfer has reached its join request limit")
	case errors.Is(err, shares.ErrContentUnavailable):
		writeError(w, http.StatusGone, "content_unavailable", "share is not active")
	case errors.Is(err, sessions.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "share not found")
	case errors.Is(err, sessions.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "share was updated concurrently; retry the request")
	case errors.Is(err, transfers.ErrTransferInactive):
		writeError(w, http.StatusConflict, "transfer_unavailable", "transfer is not eligible for completion")
	case errors.Is(err, transfers.ErrReceiptMismatch):
		writeError(w, http.StatusUnprocessableEntity, "receipt_mismatch", "recipient receipt does not match the declared file")
	case errors.Is(err, downloads.ErrDownloadLimitReached):
		writeError(w, http.StatusForbidden, "download_limit_reached", "this share has reached its download limit")
	case errors.Is(err, downloads.ErrTooManyConcurrent):
		writeError(w, http.StatusTooManyRequests, "too_many_concurrent_downloads", "this share has reached its concurrent download limit")
	case errors.Is(err, downloads.ErrConflict):
		writeError(w, http.StatusConflict, "reservation_conflict", "this transfer already has a different delivery reservation")
	case errors.Is(err, uploadservice.ErrFileTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", "file exceeds the maximum size")
	case errors.Is(err, uploadservice.ErrShareQuotaExceeded):
		writeError(w, http.StatusRequestEntityTooLarge, "share_quota_exceeded", "share size limit would be exceeded")
	case errors.Is(err, uploadservice.ErrTooManyFiles):
		writeError(w, http.StatusConflict, "file_limit_reached", "share has reached its file limit")
	case errors.Is(err, turn.ErrUnavailable):
		writeError(w, http.StatusServiceUnavailable, "turn_unavailable", "ICE server credentials are not configured")
	case errors.Is(err, turn.ErrInvalidTransfer):
		writeError(w, http.StatusGone, "transfer_unavailable", "transfer is no longer active")
	case errors.Is(err, transfers.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_state", "transfer does not allow this action")
	case errors.Is(err, transfers.ErrInvalidSession), errors.Is(err, signaling.ErrInvalidRole):
		writeError(w, http.StatusBadRequest, "invalid_request", "transfer request is invalid")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not process transfer request")
	}
}
