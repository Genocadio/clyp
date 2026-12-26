package rooms

// Join requests: code/PIN joins, rejoins, approval and status polling.

import (
	"fmt"
	"time"

	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/id"
)

func (h *Hub) RequestJoin(code, pin string) (JoinRequest, string, string, error) {
	return h.RequestJoinWithName(code, pin, "")
}

func (h *Hub) RequestJoinWithName(code, pin, requesterName string) (JoinRequest, string, string, error) {
	now := h.now().UTC()
	code = trimCode(code)
	requesterName = sanitizeDisplayName(requesterName)
	h.mu.Lock()
	h.pruneLocked(now)
	roomID := h.codes[capabilities.HashToken(code)]
	state := h.rooms[roomID]
	if state == nil || state.linkBinding || !now.Before(state.room.ExpiresAt) {
		h.mu.Unlock()
		return JoinRequest{}, "", "", ErrNotFound
	}
	pinHash := state.pinHash
	h.mu.Unlock()

	pinVerified := false
	if pinHash != "" {
		if pin == "" {
			return JoinRequest{}, "", "", ErrPINRequired
		}
		matches, err := access.VerifyPIN(pin, pinHash)
		if err != nil {
			return JoinRequest{}, "", "", fmt.Errorf("rooms: verify PIN: %w", err)
		}
		if !matches {
			return JoinRequest{}, "", "", ErrInvalidPIN
		}
		pinVerified = true
	}

	now = h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state = h.rooms[roomID]
	if state == nil || state.linkBinding || !now.Before(state.room.ExpiresAt) {
		return JoinRequest{}, "", "", ErrNotFound
	}
	if state.pinHash != pinHash {
		return JoinRequest{}, "", "", ErrPINChanged
	}
	return h.newJoinLocked(state, now, nil, requesterName, pinVerified)
}

func (h *Hub) RequestRejoin(roomID, participantToken string) (JoinRequest, string, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return JoinRequest{}, "", ErrNotFound
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved || !member.hasJoined || member.connected {
		return JoinRequest{}, "", ErrUnauthenticated
	}
	// Returning members who were already approved in this room rejoin without re-approval.
	member.rejoinApproved = true
	request, statusToken, _, err := h.newJoinLocked(state, now, member, "", false)
	if err != nil {
		return JoinRequest{}, "", err
	}
	record := state.requests[request.ID]
	record.request.Status = "approved"
	h.putRequestLocked(state, request.ID, record)
	return record.request, statusToken, nil
}

func (h *Hub) newJoinLocked(state *roomState, now time.Time, existing *participant, requesterName string, pinVerified bool) (JoinRequest, string, string, error) {
	pending := 0
	for _, record := range state.requests {
		if record.request.Status == "pending" && now.Before(record.request.ExpiresAt) {
			pending++
		}
	}
	if pending >= maxPendingJoins {
		return JoinRequest{}, "", "", ErrCapacity
	}
	participantID := ""
	var participantToken string
	var participantHash [32]byte
	if existing != nil {
		participantID = existing.id
	} else {
		if len(state.participants) >= maxParticipants {
			return JoinRequest{}, "", "", ErrCapacity
		}
		var err error
		participantID, err = id.New("par")
		if err != nil {
			return JoinRequest{}, "", "", err
		}
		participantToken, participantHash, err = capabilities.GenerateToken()
		if err != nil {
			return JoinRequest{}, "", "", err
		}
	}
	requestID, err := id.New("jrn")
	if err != nil {
		return JoinRequest{}, "", "", err
	}
	statusToken, statusHash, err := capabilities.GenerateToken()
	if err != nil {
		return JoinRequest{}, "", "", err
	}
	expiresAt := now.Add(2 * time.Minute)
	if state.room.ExpiresAt.Before(expiresAt) {
		expiresAt = state.room.ExpiresAt
	}
	request := JoinRequest{
		ID:            requestID,
		RoomID:        state.room.ID,
		Status:        "pending",
		Mode:          state.mode,
		RequesterName: requesterName,
		CreatedAt:     now,
		ExpiresAt:     expiresAt,
	}
	if existing == nil {
		autoApprove := false
		if state.active && pinVerified {
			// A correct room PIN replaces sender approval.
			autoApprove = true
			request.Status = "approved"
		} else if state.active && state.mode == "quick_send" {
			connectedGuests := 0
			for _, member := range state.participants {
				if member.id != state.hostID && member.connected {
					connectedGuests++
				}
			}
			if connectedGuests == 0 {
				autoApprove = true
				request.Status = "approved"
			}
		} else if state.active && state.autoApproveFirst {
			approvedGuests := 0
			for _, member := range state.participants {
				if member.id != state.hostID && member.approved {
					approvedGuests++
				}
			}
			if approvedGuests == 0 {
				autoApprove = true
				request.Status = "approved"
				state.autoApproveFirst = false
			}
		}
		state.participants[participantID] = &participant{
			id:             participantID,
			tokenHash:      participantHash,
			approved:       autoApprove,
			rejoinApproved: autoApprove,
			outbound:       make(chan Message, outboundBuffer),
			done:           make(chan struct{}),
		}
	}
	h.putRequestLocked(state, requestID, joinRecord{request: request, participantID: participantID, statusHash: statusHash})
	if request.Status == "pending" {
		h.scheduleJoinExpiry(state.room.ID, expiresAt)
	}
	return request, statusToken, participantToken, nil
}

