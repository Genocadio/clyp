package rooms

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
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
	wantRange := "bytes " + strconv.Itoa(offset) + "-" + strconv.Itoa(len(payload)-1) + "/" + strconv.Itoa(len(payload))
	if got := downRec.Header().Get("Content-Range"); got != wantRange {
		t.Fatalf("Content-Range = %q, want %q", got, wantRange)
	}
}

func TestRoomRelayRejectsMismatchedOffset(t *testing.T) {
	setup := newRelayTestRoom(t)

	// The sender is held open with a pipe so the window holds a known number of
	// bytes. A download offset past those bytes must be refused, not served.
	body, writer := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		url := "/v1/rooms/" + setup.roomID + "/relay/tr_mismatch?to=" + setup.guestID
		upReq := httptest.NewRequest(http.MethodPut, url, body).WithContext(ctx)
		upReq.ContentLength = 4096
		setup.hub.ServeRelayUpload(httptest.NewRecorder(), upReq, setup.roomID, "tr_mismatch", setup.hostToken)
	}()

	if _, err := writer.Write(bytes.Repeat([]byte("a"), 128)); err != nil {
		t.Fatalf("write relay body: %v", err)
	}

	downRec := httptest.NewRecorder()
	downReq := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+setup.roomID+"/relay/tr_mismatch?offset=512", nil)
	setup.hub.ServeRelayDownload(downRec, downReq, setup.roomID, "tr_mismatch", setup.guestToken)
	if downRec.Code != http.StatusConflict {
		t.Fatalf("download status = %d, want 409 (body=%q)", downRec.Code, downRec.Body.String())
	}
	_ = writer.Close()
	cancel()
	wg.Wait()
}

// newRelayServer serves the relay handlers over real HTTP so a test can drop a
// connection in the middle of a stream.
func newRelayServer(t *testing.T, setup relayTestRoom) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/up":
			setup.hub.ServeRelayUpload(w, r, setup.roomID, "tr_drop", setup.hostToken)
		case "/down":
			setup.hub.ServeRelayDownload(w, r, setup.roomID, "tr_drop", setup.guestToken)
		case "/status":
			setup.hub.ServeRelayStatus(w, r, setup.roomID, "tr_drop", setup.guestToken)
		default:
			http.NotFound(w, r)
		}
	}))
}

func relayGet(t *testing.T, url, token string) *http.Response {
	t.Helper()
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest(GET) error = %v", err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s error = %v", url, err)
	}
	return resp
}

func readRelayStatus(t *testing.T, serverURL string, setup relayTestRoom) RelayStatus {
	t.Helper()
	resp := relayGet(t, serverURL+"/status", setup.guestToken)
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status code = %d, want 200", resp.StatusCode)
	}
	var status RelayStatus
	if err := json.NewDecoder(resp.Body).Decode(&status); err != nil {
		t.Fatalf("status decode error = %v", err)
	}
	return status
}

