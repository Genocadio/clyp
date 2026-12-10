package signaling

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"clyp.app/backend/internal/transfers"
)

func TestWebSocketRelaysOfferAnswerAndConnectionStatus(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteHybrid)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.hub.ServeSignal(w, r, fixture.session.ID, func(context.Context, Principal) error {
			return nil
		})
	}))
	defer server.Close()

	sender := dialParticipant(t, server.URL, fixture.sender.Token)
	defer sender.Close()
	readPeerStatus(t, sender)

	recipient := dialParticipant(t, server.URL, fixture.receiver.Token)
	defer recipient.Close()
	readPeerStatus(t, recipient)
	readPeerStatus(t, recipient)
	readPeerStatus(t, sender)

	if err := sender.WriteJSON(Message{Type: "offer", SDP: "sender-offer"}); err != nil {
		t.Fatalf("send offer: %v", err)
	}
	if got := readMessage(t, recipient); got.Type != "offer" || got.SDP != "sender-offer" {
		t.Fatalf("recipient message = %+v, want sender offer", got)
	}
	if err := recipient.WriteJSON(Message{Type: "answer", SDP: "recipient-answer"}); err != nil {
		t.Fatalf("send answer: %v", err)
	}
	if got := readMessage(t, sender); got.Type != "answer" || got.SDP != "recipient-answer" {
		t.Fatalf("sender message = %+v, want recipient answer", got)
	}

	if err := sender.WriteJSON(Message{Type: "transport_connected"}); err != nil {
		t.Fatalf("send sender connection state: %v", err)
	}
	if err := recipient.WriteJSON(Message{Type: "transport_connected"}); err != nil {
		t.Fatalf("send recipient connection state: %v", err)
	}
	if got := readUntilType(t, sender, "transfer_status"); got.Status != string(transfers.StateConnected) {
		t.Fatalf("sender status = %+v, want connected", got)
	}
	if got := readUntilType(t, recipient, "transfer_status"); got.Status != string(transfers.StateConnected) {
		t.Fatalf("recipient status = %+v, want connected", got)
	}
	if session, err := fixture.hub.Session(fixture.session.ID); err != nil || session.State != transfers.StateConnected {
		t.Fatalf("session = %q, %v; want connected", session.State, err)
	}
}

func TestWebSocketRevalidatesCapabilityAndRejectsCrossOrigin(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	var authorized atomic.Bool
	authorized.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.hub.ServeSignal(w, r, fixture.session.ID, func(context.Context, Principal) error {
			if !authorized.Load() {
				return ErrUnauthenticated
			}
			return nil
		})
	}))
	defer server.Close()

	dialer := websocket.Dialer{}
	header := http.Header{"Origin": []string{"https://untrusted.example"}}
	if _, response, err := dialer.Dial(websocketURL(server.URL), header); err == nil {
		t.Fatal("cross-origin WebSocket unexpectedly connected")
	} else if response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin response = %#v, error = %v; want HTTP 403", response, err)
	}

	conn := dialParticipant(t, server.URL, fixture.sender.Token)
	defer conn.Close()
	readPeerStatus(t, conn)
	authorized.Store(false)
	if err := conn.WriteJSON(Message{Type: "transport_connected"}); err != nil {
		t.Fatalf("send after revocation: %v", err)
	}
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var closeErr *websocket.CloseError
		if !errors.As(err, &closeErr) || closeErr.Code != websocket.ClosePolicyViolation {
			t.Fatalf("read after revocation error = %v, want policy close", err)
		}
		break
	}
}

func TestWebSocketReportsValidationDependencyFailure(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.hub.ServeSignal(w, r, fixture.session.ID, func(context.Context, Principal) error {
			return ErrValidationUnavailable
		})
	}))
	defer server.Close()

	conn := dialParticipant(t, server.URL, fixture.sender.Token)
	defer conn.Close()
	_, _, err := conn.ReadMessage()
	var closeErr *websocket.CloseError
	if !errors.As(err, &closeErr) || closeErr.Code != websocket.CloseInternalServerErr {
		t.Fatalf("read error = %v, want internal-server close", err)
	}
}

func TestWebSocketClosesOversizedMessage(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fixture.hub.ServeSignal(w, r, fixture.session.ID, func(context.Context, Principal) error {
			return nil
		})
	}))
	defer server.Close()

	conn := dialParticipant(t, server.URL, fixture.sender.Token)
	defer conn.Close()
	if err := conn.WriteMessage(websocket.TextMessage, make([]byte, maxWebSocketMessage+1)); err != nil {
		t.Fatalf("write oversized message: %v", err)
	}
	for {
		_, _, err := conn.ReadMessage()
		if err == nil {
			continue
		}
		var closeErr *websocket.CloseError
		if !errors.As(err, &closeErr) || closeErr.Code != websocket.CloseMessageTooBig {
			t.Fatalf("read error = %v, want message-too-big close", err)
		}
		break
	}
}

func dialParticipant(t *testing.T, serverURL, ticket string) *websocket.Conn {
	t.Helper()
	conn, _, err := websocket.DefaultDialer.Dial(websocketURL(serverURL), nil)
	if err != nil {
		t.Fatalf("dial WebSocket: %v", err)
	}
	if err := conn.WriteJSON(authMessage{Type: "authenticate", Ticket: ticket}); err != nil {
		conn.Close()
		t.Fatalf("send ticket authentication: %v", err)
	}
	return conn
}

func websocketURL(serverURL string) string {
	return "ws" + strings.TrimPrefix(serverURL, "http")
}

func readPeerStatus(t *testing.T, conn *websocket.Conn) {
	t.Helper()
	message := readMessage(t, conn)
	if message.Type != "peer_status" || message.Status != "joined" {
		t.Fatalf("peer status = %+v, want joined", message)
	}
}

func readMessage(t *testing.T, conn *websocket.Conn) Message {
	t.Helper()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatalf("set read deadline: %v", err)
	}
	var message Message
	if err := conn.ReadJSON(&message); err != nil {
		t.Fatalf("read signaling message: %v", err)
	}
	return message
}

func readUntilType(t *testing.T, conn *websocket.Conn, messageType string) Message {
	t.Helper()
	for {
		message := readMessage(t, conn)
		if message.Type == messageType {
			return message
		}
	}
}
