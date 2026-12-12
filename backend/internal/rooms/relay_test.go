package rooms

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

func TestRoomRelayStreamsBetweenApprovedParticipants(t *testing.T) {
	now := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	hostTicket, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("IssueTicket(host) error = %v", err)
	}
	if _, err := hub.join(created.Room.ID, hostTicket.Token); err != nil {
		t.Fatalf("join(host) error = %v", err)
	}
	req, _, guestToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, req.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin() error = %v", err)
	}
	guestTicket, err := hub.IssueTicket(created.Room.ID, guestToken)
	if err != nil {
		t.Fatalf("IssueTicket(guest) error = %v", err)
	}
	guestPeer, err := hub.join(created.Room.ID, guestTicket.Token)
	if err != nil {
		t.Fatalf("join(guest) error = %v", err)
	}
	guestID := guestPeer.participantID

	payload := bytes.Repeat([]byte("clyp-relay-stream-test-0123456789"), 4096) // ~135 KiB

	var wg sync.WaitGroup
	wg.Add(2)

	upRec := httptest.NewRecorder()
	downRec := httptest.NewRecorder()

	go func() {
		defer wg.Done()
		upReq := httptest.NewRequest(http.MethodPut, "/v1/rooms/"+created.Room.ID+"/relay/tr_1?to="+guestID, bytes.NewReader(payload))
		upReq.ContentLength = int64(len(payload))
		hub.ServeRelayUpload(upRec, upReq, created.Room.ID, "tr_1", created.ParticipantToken)
	}()

	go func() {
		defer wg.Done()
		downReq := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+created.Room.ID+"/relay/tr_1", nil)
		hub.ServeRelayDownload(downRec, downReq, created.Room.ID, "tr_1", guestToken)
	}()

	wg.Wait()

	if upRec.Code != http.StatusNoContent {
		t.Fatalf("upload status = %d, want 204 (body=%q)", upRec.Code, upRec.Body.String())
	}
	if downRec.Code != http.StatusOK {
		t.Fatalf("download status = %d, want 200 (body=%q)", downRec.Code, downRec.Body.String())
	}
	if !bytes.Equal(downRec.Body.Bytes(), payload) {
		t.Fatalf("relayed payload mismatch: got %d bytes, want %d bytes", downRec.Body.Len(), len(payload))
	}
}
