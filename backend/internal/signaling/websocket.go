package signaling

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/gorilla/websocket"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/transfers"
)

const (
	maxWebSocketMessage = 16 << 10
	maxDescriptionSize  = 12 << 10
	maxCandidateSize    = 2048
	authReadTimeout     = 5 * time.Second
	readTimeout         = 60 * time.Second
	writeTimeout        = 10 * time.Second
	pingInterval        = 25 * time.Second
)

// ICECandidate contains only the fields needed to route a WebRTC ICE
// candidate. It is not persisted.
type ICECandidate struct {
	Candidate        string  `json:"candidate"`
	SDPMid           *string `json:"sdpMid,omitempty"`
	SDPMLineIndex    *uint16 `json:"sdpMLineIndex,omitempty"`
	UsernameFragment *string `json:"usernameFragment,omitempty"`
}

// Message is the version-one signaling envelope.
type Message struct {
	Type      string        `json:"type"`
	SDP       string        `json:"sdp,omitempty"`
	Candidate *ICECandidate `json:"candidate,omitempty"`
	Status    string        `json:"status,omitempty"`
	Role      Role          `json:"role,omitempty"`
}

type authMessage struct {
	Type   string `json:"type"`
	Ticket string `json:"ticket"`
}

type participantMessageValidator func(context.Context, Principal) error

var upgrader = websocket.Upgrader{
	HandshakeTimeout: authReadTimeout,
	ReadBufferSize:   4096,
	WriteBufferSize:  4096,
}

func (h *Hub) serveSignal(w http.ResponseWriter, r *http.Request, sessionID string, validate participantMessageValidator) {
	conn, err := upgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()

	conn.SetReadLimit(maxWebSocketMessage)
	if err := conn.SetReadDeadline(time.Now().Add(authReadTimeout)); err != nil {
		writeClose(conn, websocket.CloseInternalServerErr, "connection setup failed")
		return
	}
	messageType, payload, err := conn.ReadMessage()
	if err != nil || messageType != websocket.TextMessage {
		writeClose(conn, websocket.ClosePolicyViolation, "ticket authentication required")
		return
	}
	var auth authMessage
	if err := decodeStrict(payload, &auth); err != nil || auth.Type != "authenticate" || strings.TrimSpace(auth.Ticket) == "" {
		writeClose(conn, websocket.ClosePolicyViolation, "ticket authentication required")
		return
	}

	peer, err := h.join(sessionID, auth.Ticket)
	if err != nil {
		if errors.Is(err, ErrPersistence) {
			writeClose(conn, websocket.CloseInternalServerErr, "transfer state could not be saved")
		} else {
			writeClose(conn, websocket.ClosePolicyViolation, "invalid or expired ticket")
		}
		return
	}
	defer h.detach(peer)

	if validate == nil {
		writeClose(conn, websocket.ClosePolicyViolation, "participant is no longer authorized")
		return
	}
	if err := validate(r.Context(), peer.principal); err != nil {
		if errors.Is(err, ErrUnauthenticated) {
			writeClose(conn, websocket.ClosePolicyViolation, "participant is no longer authorized")
		} else {
			writeClose(conn, websocket.CloseInternalServerErr, "participant validation unavailable")
		}
		return
	}

	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		writeClose(conn, websocket.CloseInternalServerErr, "connection setup failed")
		return
	}
	conn.SetPongHandler(func(string) error {
		return conn.SetReadDeadline(time.Now().Add(readTimeout))
	})

	writerDone := make(chan struct{})
	go func() {
		select {
		case <-r.Context().Done():
			_ = conn.Close()
		case <-writerDone:
		}
	}()
	go func() {
		defer close(writerDone)
		h.writePump(r.Context(), conn, peer)
	}()
	defer func() {
		peer.close()
		<-writerDone
	}()

	for {
		messageType, payload, err = conn.ReadMessage()
		if err != nil {
			if errors.Is(err, websocket.ErrReadLimit) {
				writeClose(conn, websocket.CloseMessageTooBig, "signaling message too large")
			}
			return
		}
		if messageType != websocket.TextMessage {
			writeClose(conn, websocket.CloseUnsupportedData, "text signaling messages required")
			return
		}
		var signal Message
		if err := decodeStrict(payload, &signal); err != nil {
			writeClose(conn, websocket.ClosePolicyViolation, "invalid signaling message")
			return
		}
		if err := h.forward(r.Context(), peer, signal, validate); err != nil {
			if errors.Is(err, ErrUnauthenticated) {
				writeClose(conn, websocket.ClosePolicyViolation, "participant is no longer authorized")
			} else if errors.Is(err, ErrValidationUnavailable) {
				writeClose(conn, websocket.CloseInternalServerErr, "participant validation unavailable")
			} else {
				writeClose(conn, websocket.ClosePolicyViolation, "signaling message rejected")
			}
			return
		}
	}
}