func (h *Hub) GetJoinStatus(requestID, statusToken string) (JoinRequest, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	for _, state := range h.rooms {
		record, ok := state.requests[requestID]
		if !ok {
			continue
		}
		if capabilities.HashToken(statusToken) != record.statusHash {
			return JoinRequest{}, ErrUnauthenticated
		}
		if record.request.Status == "pending" && !now.Before(record.request.ExpiresAt) {
			record.request.Status = "expired"
			h.putRequestLocked(state, requestID, record)
		}
		req := record.request
		if state.mode != "" {
			req.Mode = state.mode
		}
		return req, nil
	}
	return JoinRequest{}, ErrJoinNotFound
}

func (h *Hub) ListPending(roomID, participantToken string) ([]JoinRequest, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return nil, ErrNotFound
	}
	approver := h.findParticipantLocked(state, participantToken)
	if approver == nil || !approver.approved || (state.active && !approver.connected) ||
		(!state.active && approver.id != state.hostID) {
		return nil, ErrUnauthenticated
	}
	result := make([]JoinRequest, 0)
	for id, record := range state.requests {
		if record.request.Status == "pending" && !now.Before(record.request.ExpiresAt) {
			record.request.Status = "expired"
			h.putRequestLocked(state, id, record)
		}
		if record.request.Status == "pending" {
			result = append(result, record.request)
		}
	}
	return result, nil
}

func (h *Hub) DecideJoin(roomID, requestID, participantToken string, approve bool) (JoinRequest, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil {
		return JoinRequest{}, ErrNotFound
	}
	approver := h.findParticipantLocked(state, participantToken)
	if approver == nil || !approver.approved || (state.active && !approver.connected) ||
		(!state.active && approver.id != state.hostID) {
		return JoinRequest{}, ErrUnauthenticated
	}
	record, ok := state.requests[requestID]
	if !ok || record.request.Status != "pending" {
		return JoinRequest{}, ErrJoinNotFound
	}
	if !now.Before(record.request.ExpiresAt) {
		record.request.Status = "expired"
		h.putRequestLocked(state, requestID, record)
		return record.request, ErrJoinConflict
	}
	member := state.participants[record.participantID]
	if member == nil {
		return JoinRequest{}, ErrJoinNotFound
	}
	if approve {
		record.request.Status = "approved"
		member.approved = true
		member.rejoinApproved = true
		state.active = true
		state.room.ExpiresAt = now.Add(h.roomLifetime)
	} else {
		record.request.Status = "rejected"
		if !member.hasJoined {
			delete(state.participants, member.id)
		}
	}
	h.putRequestLocked(state, requestID, record)
	return record.request, nil
}
