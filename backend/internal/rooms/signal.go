package rooms

// Signaling connections: one-use tickets, attaching peers and message forwarding.

import (
	"sync"
	"time"

	"clyp.app/backend/internal/capabilities"
)

func (h *Hub) IssueTicket(roomID, participantToken string) (Ticket, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return Ticket{}, ErrNotFound
	}
	if !state.active {
		return Ticket{}, ErrInactive
	}
	member := h.findParticipantLocked(state, participantToken)
	if member == nil || !member.approved {
		return Ticket{}, ErrUnauthenticated
	}
	if member.connected {
		return Ticket{}, ErrAlreadyConnected
	}
	ticketCount := 0
	for _, ticket := range state.tickets {
		if ticket.participantID == member.id && now.Before(ticket.expiresAt) {
			ticketCount++
		}
	}
	if ticketCount >= maxTicketsPerPeer {
		return Ticket{}, ErrCapacity
	}
	token, hash, err := capabilities.GenerateToken()
	if err != nil {
		return Ticket{}, err
	}
	expiresAt := now.Add(h.ticketLifetime)
	if state.room.ExpiresAt.Before(expiresAt) {
		expiresAt = state.room.ExpiresAt
	}
	state.tickets[hash] = ticketRecord{participantID: member.id, expiresAt: expiresAt}
	return Ticket{Token: token, ExpiresAt: expiresAt}, nil
}

func (h *Hub) join(roomID, token string) (*peer, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	state := h.rooms[roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return nil, ErrNotFound
	}
	hash := capabilities.HashToken(token)
	record, ok := state.tickets[hash]
	if !ok || !now.Before(record.expiresAt) {
		return nil, ErrUnauthenticated
	}
	member := state.participants[record.participantID]
	if member == nil || !member.approved || member.connected {
		return nil, ErrUnauthenticated
	}
	delete(state.tickets, hash)
	member.connected = true
	member.hasJoined = true
	member.rejoinApproved = true
	p := &peer{roomID: roomID, participantID: member.id, participant: member}
	member.enqueue(Message{Type: "peer_status", Status: "joined", ParticipantID: member.id})
	for _, other := range state.participants {
		if other.id == member.id || !other.connected {
			continue
		}
		member.enqueue(Message{Type: "peer_status", Status: "joined", ParticipantID: other.id})
		other.enqueue(Message{Type: "peer_status", Status: "joined", ParticipantID: member.id})
	}
	// The pending list, so a member that (re)attaches needs no catch-up request.
	member.enqueue(Message{Type: "join_requests", Requests: pendingLocked(state, now)})
	return p, nil
}

const (
	maxKeyChars    = 128  // a P-256 public key or an HMAC tag, base64url
	maxSealedChars = 2048 // sealed relay metadata, base64url
)

// validSignalToken accepts non-empty base64url text up to max characters.
func validSignalToken(value string, max int) bool {
	if value == "" || len(value) > max {
		return false
	}
	for _, c := range value {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func (h *Hub) forward(peer *peer, message Message) error {
	if message.From != "" || message.To == "" || message.ParticipantID != "" || message.Status != "" ||
		message.Type == "peer_status" || message.Type == "authenticate" || message.Type == "" {
		return ErrInvalidSignal
	}
	if message.Requests != nil {
		return ErrInvalidSignal // server-to-client only
	}
	if message.Type != "key" && message.Type != "key_commit" && message.Key != "" {
		return ErrInvalidSignal
	}
	if message.Type != "offer" && message.Type != "answer" && message.Auth != "" {
		return ErrInvalidSignal
	}
	switch message.Type {
	case "key_commit", "key":
		if !validSignalToken(message.Key, maxKeyChars) || message.SDP != "" || message.Candidate != nil || message.Relay != nil {
			return ErrInvalidSignal
		}
	case "offer", "answer":
		if message.SDP == "" || len(message.SDP) > 12<<10 || message.Candidate != nil || message.Relay != nil ||
			(message.Auth != "" && !validSignalToken(message.Auth, maxKeyChars)) {
			return ErrInvalidSignal
		}
	case "candidate":
		if message.SDP != "" || message.Candidate == nil || len(message.Candidate.Candidate) > 2048 || message.Relay != nil {
			return ErrInvalidSignal
		}
	case "relay_offer", "relay_ack":
		if message.SDP != "" || message.Candidate != nil || message.Relay == nil ||
			!validTransferID(message.Relay.TransferID) || len(message.Relay.Name) > 255 ||
			len(message.Relay.ContentType) > 128 || len(message.Relay.SHA256) > 128 ||
			(message.Relay.Sealed != "" && !validSignalToken(message.Relay.Sealed, maxSealedChars)) ||
			message.Relay.Size < 0 || message.Relay.Size > maxRelayFileBytes || message.Relay.Offset < 0 {
			return ErrInvalidSignal
		}
	default:
		return ErrInvalidSignal
	}
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[peer.roomID]
	if state == nil || !now.Before(state.room.ExpiresAt) {
		return ErrInactive
	}
	sender := state.participants[peer.participantID]
	target := state.participants[message.To]
	if sender != peer.participant || !sender.connected || target == nil || !target.connected {
		return ErrPeerUnavailable
	}
	if now.Sub(sender.windowFrom) >= time.Minute || sender.windowFrom.IsZero() {
		sender.windowFrom = now
		sender.windowUses = 0
	}
	sender.windowUses++
	if sender.windowUses > maxMessagesMinute {
		return ErrMessageLimit
	}
	message.From = sender.id
	if !target.enqueue(message) {
		return ErrBackpressure
	}
	return nil
}

func (h *Hub) detach(peer *peer) {
	h.mu.Lock()
	defer h.mu.Unlock()
	state := h.rooms[peer.roomID]
	if state == nil {
		peer.participant.close()
		return
	}
	member := state.participants[peer.participantID]
	if member != peer.participant {
		peer.participant.close()
		return
	}
	member.connected = false
	member.rejoinApproved = true
	member.upgradeReconnect = false
	member.close()
	member.closeOnce = sync.Once{}
	member.outbound = make(chan Message, outboundBuffer)
	member.done = make(chan struct{})
	for _, other := range state.participants {
		if other.connected {
			other.enqueue(Message{Type: "peer_status", Status: "disconnected", ParticipantID: member.id})
		}
	}
}