func (h *Hub) join(sessionID, token string) (*participant, error) {
	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.pruneLocked(now)
	sessionRoom, ok := h.sessions[sessionID]
	if !ok {
		return nil, ErrNotFound
	}
	if sessionRoom.session.State == transfers.StateFallback ||
		sessionRoom.session.State == transfers.StateCancelled ||
		sessionRoom.session.State == transfers.StateCompleted ||
		sessionRoom.session.State == transfers.StateFailed ||
		sessionRoom.session.State == transfers.StateExpired {
		return nil, ErrSessionNotActive
	}

	hash := capabilities.HashToken(token)
	var principal Principal
	var role Role
	if h.ticketConsumer == nil {
		record, ok := sessionRoom.tickets[hash]
		if !ok || !now.Before(record.expiresAt) {
			return nil, ErrUnauthenticated
		}
		role = record.role
		principal = record.principal
	}
	previous := sessionRoom.session
	if sessionRoom.session.State == transfers.StatePending {
		if err := sessionRoom.session.BeginSignaling(now); err != nil {
			return nil, err
		}
		if err := h.persistSessionLocked(sessionRoom); err != nil {
			sessionRoom.session = previous
			return nil, err
		}
	}
	if h.ticketConsumer != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		capabilityID, shareID, roleName, kind, permission, tokenHash, err := h.ticketConsumer(ctx, sessionID, hash, now)
		if err != nil {
			sessionRoom.session = previous
			if persistErr := h.persistSessionLocked(sessionRoom); persistErr != nil {
				return nil, persistErr
			}
			if errors.Is(err, ErrUnauthenticated) {
				return nil, ErrUnauthenticated
			}
			return nil, err
		}
		role = Role(roleName)
		principal = Principal{
			CapabilityID: capabilityID, ShareID: shareID, TokenHash: tokenHash,
			Kind: capabilities.Kind(kind), Permission: capabilities.Permission(permission),
		}
	}
	if _, exists := sessionRoom.peers[role]; exists {
		sessionRoom.session = previous
		return nil, ErrRoleConnected
	}
	peer := &participant{
		role:      role,
		principal: principal,
		outbound:  make(chan Message, outboundBuffer),
		done:      make(chan struct{}),
	}
	delete(sessionRoom.tickets, hash)
	sessionRoom.peers[role] = peer
	peer.enqueue(Message{Type: "peer_status", Status: "joined", Role: role})
	for role, other := range sessionRoom.peers {
		if role != peer.role {
			peer.enqueue(Message{Type: "peer_status", Status: "joined", Role: role})
			other.enqueue(Message{Type: "peer_status", Status: "joined", Role: peer.role})
		}
	}
	return peer, nil
}

