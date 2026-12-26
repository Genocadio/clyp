package handlers

import (
	"clyp.app/backend/internal/damm"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/rooms"
	"clyp.app/backend/internal/turn"
)

type roomHub interface {
	Create(context.Context) (rooms.Created, error)
	ActivateWithMode(string, string, string) (rooms.Room, error)
	RequestSessionUpgrade(string, string) (rooms.Room, bool, error)
	DecideSessionUpgrade(string, string, bool) (rooms.Room, bool, error)
	SetPINHash(string, string, string) error
	Close(string, string) error
	Leave(string, string) error
	RemoveParticipant(string, string, string) error
	BindCodeToLink(string, string) (string, error)
	CancelLinkBinding(string, string) error
	ReleaseReservation(string, string) error
	RequestJoinWithName(string, string, string) (rooms.JoinRequest, string, string, error)
	RequestRejoin(string, string) (rooms.JoinRequest, string, error)
	GetJoinStatus(string, string) (rooms.JoinRequest, error)
	ListPending(string, string) ([]rooms.JoinRequest, error)
	DecideJoin(string, string, string, bool) (rooms.JoinRequest, error)
	ListParticipants(string, string) ([]rooms.ParticipantInfo, error)
	GetRoom(string, string) (rooms.Room, error)
	IssueTicket(string, string) (rooms.Ticket, error)
	ServeSignal(http.ResponseWriter, *http.Request, string)
	ServeJoinEvents(http.ResponseWriter, *http.Request, string)
	ServePendingEvents(http.ResponseWriter, *http.Request, string)
	ServeRelayUpload(http.ResponseWriter, *http.Request, string, string, string)
	ServeRelayDownload(http.ResponseWriter, *http.Request, string, string, string)
	ServeRelayStatus(http.ResponseWriter, *http.Request, string, string, string)
}

type roomLinkCodeIssuer interface {
	IssueCodeWithPlaintext(context.Context, string, string) (accessservice.IssueResult, error)
}

type roomICEIssuer interface {
	IssueWithPolicy(string, time.Time, bool) ([]turn.ICEServer, error)
	Configured() bool
}

type RoomHandlers struct {
	hub        roomHub
	turnIssuer roomICEIssuer
	codeIssuer roomLinkCodeIssuer
}

func NewRoomHandlers(hub roomHub, issuer roomICEIssuer, codeIssuer roomLinkCodeIssuer) *RoomHandlers {
	return &RoomHandlers{hub: hub, turnIssuer: issuer, codeIssuer: codeIssuer}
}

type roomJoinRequest struct {
	Code          string `json:"code"`
	PIN           string `json:"pin"`
	RequesterName string `json:"requester_name"`
}

type roomPINRequest struct {
	PIN *string `json:"pin"`
}

func (h *RoomHandlers) Create(w http.ResponseWriter, r *http.Request) {
	created, err := h.hub.Create(r.Context())
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, created)
}

type roomActivateRequest struct {
	Mode string `json:"mode"`
}

func (h *RoomHandlers) Activate(w http.ResponseWriter, r *http.Request) {
	var request roomActivateRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		return
	}
	room, err := h.hub.ActivateWithMode(chi.URLParam(r, "roomID"), bearerToken(r), request.Mode)
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Room rooms.Room `json:"room"`
	}{room})
}

type roomUpgradeRequest struct {
	Action string `json:"action"`
}

func (h *RoomHandlers) Upgrade(w http.ResponseWriter, r *http.Request) {
	var request roomUpgradeRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		return
	}
	roomID := chi.URLParam(r, "roomID")
	token := bearerToken(r)
	var (
		room     rooms.Room
		upgraded bool
		err      error
	)
	switch request.Action {
	case "", "request":
		room, upgraded, err = h.hub.RequestSessionUpgrade(roomID, token)
	case "approve":
		room, upgraded, err = h.hub.DecideSessionUpgrade(roomID, token, true)
	case "reject":
		room, upgraded, err = h.hub.DecideSessionUpgrade(roomID, token, false)
	default:
		writeError(w, http.StatusBadRequest, "invalid_request", "upgrade action must be request, approve, or reject")
		return
	}
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Room     rooms.Room `json:"room"`
		Upgraded bool       `json:"upgraded"`
	}{room, upgraded})
}

func (h *RoomHandlers) SetPIN(w http.ResponseWriter, r *http.Request) {
	var request roomPINRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil || request.PIN == nil {
		writeError(w, http.StatusBadRequest, "invalid_request", "PIN must be provided as 4 to 8 digits, or an empty string to disable it")
		return
	}
	pinHash := ""
	if *request.PIN != "" {
		if !validRoomPIN(*request.PIN) {
			writeError(w, http.StatusBadRequest, "invalid_pin", "PIN must contain 4 to 8 digits")
			return
		}
		var err error
		pinHash, err = access.HashPIN(*request.PIN, access.DefaultPINParams())
		if err != nil {
			writeError(w, http.StatusInternalServerError, "internal_error", "could not protect the room PIN")
			return
		}
	}
	if err := h.hub.SetPINHash(chi.URLParam(r, "roomID"), bearerToken(r), pinHash); err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
}

