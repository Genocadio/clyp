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