func (h *Hub) forward(ctx context.Context, peer *participant, message Message, validate participantMessageValidator) error {
	if validate == nil {
		return ErrUnauthenticated
	}
	if err := validate(ctx, peer.principal); err != nil {
		return err
	}
	if err := validateMessage(peer.role, message); err != nil {
		return err
	}

	now := h.now().UTC()
	h.mu.Lock()
	defer h.mu.Unlock()
	sessionRoom, ok := h.sessionsForPeerLocked(peer)
	if !ok {
		return ErrSessionNotActive
	}
	if !now.Before(sessionRoom.session.ExpiresAt) {
		return ErrSessionNotActive
	}
	switch sessionRoom.session.State {
	case transfers.StatePending, transfers.StateSignaling, transfers.StateConnected:
	default:
		return ErrSessionNotActive
	}
	if now.Sub(peer.windowFrom) >= time.Minute || peer.windowFrom.IsZero() {
		peer.windowFrom = now
		peer.windowUses = 0
	}
	peer.windowUses++
	if peer.windowUses > maxMessagesMinute {
		return ErrMessageLimit
	}

	switch message.Type {
	case "offer", "answer", "candidate":
		if message.Type == "offer" && sessionRoom.offerReceived {
			return ErrInvalidMessage
		}
		if message.Type == "answer" && (!sessionRoom.offerReceived || sessionRoom.answerReceived) {
			return ErrInvalidMessage
		}
		if message.Type == "candidate" && !sessionRoom.offerReceived {
			return ErrInvalidMessage
		}
		otherRole := RoleRecipient
		if peer.role == RoleRecipient {
			otherRole = RoleSender
		}
		other := sessionRoom.peers[otherRole]
		if other == nil {
			if h.broker == nil {
				return ErrPeerUnavailable
			}
		} else {
			if !other.enqueue(message) {
				return ErrBackpressure
			}
		}
		switch message.Type {
		case "offer":
			sessionRoom.offerReceived = true
		case "answer":
			sessionRoom.answerReceived = true
		}
	case "transport_connected":
		if !sessionRoom.answerReceived {
			return ErrInvalidMessage
		}
		if sessionRoom.session.State == transfers.StateFallback {
			return ErrInvalidMessage
		}
		peer.connected = true
		sender, recipient := sessionRoom.peers[RoleSender], sessionRoom.peers[RoleRecipient]
		if sender != nil && recipient != nil && sender.connected && recipient.connected {
			previous := sessionRoom.session
			if err := sessionRoom.session.MarkConnected(now); err != nil {
				peer.connected = false
				return err
			}
			if err := h.persistSessionLocked(sessionRoom); err != nil {
				sessionRoom.session = previous
				peer.connected = false
				return err
			}
			h.broadcastLocked(sessionRoom, Message{Type: "transfer_status", Status: string(transfers.StateConnected)})
		}
	case "fallback":
		if peer.role != RoleSender {
			return ErrInvalidMessage
		}
		previous := sessionRoom.session
		if err := sessionRoom.session.BeginFallback(now); err != nil {
			return err
		}
		if err := h.persistSessionLocked(sessionRoom); err != nil {
			sessionRoom.session = previous
			return err
		}
		h.broadcastLocked(sessionRoom, Message{Type: "transfer_status", Status: string(transfers.StateFallback)})
	case "cancel":
		if peer.role != RoleSender {
			return ErrInvalidMessage
		}
		previous := sessionRoom.session
		if err := sessionRoom.session.Cancel(now); err != nil {
			return err
		}
		if err := h.persistSessionLocked(sessionRoom); err != nil {
			sessionRoom.session = previous
			return err
		}
		h.broadcastLocked(sessionRoom, Message{Type: "transfer_status", Status: string(transfers.StateCancelled)})
	default:
		return ErrInvalidMessage
	}
	switch message.Type {
	case "offer", "answer", "candidate":
		if h.broker != nil {
			_ = h.broker.Publish(ctx, BrokerEvent{
				SessionID:      sessionRoom.session.ID,
				Origin:         peer.role,
				OriginInstance: h.instanceID,
				Message:        message,
			})
		}
	}
	return nil
}

func (h *Hub) sessionsForPeerLocked(peer *participant) (*room, bool) {
	for _, sessionRoom := range h.sessions {
		if sessionRoom.peers[peer.role] == peer {
			return sessionRoom, true
		}
	}
	return nil, false
}

func validateMessage(role Role, message Message) error {
	if message.Status != "" || message.Role != "" {
		return ErrInvalidMessage
	}
	switch message.Type {
	case "offer":
		if role != RoleSender || message.SDP == "" || len(message.SDP) > maxDescriptionSize || message.Candidate != nil {
			return ErrInvalidMessage
		}
	case "answer":
		if role != RoleRecipient || message.SDP == "" || len(message.SDP) > maxDescriptionSize || message.Candidate != nil {
			return ErrInvalidMessage
		}
	case "candidate":
		if message.SDP != "" || message.Candidate == nil ||
			len(message.Candidate.Candidate) > maxCandidateSize ||
			(message.Candidate.SDPMid != nil && len(*message.Candidate.SDPMid) > 256) ||
			(message.Candidate.UsernameFragment != nil && len(*message.Candidate.UsernameFragment) > 256) {
			return ErrInvalidMessage
		}
	case "transport_connected", "fallback", "cancel":
		if message.SDP != "" || message.Candidate != nil {
			return ErrInvalidMessage
		}
	default:
		return ErrInvalidMessage
	}
	return nil
}

func (h *Hub) detach(peer *participant) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, sessionRoom := range h.sessions {
		if sessionRoom.peers[peer.role] != peer {
			continue
		}
		delete(sessionRoom.peers, peer.role)
		peer.close()
		for _, other := range sessionRoom.peers {
			other.enqueue(Message{Type: "peer_status", Status: "disconnected", Role: peer.role})
		}
		return
	}
	peer.close()
}

func (h *Hub) writePump(ctx context.Context, conn *websocket.Conn, peer *participant) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-peer.done:
			return
		case message := <-peer.outbound:
			if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
				return
			}
			if err := conn.WriteJSON(message); err != nil {
				return
			}
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				return
			}
		}
	}
}

func decodeStrict(payload []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if err := decoder.Decode(&trailing); !errors.Is(err, io.EOF) {
		return ErrInvalidMessage
	}
	return nil
}

func writeClose(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(
		websocket.CloseMessage,
		websocket.FormatCloseMessage(code, reason),
		time.Now().Add(writeTimeout),
	)
}