// TestRoomRelayResumesAfterReaderDrops checks that a receiver that loses its
// stream in the middle can rejoin at the server's live offset and finish.
func TestRoomRelayResumesAfterReaderDrops(t *testing.T) {
	setup := newRelayTestRoom(t)
	// The payload is much larger than any socket buffer. A dropped reader must
	// not let the sender finish and retire the stream before the resume check.
	payload := bytes.Repeat([]byte("clyp-relay-rejoin-test-0123456789"), 600000) // ~20 MiB
	server := newRelayServer(t, setup)
	defer server.Close()

	upErr := make(chan error, 1)
	go func() {
		req, err := http.NewRequest(http.MethodPut,
			server.URL+"/up?to="+setup.guestID+"&size="+strconv.Itoa(len(payload)), bytes.NewReader(payload))
		if err != nil {
			upErr <- err
			return
		}
		req.ContentLength = int64(len(payload))
		req.Header.Set("Authorization", "Bearer "+setup.hostToken)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			upErr <- err
			return
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNoContent {
			upErr <- fmt.Errorf("upload status = %d", resp.StatusCode)
			return
		}
		upErr <- nil
	}()

	// First reader takes part of the stream, then drops.
	firstCtx, cancelFirst := context.WithCancel(context.Background())
	defer cancelFirst()
	firstReq, err := http.NewRequestWithContext(firstCtx, http.MethodGet, server.URL+"/down?offset=0", nil)
	if err != nil {
		t.Fatalf("first download request error = %v", err)
	}
	firstReq.Header.Set("Authorization", "Bearer "+setup.guestToken)
	first, err := http.DefaultClient.Do(firstReq)
	if err != nil {
		t.Fatalf("first download error = %v", err)
	}
	if first.StatusCode != http.StatusOK {
		t.Fatalf("first download status = %d, want 200", first.StatusCode)
	}
	const takeBytes = 100 << 10
	head := make([]byte, takeBytes)
	if _, err := io.ReadFull(first.Body, head); err != nil {
		t.Fatalf("read first part error = %v", err)
	}
	cancelFirst()
	first.Body.Close()

	// Wait for the dropped reader to let go, then rejoin at the live offset.
	var status RelayStatus
	deadline := time.Now().Add(10 * time.Second)
	for {
		status = readRelayStatus(t, server.URL, setup)
		if status.Status == "waiting" && status.Offset >= takeBytes {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("relay did not release the dropped reader: %+v", status)
		}
		time.Sleep(20 * time.Millisecond)
	}

	var resumed *http.Response
	for attempt := 0; attempt < 100; attempt++ {
		resumed = relayGet(t, server.URL+"/down?offset="+strconv.FormatInt(status.Offset, 10), setup.guestToken)
		if resumed.StatusCode != http.StatusConflict {
			break
		}
		resumed.Body.Close()
		time.Sleep(20 * time.Millisecond)
	}
	if resumed.StatusCode != http.StatusPartialContent {
		t.Fatalf("resumed download status = %d, want 206", resumed.StatusCode)
	}
	rest, err := io.ReadAll(resumed.Body)
	resumed.Body.Close()
	if err != nil {
		t.Fatalf("read resumed body error = %v", err)
	}
	if !bytes.Equal(rest, payload[status.Offset:]) {
		t.Fatalf("resumed bytes mismatch: got %d bytes at offset %d, want %d", len(rest), status.Offset, len(payload)-int(status.Offset))
	}
	if err := <-upErr; err != nil {
		t.Fatalf("upload error = %v", err)
	}
}

// TestRoomRelayDrainsWhenReceiverHasWholeFile checks that a receiver that
// already holds the file makes the sender finish without buffering.
func TestRoomRelayDrainsWhenReceiverHasWholeFile(t *testing.T) {
	setup := newRelayTestRoom(t)
	payload := bytes.Repeat([]byte("clyp-relay-duplicate-test-0123"), 8192)
	// The receiver says it already holds every byte.
	totalSize := strconv.Itoa(len(payload))

	var wg sync.WaitGroup
	wg.Add(2)
	upRec := httptest.NewRecorder()
	downRec := httptest.NewRecorder()

	go func() {
		defer wg.Done()
		url := "/v1/rooms/" + setup.roomID + "/relay/tr_dupe?to=" + setup.guestID + "&size=" + totalSize
		upReq := httptest.NewRequest(http.MethodPut, url, bytes.NewReader(payload))
		upReq.ContentLength = int64(len(payload))
		setup.hub.ServeRelayUpload(upRec, upReq, setup.roomID, "tr_dupe", setup.hostToken)
	}()

	go func() {
		defer wg.Done()
		downReq := httptest.NewRequest(http.MethodGet,
			"/v1/rooms/"+setup.roomID+"/relay/tr_dupe?offset="+totalSize, nil)
		setup.hub.ServeRelayDownload(downRec, downReq, setup.roomID, "tr_dupe", setup.guestToken)
	}()

	wg.Wait()
	if upRec.Code != http.StatusNoContent {
		t.Fatalf("upload status = %d, want 204", upRec.Code)
	}
	if downRec.Code != http.StatusOK {
		t.Fatalf("download status = %d, want 200 (body=%q)", downRec.Code, downRec.Body.String())
	}
	if downRec.Body.Len() != 0 {
		t.Fatalf("download body = %d bytes, want 0", downRec.Body.Len())
	}
}
