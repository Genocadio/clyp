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

type joinEventsHarness struct {
	t       *testing.T
	hub     *Hub
	created Created
	server  *httptest.Server
}

func newJoinEventsHarness(t *testing.T) *joinEventsHarness {
	t.Helper()
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/events/{id}", func(w http.ResponseWriter, r *http.Request) {
		hub.ServeJoinEvents(w, r, r.PathValue("id"))
	})
	mux.HandleFunc("/signal", func(w http.ResponseWriter, r *http.Request) {
		hub.ServeSignal(w, r, created.Room.ID)
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &joinEventsHarness{t: t, hub: hub, created: created, server: server}
}

func (h *joinEventsHarness) dial(path string, first any) *websocket.Conn {
	h.t.Helper()
	header := http.Header{"Origin": []string{"http://localhost:3000"}}
	conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.server.URL, "http")+path, header)
	if err != nil {
		h.t.Fatalf("dial %s: %v", path, err)
	}
	h.t.Cleanup(func() { conn.Close() })
	if err := conn.WriteJSON(first); err != nil {
		h.t.Fatalf("write auth: %v", err)
	}
	_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	return conn
}

// connectHost attaches the host's signaling socket (deciding requires it) and
// consumes its first pending-list push.
func (h *joinEventsHarness) connectHost() *websocket.Conn {
	h.t.Helper()
	ticket, err := h.hub.IssueTicket(h.created.Room.ID, h.created.ParticipantToken)
	if err != nil {
		h.t.Fatalf("IssueTicket() error = %v", err)
	}
	host := h.dial("/signal", authMessage{Type: "authenticate", Ticket: ticket.Token})
	if pending := readPending(h.t, host); len(pending) != 0 {
		h.t.Fatalf("pending on attach = %v, want none", pending)
	}
	return host
}

func readJoinEvent(t *testing.T, conn *websocket.Conn) JoinStatusEvent {
	t.Helper()
	var event JoinStatusEvent
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatalf("read join event: %v", err)
	}
	return event
}

// readPending returns the next pending-list push on a signaling socket.
func readPending(t *testing.T, conn *websocket.Conn) []JoinRequest {
	t.Helper()
	for {
		var message Message
		if err := conn.ReadJSON(&message); err != nil {
			t.Fatalf("read signaling message: %v", err)
		}
		if message.Type == "join_requests" {
			return message.Requests
		}
	}
}

