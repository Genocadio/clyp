package rooms

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/gorilla/websocket"
)

const (
	maxMessageSize = 16 << 10
	readTimeout    = 60 * time.Second
	writeTimeout   = 10 * time.Second
	pingInterval   = 25 * time.Second
	authTimeout    = 5 * time.Second
)

type authMessage struct {
	Type   string `json:"type"`
	Ticket string `json:"ticket"`
}

var roomUpgrader = websocket.Upgrader{
	HandshakeTimeout: authTimeout,
	ReadBufferSize:   4096,
	WriteBufferSize:  4096,
	CheckOrigin:      checkRoomOrigin,
}

func checkRoomOrigin(r *http.Request) bool {
	rawOrigin := r.Header.Get("Origin")
	if rawOrigin == "" {
		return true
	}
	origin, err := url.Parse(rawOrigin)
	if err != nil || origin.Hostname() == "" {
		return false
	}
	requestHost, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		requestHost = r.Host
	}
	if strings.EqualFold(origin.Hostname(), requestHost) {
		return true
	}
	originIP := net.ParseIP(origin.Hostname())
	requestIP := net.ParseIP(requestHost)
	return (strings.EqualFold(origin.Hostname(), "localhost") || originIP != nil && originIP.IsLoopback()) &&
		(strings.EqualFold(requestHost, "localhost") || requestIP != nil && requestIP.IsLoopback())
}

func (h *Hub) ServeSignal(w http.ResponseWriter, r *http.Request, roomID string) {
	conn, err := roomUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return
	}
	defer conn.Close()
	conn.SetReadLimit(maxMessageSize)
	if err := conn.SetReadDeadline(time.Now().Add(authTimeout)); err != nil {
		closeWithReason(conn, websocket.CloseInternalServerErr, "connection setup failed")
		return
	}
	messageType, payload, err := conn.ReadMessage()
	if err != nil || messageType != websocket.TextMessage {
		closeWithReason(conn, websocket.ClosePolicyViolation, "ticket authentication required")
		return
	}
	var auth authMessage
	if err := decodeMessage(payload, &auth); err != nil || auth.Type != "authenticate" || strings.TrimSpace(auth.Ticket) == "" {
		closeWithReason(conn, websocket.ClosePolicyViolation, "ticket authentication required")
		return
	}
	joined, err := h.join(roomID, auth.Ticket)
	if err != nil {
		closeWithReason(conn, websocket.ClosePolicyViolation, "invalid or expired ticket")
		return
	}
	defer h.detach(joined)
	if err := conn.SetReadDeadline(time.Now().Add(readTimeout)); err != nil {
		closeWithReason(conn, websocket.CloseInternalServerErr, "connection setup failed")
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
		defer conn.Close()
		writeRoomPump(r.Context(), conn, joined)
	}()
	defer func() {
		joined.participant.close()
		<-writerDone
	}()

	for {
		messageType, payload, err = conn.ReadMessage()
		if err != nil {
			if errors.Is(err, websocket.ErrReadLimit) {
				closeWithReason(conn, websocket.CloseMessageTooBig, "signaling message too large")
			}
			return
		}
		if messageType != websocket.TextMessage {
			closeWithReason(conn, websocket.CloseUnsupportedData, "text signaling messages required")
			return
		}
		var message Message
		if err := decodeMessage(payload, &message); err != nil {
			closeWithReason(conn, websocket.ClosePolicyViolation, "invalid signaling message")
			return
		}
		if message.Type == "transfer_telemetry" {
			h.logTransferTelemetry(joined, message.Telemetry)
			continue
		}
		if err := h.forward(joined, message); err != nil {
			closeWithReason(conn, websocket.ClosePolicyViolation, "signaling message rejected")
			return
		}
	}
}

func writeRoomPump(ctx context.Context, conn *websocket.Conn, joined *peer) {
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-joined.participant.done:
			return
		case message := <-joined.participant.outbound:
			if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
				return
			}
			if err := conn.WriteJSON(message); err != nil {
				return
			}
			if message.Type == "peer_status" && (message.Status == "removed" || message.Status == "room_closed") {
				return
			}
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				return
			}
		}
	}
}

func decodeMessage(payload []byte, target any) error {
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		return err
	}
	var trailing any
	if !errors.Is(decoder.Decode(&trailing), io.EOF) {
		return ErrInvalidSignal
	}
	return nil
}

func closeWithReason(conn *websocket.Conn, code int, reason string) {
	_ = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(code, reason), time.Now().Add(writeTimeout))
}

type joinAuthMessage struct {
	Type        string `json:"type"`
	StatusToken string `json:"status_token"`
}

type pendingAuthMessage struct {
	Type             string `json:"type"`
	ParticipantToken string `json:"participant_token"`
}

// JoinStatusEvent is what a waiting joiner receives: the request's state, or
// an error code when it cannot be followed (unknown, unauthorized, room gone).
type JoinStatusEvent struct {
	Type    string       `json:"type"` // "join_status"
	Request *JoinRequest `json:"request,omitempty"`
	Error   string       `json:"error,omitempty"`
}

// PendingListEvent is what a room's host receives before it has a signaling
// socket: the pending join list, or an error code (room_unavailable, forbidden).
type PendingListEvent struct {
	Type     string        `json:"type"` // "join_requests"
	Requests []JoinRequest `json:"requests"`
	Error    string        `json:"error,omitempty"`
}