func validRoomPIN(pin string) bool {
	if len(pin) < 4 || len(pin) > 8 {
		return false
	}
	for _, digit := range pin {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}

func (h *RoomHandlers) ReleaseReservation(w http.ResponseWriter, r *http.Request) {
	if err := h.hub.ReleaseReservation(chi.URLParam(r, "roomID"), bearerToken(r)); err != nil {
		writeRoomError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *RoomHandlers) Close(w http.ResponseWriter, r *http.Request) {
	if err := h.hub.Close(chi.URLParam(r, "roomID"), bearerToken(r)); err != nil {
		writeRoomError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *RoomHandlers) Leave(w http.ResponseWriter, r *http.Request) {
	if err := h.hub.Leave(chi.URLParam(r, "roomID"), bearerToken(r)); err != nil {
		writeRoomError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *RoomHandlers) RemoveParticipant(w http.ResponseWriter, r *http.Request) {
	if err := h.hub.RemoveParticipant(
		chi.URLParam(r, "roomID"),
		bearerToken(r),
		chi.URLParam(r, "participantID"),
	); err != nil {
		writeRoomError(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type bindRoomLinkRequest struct {
	ParticipantToken string `json:"participant_token"`
}

func (h *RoomHandlers) BindLink(w http.ResponseWriter, r *http.Request) {
	if h.codeIssuer == nil {
		writeError(w, http.StatusServiceUnavailable, "code_unavailable", "link codes are unavailable")
		return
	}
	management, ok := middleware.ManagementFromContext(r.Context())
	if !ok {
		writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
		return
	}
	var request bindRoomLinkRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil || request.ParticipantToken == "" {
		writeError(w, http.StatusBadRequest, "invalid_request", "room participant token is required")
		return
	}
	roomID := chi.URLParam(r, "roomID")
	code, err := h.hub.BindCodeToLink(roomID, request.ParticipantToken)
	if err != nil {
		writeRoomError(w, err)
		return
	}
	issued, err := h.codeIssuer.IssueCodeWithPlaintext(r.Context(), management.Share.ID, code)
	if err != nil {
		if rollbackErr := h.hub.CancelLinkBinding(roomID, request.ParticipantToken); rollbackErr != nil {
			slog.Error("release failed room code binding", "room_id", roomID, "error", rollbackErr)
		}
		writeRoomError(w, err)
		return
	}
	if err := h.hub.ReleaseReservation(roomID, request.ParticipantToken); err != nil {
		slog.Error("release room reservation after link binding", "room_id", roomID, "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not finish assigning the link code")
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, struct {
		ShareID   string    `json:"share_id"`
		Code      string    `json:"code"`
		ExpiresAt time.Time `json:"expires_at"`
	}{issued.Code.ShareID, issued.Plaintext, issued.Code.ExpiresAt})
}

func (h *RoomHandlers) RequestJoin(w http.ResponseWriter, r *http.Request) {
	var request roomJoinRequest
	if err := decodeOptionalJSON(w, r, &request); err != nil {
		return
	}
	if !validRoomCode(request.Code) {
		writeError(w, http.StatusBadRequest, "invalid_room_code", "room code must contain six digits")
		return
	}
	join, statusToken, participantToken, err := h.hub.RequestJoinWithName(request.Code, request.PIN, request.RequesterName)
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, struct {
		Request          rooms.JoinRequest `json:"request"`
		StatusToken      string            `json:"status_token"`
		ParticipantToken string            `json:"participant_token"`
	}{join, statusToken, participantToken})
}

func validRoomCode(code string) bool {
	return len(code) == rooms.RoomCodeLength && damm.Valid(code)
}

func (h *RoomHandlers) RequestRejoin(w http.ResponseWriter, r *http.Request) {
	join, statusToken, err := h.hub.RequestRejoin(chi.URLParam(r, "roomID"), bearerToken(r))
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusAccepted, struct {
		Request     rooms.JoinRequest `json:"request"`
		StatusToken string            `json:"status_token"`
	}{join, statusToken})
}

func (h *RoomHandlers) JoinStatus(w http.ResponseWriter, r *http.Request) {
	request, err := h.hub.GetJoinStatus(chi.URLParam(r, "requestID"), bearerToken(r))
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Request rooms.JoinRequest `json:"request"`
	}{request})
}

func (h *RoomHandlers) ListPending(w http.ResponseWriter, r *http.Request) {
	requests, err := h.hub.ListPending(chi.URLParam(r, "roomID"), bearerToken(r))
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Requests []rooms.JoinRequest `json:"requests"`
	}{requests})
}

func (h *RoomHandlers) DecideJoin(approve bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		request, err := h.hub.DecideJoin(
			chi.URLParam(r, "roomID"),
			chi.URLParam(r, "requestID"),
			bearerToken(r),
			approve,
		)
		if err != nil {
			writeRoomError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, struct {
			Request rooms.JoinRequest `json:"request"`
		}{request})
	}
}

