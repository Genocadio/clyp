package rooms

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWebSocketAuthenticatesAndRoutesToSelectedPeer(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeSignal(w, r, created.Room.ID)
	}))
	defer server.Close()
	dial := func(token string) (*websocket.Conn, error) {
		header := http.Header{"Origin": []string{"http://localhost:3000"}}
		connection, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), header)
		if err != nil {
			return nil, err
		}
		if err := connection.WriteJSON(authMessage{Type: "authenticate", Ticket: token}); err != nil {
			connection.Close()
			return nil, err
		}
		return connection, nil
	}
	hostTicket, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("IssueTicket(host) error = %v", err)
	}
	host, err := dial(hostTicket.Token)
	if err != nil {
		t.Fatalf("dial(host) error = %v", err)
	}
	defer host.Close()
	var hostJoined Message
	if err := readSignal(host, &hostJoined); err != nil || hostJoined.ParticipantID != created.ParticipantID {
		t.Fatalf("host joined message = %#v, %v", hostJoined, err)
	}

	request, _, participantToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, request.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin() error = %v", err)
	}
	participantTicket, err := hub.IssueTicket(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("IssueTicket(participant) error = %v", err)
	}
	participant, err := dial(participantTicket.Token)
	if err != nil {
		t.Fatalf("dial(participant) error = %v", err)
	}
	defer participant.Close()
	var self, hostStatus Message
	if err := readSignal(participant, &self); err != nil || self.Status != "joined" {
		t.Fatalf("participant self status = %#v, %v", self, err)
	}
	if err := readSignal(participant, &hostStatus); err != nil || hostStatus.ParticipantID != created.ParticipantID {
		t.Fatalf("participant host status = %#v, %v", hostStatus, err)
	}
	if err := host.WriteJSON(Message{Type: "offer", To: self.ParticipantID, SDP: "v=0"}); err != nil {
		t.Fatalf("write offer = %v", err)
	}
	var offer Message
	if err := readSignal(participant, &offer); err != nil {
		t.Fatalf("read relayed offer = %v", err)
	}
	if offer.From != created.ParticipantID || offer.To != self.ParticipantID || offer.SDP != "v=0" {
		t.Fatalf("relayed offer = %#v", offer)
	}
}

func TestWebSocketRejectsCrossOriginAndConsumesTicketOnce(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.ServeSignal(w, r, created.Room.ID)
	}))
	defer server.Close()
	ticket, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("IssueTicket() error = %v", err)
	}
	badOrigin := http.Header{"Origin": []string{"https://untrusted.example"}}
	if _, response, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), badOrigin); err == nil || response == nil || response.StatusCode != http.StatusForbidden {
		t.Fatalf("cross-origin connection error=%v response=%v", err, response)
	}

	goodOrigin := http.Header{"Origin": []string{server.URL}}
	connection, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), goodOrigin)
	if err != nil {
		t.Fatalf("dial room socket = %v", err)
	}
	if err := connection.WriteJSON(authMessage{Type: "authenticate", Ticket: ticket.Token}); err != nil {
		t.Fatalf("authenticate = %v", err)
	}
	_ = connection.SetReadDeadline(time.Now().Add(time.Second))
	var joined Message
	if err := readSignal(connection, &joined); err != nil {
		t.Fatalf("read self status = %v", err)
	}
	replayed, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), goodOrigin)
	if err != nil {
		t.Fatalf("dial ticket replay = %v", err)
	}
	if err := replayed.WriteJSON(authMessage{Type: "authenticate", Ticket: ticket.Token}); err != nil {
		t.Fatalf("write replay authentication = %v", err)
	}
	_ = replayed.SetReadDeadline(time.Now().Add(time.Second))
	if _, _, err := replayed.ReadMessage(); err == nil {
		t.Fatal("consumed ticket established a second WebSocket connection")
	}
	replayed.Close()
	connection.Close()
}

// readSignal reads the next message that is not a pending-list push.
func readSignal(conn *websocket.Conn, message *Message) error {
	for {
		*message = Message{}
		if err := conn.ReadJSON(message); err != nil {
			return err
		}
		if message.Type != "join_requests" {
			return nil
		}
	}
}