func TestJoinEventsPushApprovalAndPendingList(t *testing.T) {
	h := newJoinEventsHarness(t)
	host := h.connectHost()
	request, statusToken, _, err := h.hub.RequestJoin(h.created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if request.Status != "pending" {
		t.Fatalf("request status = %s, want pending", request.Status)
	}
	// The host hears of the new request without asking.
	if pending := readPending(t, host); len(pending) != 1 || pending[0].ID != request.ID {
		t.Fatalf("pushed pending = %v, want %s", pending, request.ID)
	}

	joiner := h.dial("/events/"+request.ID, joinAuthMessage{Type: "authenticate", StatusToken: statusToken})
	if event := readJoinEvent(t, joiner); event.Request == nil || event.Request.Status != "pending" {
		t.Fatalf("first event = %#v, want pending", event)
	}
	if _, err := h.hub.DecideJoin(h.created.Room.ID, request.ID, h.created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin() error = %v", err)
	}
	if event := readJoinEvent(t, joiner); event.Request == nil || event.Request.Status != "approved" {
		t.Fatalf("pushed event = %#v, want approved", event)
	}
	// Final status: the server closes the socket.
	if _, _, err := joiner.ReadMessage(); err == nil {
		t.Fatal("socket still open after a final status")
	}
	if pending := readPending(t, host); len(pending) != 0 {
		t.Fatalf("pending after approval = %v, want none", pending)
	}
}

func TestJoinEventsReportsRejectionAndAuthErrors(t *testing.T) {
	h := newJoinEventsHarness(t)
	h.connectHost()
	request, statusToken, _, err := h.hub.RequestJoin(h.created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}

	wrong := h.dial("/events/"+request.ID, joinAuthMessage{Type: "authenticate", StatusToken: "not-the-token"})
	if event := readJoinEvent(t, wrong); event.Error != "forbidden" || event.Request != nil {
		t.Fatalf("wrong token event = %#v", event)
	}
	unknown := h.dial("/events/jrn_unknown", joinAuthMessage{Type: "authenticate", StatusToken: statusToken})
	if event := readJoinEvent(t, unknown); event.Error != "join_not_found" {
		t.Fatalf("unknown request event = %#v", event)
	}

	joiner := h.dial("/events/"+request.ID, joinAuthMessage{Type: "authenticate", StatusToken: statusToken})
	if event := readJoinEvent(t, joiner); event.Request == nil || event.Request.Status != "pending" {
		t.Fatalf("first event = %#v, want pending", event)
	}
	if _, err := h.hub.DecideJoin(h.created.Room.ID, request.ID, h.created.ParticipantToken, false); err != nil {
		t.Fatalf("DecideJoin(reject) error = %v", err)
	}
	if event := readJoinEvent(t, joiner); event.Request == nil || event.Request.Status != "rejected" {
		t.Fatalf("pushed event = %#v, want rejected", event)
	}
}

func TestJoinEventsReportsRoomGone(t *testing.T) {
	h := newJoinEventsHarness(t)
	request, statusToken, _, err := h.hub.RequestJoin(h.created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	joiner := h.dial("/events/"+request.ID, joinAuthMessage{Type: "authenticate", StatusToken: statusToken})
	if event := readJoinEvent(t, joiner); event.Request == nil || event.Request.Status != "pending" {
		t.Fatalf("first event = %#v, want pending", event)
	}
	h.hub.mu.Lock()
	h.hub.deleteRoomLocked(h.created.Room.ID, h.hub.rooms[h.created.Room.ID])
	h.hub.mu.Unlock()
	if event := readJoinEvent(t, joiner); event.Error != "room_unavailable" {
		t.Fatalf("event after room removal = %#v, want room_unavailable", event)
	}
}

func TestJoinEventsRequireAuthenticationFirst(t *testing.T) {
	h := newJoinEventsHarness(t)
	conn := h.dial("/events/jrn_x", map[string]string{"type": "hello"})
	if _, _, err := conn.ReadMessage(); err == nil {
		t.Fatal("socket accepted a non-authenticate first message")
	}
}

func TestClientsCannotSendPendingLists(t *testing.T) {
	hub := NewHub(nil)
	created, _ := hub.Create(context.Background())
	_, _ = hub.Activate(created.Room.ID, created.ParticipantToken)
	p := &peer{roomID: created.Room.ID, participantID: created.ParticipantID}
	if err := hub.forward(p, Message{Type: "offer", To: "x", SDP: "v=0", Requests: []JoinRequest{{ID: "forged"}}}); err == nil {
		t.Fatal("forward accepted a client-sent pending list")
	}
}

func newReservedHarness(t *testing.T) *joinEventsHarness {
	t.Helper()
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/pending/{id}", func(w http.ResponseWriter, r *http.Request) {
		hub.ServePendingEvents(w, r, r.PathValue("id"))
	})
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	return &joinEventsHarness{t: t, hub: hub, created: created, server: server}
}

func readPendingEvent(t *testing.T, conn *websocket.Conn) PendingListEvent {
	t.Helper()
	var event PendingListEvent
	if err := conn.ReadJSON(&event); err != nil {
		t.Fatalf("read pending event: %v", err)
	}
	return event
}