func (h *RoomHandlers) Participants(w http.ResponseWriter, r *http.Request) {
	participants, err := h.hub.ListParticipants(chi.URLParam(r, "roomID"), bearerToken(r))
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		Participants []rooms.ParticipantInfo `json:"participants"`
	}{participants})
}

func (h *RoomHandlers) Ticket(w http.ResponseWriter, r *http.Request) {
	ticket, err := h.hub.IssueTicket(chi.URLParam(r, "roomID"), bearerToken(r))
	if err != nil {
		writeRoomError(w, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, struct {
		Ticket rooms.Ticket `json:"ticket"`
	}{ticket})
}

func (h *RoomHandlers) ICECredentials(w http.ResponseWriter, r *http.Request) {
	room, err := h.hub.GetRoom(chi.URLParam(r, "roomID"), bearerToken(r))
	if err != nil {
		writeRoomError(w, err)
		return
	}
	servers := make([]turn.ICEServer, 0)
	if h.turnIssuer != nil && h.turnIssuer.Configured() {
		servers, err = h.turnIssuer.IssueWithPolicy(room.ID, room.ExpiresAt, false)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "ice_unavailable", "ICE server configuration is unavailable")
			return
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusOK, struct {
		ICEServers []turn.ICEServer `json:"ice_servers"`
	}{servers})
}

// JoinEvents pushes a join request's status to the waiting joiner (WebSocket).
func (h *RoomHandlers) JoinEvents(w http.ResponseWriter, r *http.Request) {
	h.hub.ServeJoinEvents(w, r, chi.URLParam(r, "requestID"))
}

// PendingEvents pushes a room's pending join list to its host (WebSocket).
func (h *RoomHandlers) PendingEvents(w http.ResponseWriter, r *http.Request) {
	h.hub.ServePendingEvents(w, r, chi.URLParam(r, "roomID"))
}

func (h *RoomHandlers) Signal(w http.ResponseWriter, r *http.Request) {
	h.hub.ServeSignal(w, r, chi.URLParam(r, "roomID"))
}

func (h *RoomHandlers) RelayUpload(w http.ResponseWriter, r *http.Request) {
	h.hub.ServeRelayUpload(w, r, chi.URLParam(r, "roomID"), chi.URLParam(r, "transferID"), bearerToken(r))
}

func (h *RoomHandlers) RelayDownload(w http.ResponseWriter, r *http.Request) {
	h.hub.ServeRelayDownload(w, r, chi.URLParam(r, "roomID"), chi.URLParam(r, "transferID"), bearerToken(r))
}

func (h *RoomHandlers) RelayStatus(w http.ResponseWriter, r *http.Request) {
	h.hub.ServeRelayStatus(w, r, chi.URLParam(r, "roomID"), chi.URLParam(r, "transferID"), bearerToken(r))
}

func bearerToken(r *http.Request) string {
	fields := strings.Fields(strings.TrimSpace(r.Header.Get("Authorization")))
	if len(fields) != 2 || !strings.EqualFold(fields[0], "Bearer") {
		return ""
	}
	return fields[1]
}

func writeRoomError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, rooms.ErrNotFound):
		writeError(w, http.StatusNotFound, "room_unavailable", "room is unavailable")
	case errors.Is(err, rooms.ErrUnauthenticated):
		writeError(w, http.StatusForbidden, "forbidden", "room is not available to this participant")
	case errors.Is(err, rooms.ErrInactive):
		writeError(w, http.StatusGone, "room_expired", "room is no longer active")
	case errors.Is(err, rooms.ErrPINRequired):
		writeError(w, http.StatusUnauthorized, "pin_required", "this room requires a PIN")
	case errors.Is(err, rooms.ErrInvalidPIN):
		writeError(w, http.StatusForbidden, "pin_invalid", "the PIN is not correct")
	case errors.Is(err, rooms.ErrPINChanged):
		writeError(w, http.StatusConflict, "pin_changed", "the room PIN changed; enter it again")
	case errors.Is(err, rooms.ErrCapacity):
		writeError(w, http.StatusTooManyRequests, "room_capacity", "room capacity has been reached")
	case errors.Is(err, rooms.ErrJoinPending):
		writeError(w, http.StatusConflict, "approval_required", "a participant must approve this rejoin")
	case errors.Is(err, rooms.ErrJoinNotFound):
		writeError(w, http.StatusNotFound, "join_not_found", "join request is unavailable")
	case errors.Is(err, rooms.ErrJoinConflict):
		writeError(w, http.StatusConflict, "join_conflict", "join request is no longer pending")
	case errors.Is(err, rooms.ErrPeerUnavailable):
		writeError(w, http.StatusConflict, "participant_unavailable", "participant is no longer connected")
	case errors.Is(err, rooms.ErrAlreadyConnected):
		writeError(w, http.StatusConflict, "already_connected", "participant is already connected")
	default:
		slog.Error("process room request", "error", err)
		writeError(w, http.StatusInternalServerError, "internal_error", "could not process room request")
	}
}