// readAuth upgrades the connection and reads the first message into auth. It
// returns nil (connection closed) when the upgrade or the message fails.
func readAuth(w http.ResponseWriter, r *http.Request, auth any, valid func() bool) *websocket.Conn {
	conn, err := roomUpgrader.Upgrade(w, r, nil)
	if err != nil {
		return nil
	}
	conn.SetReadLimit(1 << 10)
	if err := conn.SetReadDeadline(time.Now().Add(authTimeout)); err != nil {
		conn.Close()
		return nil
	}
	messageType, payload, err := conn.ReadMessage()
	if err != nil || messageType != websocket.TextMessage || decodeMessage(payload, auth) != nil || !valid() {
		closeWithReason(conn, websocket.ClosePolicyViolation, "authentication required")
		conn.Close()
		return nil
	}
	return conn
}

// pushUntilDone writes each event from events with send until send reports
// done, the client goes away or a keepalive ping fails.
func pushUntilDone[T any](conn *websocket.Conn, r *http.Request, events <-chan T, send func(T) (done bool)) {
	_ = conn.SetReadDeadline(time.Now().Add(readTimeout))
	conn.SetPongHandler(func(string) error { return conn.SetReadDeadline(time.Now().Add(readTimeout)) })
	closed := make(chan struct{})
	go func() {
		defer close(closed)
		for {
			if _, _, err := conn.ReadMessage(); err != nil {
				return
			}
		}
	}()
	ticker := time.NewTicker(pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-closed:
			return
		case event := <-events:
			if send(event) {
				return
			}
		case <-ticker.C:
			if err := conn.WriteControl(websocket.PingMessage, nil, time.Now().Add(writeTimeout)); err != nil {
				return
			}
		}
	}
}

func watchErrorCode(err error, notFound string) string {
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return "forbidden"
	case errors.Is(err, ErrCapacity):
		return "too_many_watchers"
	default:
		return notFound
	}
}

// ServeJoinEvents streams one join request's status to the joiner waiting for
// approval. The first message must be {"type":"authenticate","status_token":…}.
// The socket closes after a final status (approved, rejected, expired) or an error.
func (h *Hub) ServeJoinEvents(w http.ResponseWriter, r *http.Request, requestID string) {
	var auth joinAuthMessage
	conn := readAuth(w, r, &auth, func() bool {
		return auth.Type == "authenticate" && strings.TrimSpace(auth.StatusToken) != ""
	})
	if conn == nil {
		return
	}
	defer conn.Close()
	current, watcher, err := h.watchJoin(requestID, auth.StatusToken)
	if err != nil {
		code := watchErrorCode(err, "join_not_found")
		writeEvent(conn, JoinStatusEvent{Type: "join_status", Error: code})
		closeWithReason(conn, websocket.CloseNormalClosure, code)
		return
	}
	defer h.unwatchJoin(requestID, watcher)
	if !writeEvent(conn, JoinStatusEvent{Type: "join_status", Request: &current}) || terminalJoinStatus(current.Status) {
		closeWithReason(conn, websocket.CloseNormalClosure, "done")
		return
	}
	pushUntilDone(conn, r, watcher.events, func(event joinEvent) bool {
		if event.Gone {
			writeEvent(conn, JoinStatusEvent{Type: "join_status", Error: "room_unavailable"})
			closeWithReason(conn, websocket.CloseNormalClosure, "room_unavailable")
			return true
		}
		request := event.Request
		if !writeEvent(conn, JoinStatusEvent{Type: "join_status", Request: &request}) {
			return true
		}
		if terminalJoinStatus(request.Status) {
			closeWithReason(conn, websocket.CloseNormalClosure, "done")
			return true
		}
		return false
	})
}

// ServePendingEvents streams a room's pending join list to its host while the
// room is reserved and the host has no signaling socket yet (it replaces
// polling GET /rooms/{id}/join-requests). The first message must be
// {"type":"authenticate","participant_token":…}. When the room expires or is
// removed it sends error "room_unavailable" and closes.
func (h *Hub) ServePendingEvents(w http.ResponseWriter, r *http.Request, roomID string) {
	var auth pendingAuthMessage
	conn := readAuth(w, r, &auth, func() bool {
		return auth.Type == "authenticate" && strings.TrimSpace(auth.ParticipantToken) != ""
	})
	if conn == nil {
		return
	}
	defer conn.Close()
	current, watcher, err := h.watchPending(roomID, auth.ParticipantToken)
	if err != nil {
		code := watchErrorCode(err, "room_unavailable")
		writeEvent(conn, PendingListEvent{Type: "join_requests", Requests: []JoinRequest{}, Error: code})
		closeWithReason(conn, websocket.CloseNormalClosure, code)
		return
	}
	defer h.unwatchPending(roomID, watcher)
	if !writeEvent(conn, PendingListEvent{Type: "join_requests", Requests: current}) {
		return
	}
	pushUntilDone(conn, r, watcher.events, func(event pendingEvent) bool {
		if event.Gone {
			writeEvent(conn, PendingListEvent{Type: "join_requests", Requests: []JoinRequest{}, Error: "room_unavailable"})
			closeWithReason(conn, websocket.CloseNormalClosure, "room_unavailable")
			return true
		}
		return !writeEvent(conn, PendingListEvent{Type: "join_requests", Requests: event.Requests})
	})
}

func writeEvent(conn *websocket.Conn, event any) bool {
	if err := conn.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil {
		return false
	}
	return conn.WriteJSON(event) == nil
}
