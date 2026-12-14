package rooms

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

type relayTestRoom struct {
	hub        *Hub
	roomID     string
	hostToken  string
	guestID    string
	guestToken string
}

func newRelayTestRoom(t *testing.T) relayTestRoom {
	t.Helper()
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
	return relayTestRoom{hub: hub, roomID: created.Room.ID, hostToken: created.ParticipantToken, guestID: guestPeer.participantID, guestToken: guestToken}
}

func TestRoomRelayStreamsBetweenApprovedParticipants(t *testing.T) {
	setup := newRelayTestRoom(t)
	hub, roomID := setup.hub, setup.roomID
	hostToken, guestID, guestToken := setup.hostToken, setup.guestID, setup.guestToken
	payload := bytes.Repeat([]byte("clyp-relay-stream-test-0123456789"), 4096) // ~135 KiB

	var wg sync.WaitGroup
	wg.Add(2)

	upRec := httptest.NewRecorder()
	downRec := httptest.NewRecorder()

	go func() {
		defer wg.Done()
		upReq := httptest.NewRequest(http.MethodPut, "/v1/rooms/"+roomID+"/relay/tr_1?to="+guestID, bytes.NewReader(payload))
		upReq.ContentLength = int64(len(payload))
		hub.ServeRelayUpload(upRec, upReq, roomID, "tr_1", hostToken)
	}()

	go func() {
		defer wg.Done()
		downReq := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+roomID+"/relay/tr_1", nil)
		hub.ServeRelayDownload(downRec, downReq, roomID, "tr_1", guestToken)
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

func TestRoomRelayResumesAtMatchingOffset(t *testing.T) {
	setup := newRelayTestRoom(t)
	payload := bytes.Repeat([]byte("clyp-relay-resume-test-0123456789"), 4096)
	const offset = 1024
	remaining := payload[offset:]

	var wg sync.WaitGroup
	wg.Add(2)
	upRec := httptest.NewRecorder()
	downRec := httptest.NewRecorder()

	go func() {
		defer wg.Done()
		url := "/v1/rooms/" + setup.roomID + "/relay/tr_resume?to=" + setup.guestID +
			"&offset=" + strconv.Itoa(offset) + "&size=" + strconv.Itoa(len(remaining))
		upReq := httptest.NewRequest(http.MethodPut, url, bytes.NewReader(remaining))
		upReq.ContentLength = int64(len(remaining))
		setup.hub.ServeRelayUpload(upRec, upReq, setup.roomID, "tr_resume", setup.hostToken)
	}()

	go func() {
		defer wg.Done()
		downReq := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+setup.roomID+"/relay/tr_resume?offset="+strconv.Itoa(offset), nil)
		setup.hub.ServeRelayDownload(downRec, downReq, setup.roomID, "tr_resume", setup.guestToken)
	}()

	wg.Wait()

	if upRec.Code != http.StatusNoContent {
		t.Fatalf("upload status = %d, want 204 (body=%q)", upRec.Code, upRec.Body.String())
	}
	if downRec.Code != http.StatusPartialContent {
		t.Fatalf("download status = %d, want 206 (body=%q)", downRec.Code, downRec.Body.String())
	}
	if !bytes.Equal(downRec.Body.Bytes(), remaining) {
		t.Fatalf("resumed payload mismatch: got %d bytes, want %d bytes", downRec.Body.Len(), len(remaining))
	}
	wantRange := "bytes " + strconv.Itoa(offset) + "-" + strconv.Itoa(len(payload)-1) + "/*"
	if got := downRec.Header().Get("Content-Range"); got != wantRange {
		t.Fatalf("Content-Range = %q, want %q", got, wantRange)
	}
}

func TestRoomRelayRejectsMismatchedOffset(t *testing.T) {
	setup := newRelayTestRoom(t)
	payload := bytes.Repeat([]byte("clyp-relay-offset-test-0123456789"), 1024)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		url := "/v1/rooms/" + setup.roomID + "/relay/tr_mismatch?to=" + setup.guestID
		upReq := httptest.NewRequest(http.MethodPut, url, bytes.NewReader(payload)).WithContext(ctx)
		upReq.ContentLength = int64(len(payload))
		setup.hub.ServeRelayUpload(httptest.NewRecorder(), upReq, setup.roomID, "tr_mismatch", setup.hostToken)
	}()

	downRec := httptest.NewRecorder()
	downReq := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+setup.roomID+"/relay/tr_mismatch?offset=512", nil)
	setup.hub.ServeRelayDownload(downRec, downReq, setup.roomID, "tr_mismatch", setup.guestToken)
	if downRec.Code != http.StatusConflict {
		t.Fatalf("download status = %d, want 409 (body=%q)", downRec.Code, downRec.Body.String())
	}
	cancel()
	wg.Wait()
}