func TestPendingEventsPushToReservingHost(t *testing.T) {
	h := newReservedHarness(t)
	host := h.dial("/pending/"+h.created.Room.ID, pendingAuthMessage{Type: "authenticate", ParticipantToken: h.created.ParticipantToken})
	if event := readPendingEvent(t, host); event.Error != "" || len(event.Requests) != 0 {
		t.Fatalf("first event = %#v, want empty list", event)
	}
	request, _, _, err := h.hub.RequestJoin(h.created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if event := readPendingEvent(t, host); len(event.Requests) != 1 || event.Requests[0].ID != request.ID {
		t.Fatalf("pushed event = %#v, want the new request", event)
	}
	if _, err := h.hub.DecideJoin(h.created.Room.ID, request.ID, h.created.ParticipantToken, false); err != nil {
		t.Fatalf("DecideJoin() error = %v", err)
	}
	if event := readPendingEvent(t, host); len(event.Requests) != 0 || event.Error != "" {
		t.Fatalf("event after rejection = %#v, want empty list", event)
	}
}

func TestPendingEventsRejectOthersAndUnknownRooms(t *testing.T) {
	h := newReservedHarness(t)
	_, _, guestToken, err := h.hub.RequestJoin(h.created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	for _, token := range []string{"wrong", guestToken} {
		conn := h.dial("/pending/"+h.created.Room.ID, pendingAuthMessage{Type: "authenticate", ParticipantToken: token})
		if event := readPendingEvent(t, conn); event.Error != "forbidden" || len(event.Requests) != 0 {
			t.Fatalf("event for non-host token = %#v, want forbidden", event)
		}
	}
	conn := h.dial("/pending/rom_unknown", pendingAuthMessage{Type: "authenticate", ParticipantToken: h.created.ParticipantToken})
	if event := readPendingEvent(t, conn); event.Error != "room_unavailable" {
		t.Fatalf("unknown room event = %#v", event)
	}
	bad := h.dial("/pending/"+h.created.Room.ID, map[string]string{"type": "authenticate", "status_token": "x"})
	if _, _, err := bad.ReadMessage(); err == nil {
		t.Fatal("socket accepted a first message without a participant token")
	}
}

func TestPendingEventsReportExpiryWithoutOtherActivity(t *testing.T) {
	h := newReservedHarness(t)
	h.hub.mu.Lock()
	h.hub.rooms[h.created.Room.ID].room.ExpiresAt = time.Now().Add(150 * time.Millisecond)
	h.hub.mu.Unlock()
	host := h.dial("/pending/"+h.created.Room.ID, pendingAuthMessage{Type: "authenticate", ParticipantToken: h.created.ParticipantToken})
	if event := readPendingEvent(t, host); event.Error != "" {
		t.Fatalf("first event = %#v", event)
	}
	// Nothing else touches the hub: the expiry timer alone must notice.
	if event := readPendingEvent(t, host); event.Error != "room_unavailable" {
		t.Fatalf("event at expiry = %#v, want room_unavailable", event)
	}
}

func TestPendingEventsReportClosedRoom(t *testing.T) {
	h := newReservedHarness(t)
	host := h.dial("/pending/"+h.created.Room.ID, pendingAuthMessage{Type: "authenticate", ParticipantToken: h.created.ParticipantToken})
	readPendingEvent(t, host)
	h.hub.mu.Lock()
	h.hub.deleteRoomLocked(h.created.Room.ID, h.hub.rooms[h.created.Room.ID])
	h.hub.mu.Unlock()
	if event := readPendingEvent(t, host); event.Error != "room_unavailable" {
		t.Fatalf("event after close = %#v, want room_unavailable", event)
	}
	// The handler unregisters its watcher as it returns.
	deadline := time.Now().Add(2 * time.Second)
	for {
		h.hub.mu.Lock()
		left := len(h.hub.pendingWatchers)
		h.hub.mu.Unlock()
		if left == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d pending watchers left after the room closed", left)
		}
		time.Sleep(10 * time.Millisecond)
	}
}
