package rooms

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"clyp.app/backend/internal/access"
)

func testRoomPINHash(t *testing.T, pin string) string {
	t.Helper()
	hash, err := access.HashPIN(pin, access.PINParams{
		Memory: 8 * 1024, Time: 1, Parallelism: 1, SaltLength: 8, KeyLength: 16,
	})
	if err != nil {
		t.Fatalf("HashPIN() error = %v", err)
	}
	return hash
}

func TestRoomJoinRequiresApprovalAndRelaysBetweenMultipleParticipants(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if len(created.Room.Code) != RoomCodeLength || trimCode(created.Room.Code) == "" {
		t.Fatalf("room code = %q, want six digits plus a valid check digit", created.Room.Code)
	}
	// A typo in the code (one digit off, or two swapped) never reaches a room.
	typo := []byte(created.Room.Code)
	typo[2] = '0' + (typo[2]-'0'+1)%10
	if _, _, _, err := hub.RequestJoin(string(typo), ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RequestJoin(typo) error = %v, want ErrNotFound", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}

	hostTicket, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("IssueTicket(host) error = %v", err)
	}
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}

	request, statusToken, participantToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if _, err := hub.IssueTicket(created.Room.ID, participantToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("IssueTicket(unapproved) error = %v, want ErrUnauthenticated", err)
	}
	pending, err := hub.ListPending(created.Room.ID, created.ParticipantToken)
	if err != nil || len(pending) != 1 || pending[0].ID != request.ID {
		t.Fatalf("ListPending() = %#v, %v", pending, err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, request.ID, participantToken, true); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("DecideJoin(unconnected requester) error = %v, want ErrUnauthenticated", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, request.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin(host) error = %v", err)
	}
	status, err := hub.GetJoinStatus(request.ID, statusToken)
	if err != nil || status.Status != "approved" {
		t.Fatalf("GetJoinStatus() = %#v, %v", status, err)
	}

	participantTicket, err := hub.IssueTicket(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("IssueTicket(joined participant) error = %v", err)
	}
	participant, err := hub.join(created.Room.ID, participantTicket.Token)
	if err != nil {
		t.Fatalf("join(participant) error = %v", err)
	}
	for len(host.participant.outbound) > 0 {
		<-host.participant.outbound
	}
	for len(participant.participant.outbound) > 0 {
		<-participant.participant.outbound
	}
	message := Message{Type: "offer", To: participant.participantID, SDP: "v=0"}
	if err := hub.forward(host, message); err != nil {
		t.Fatalf("forward(host to participant) error = %v", err)
	}
	if got := <-participant.participant.outbound; got.Type != "offer" || got.From != host.participantID {
		t.Fatalf("participant received %#v", got)
	}
	message = Message{Type: "answer", To: host.participantID, SDP: "v=0"}
	if err := hub.forward(participant, message); err != nil {
		t.Fatalf("forward(participant to host) error = %v", err)
	}
	if got := <-host.participant.outbound; got.Type != "answer" || got.From != participant.participantID {
		t.Fatalf("host received %#v", got)
	}
	if err := hub.forward(host, Message{Type: "offer", To: participant.participantID, From: "forged", SDP: "v=0"}); !errors.Is(err, ErrInvalidSignal) {
		t.Fatalf("forward(spoofed sender) error = %v, want ErrInvalidSignal", err)
	}

	// End-to-end key exchange and DTLS binding pass through untouched.
	key := "BL" + strings.Repeat("A", 85)
	if err := hub.forward(host, Message{Type: "key", To: participant.participantID, Key: key}); err != nil {
		t.Fatalf("forward(key) error = %v", err)
	}
	if got := <-participant.participant.outbound; got.Type != "key" || got.Key != key || got.From != host.participantID {
		t.Fatalf("participant received %#v", got)
	}
	if err := hub.forward(host, Message{Type: "offer", To: participant.participantID, SDP: "v=0", Auth: "tag_-1"}); err != nil {
		t.Fatalf("forward(offer with auth) error = %v", err)
	}
	if got := <-participant.participant.outbound; got.Auth != "tag_-1" {
		t.Fatalf("participant received %#v", got)
	}
	sealed := &RelayMeta{TransferID: "transfer-1", Size: 10, Sealed: "c2VhbGVk"}
	if err := hub.forward(host, Message{Type: "relay_offer", To: participant.participantID, Relay: sealed}); err != nil {
		t.Fatalf("forward(sealed relay offer) error = %v", err)
	}
	<-participant.participant.outbound
	for name, bad := range map[string]Message{
		"empty key":          {Type: "key", To: participant.participantID},
		"long key":           {Type: "key", To: participant.participantID, Key: strings.Repeat("A", maxKeyChars+1)},
		"key with newline":   {Type: "key", To: participant.participantID, Key: "AAAA\nBBBB"},
		"key with sdp":       {Type: "key", To: participant.participantID, Key: key, SDP: "v=0"},
		"key on candidate":   {Type: "candidate", To: participant.participantID, Candidate: &ICECandidate{Candidate: "c"}, Key: key},
		"auth on candidate":  {Type: "candidate", To: participant.participantID, Candidate: &ICECandidate{Candidate: "c"}, Auth: "x"},
		"auth with bad char": {Type: "offer", To: participant.participantID, SDP: "v=0", Auth: "a+b"},
		"sealed too long": {Type: "relay_offer", To: participant.participantID,
			Relay: &RelayMeta{TransferID: "transfer-1", Sealed: strings.Repeat("A", maxSealedChars+1)}},
	} {
		if err := hub.forward(host, bad); !errors.Is(err, ErrInvalidSignal) {
			t.Errorf("forward(%s) error = %v, want ErrInvalidSignal", name, err)
		}
	}
}

func TestRoomHostCanRemoveConnectedParticipant(t *testing.T) {
	hub := NewHub(nil)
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
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}
	defer hub.detach(host)

	joinParticipant := func() (*peer, string) {
		t.Helper()
		request, _, token, err := hub.RequestJoin(created.Room.Code, "")
		if err != nil {
			t.Fatalf("RequestJoin() error = %v", err)
		}
		if _, err := hub.DecideJoin(created.Room.ID, request.ID, created.ParticipantToken, true); err != nil {
			t.Fatalf("DecideJoin() error = %v", err)
		}
		ticket, err := hub.IssueTicket(created.Room.ID, token)
		if err != nil {
			t.Fatalf("IssueTicket(participant) error = %v", err)
		}
		joined, err := hub.join(created.Room.ID, ticket.Token)
		if err != nil {
			t.Fatalf("join(participant) error = %v", err)
		}
		return joined, token
	}

	removed, removedToken := joinParticipant()
	defer hub.detach(removed)
	remaining, remainingToken := joinParticipant()
	defer hub.detach(remaining)

	for len(removed.participant.outbound) > 0 {
		<-removed.participant.outbound
	}
	for len(host.participant.outbound) > 0 {
		<-host.participant.outbound
	}
	for len(remaining.participant.outbound) > 0 {
		<-remaining.participant.outbound
	}

	if err := hub.RemoveParticipant(created.Room.ID, remainingToken, removed.participantID); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("RemoveParticipant(non-host) error = %v, want ErrUnauthenticated", err)
	}
	if err := hub.RemoveParticipant(created.Room.ID, created.ParticipantToken, host.participantID); !errors.Is(err, ErrPeerUnavailable) {
		t.Fatalf("RemoveParticipant(host) error = %v, want ErrPeerUnavailable", err)
	}
	if err := hub.RemoveParticipant(created.Room.ID, created.ParticipantToken, removed.participantID); err != nil {
		t.Fatalf("RemoveParticipant(host) error = %v", err)
	}
	if got := <-removed.participant.outbound; got.Type != "peer_status" || got.Status != "removed" || got.ParticipantID != removed.participantID {
		t.Fatalf("removed participant received %#v", got)
	}
	if got := <-remaining.participant.outbound; got.Type != "peer_status" || got.Status != "disconnected" || got.ParticipantID != removed.participantID {
		t.Fatalf("remaining participant received %#v", got)
	}
	if _, err := hub.IssueTicket(created.Room.ID, removedToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("IssueTicket(removed participant) error = %v, want ErrUnauthenticated", err)
	}
	participants, err := hub.ListParticipants(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("ListParticipants() error = %v", err)
	}
	for _, participant := range participants {
		if participant.ID == removed.participantID {
			t.Fatalf("removed participant %q is still listed", participant.ID)
		}
	}
}

func TestRoomPINIsRequiredVerifiedAndInvalidatesPendingJoinsWhenChanged(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	firstHash := testRoomPINHash(t, "4821")
	if err := hub.SetPINHash(created.Room.ID, created.ParticipantToken, firstHash); err != nil {
		t.Fatalf("SetPINHash() error = %v", err)
	}
	if _, _, _, err := hub.RequestJoin(created.Room.Code, ""); !errors.Is(err, ErrPINRequired) {
		t.Fatalf("RequestJoin(without PIN) error = %v, want ErrPINRequired", err)
	}
	if _, _, _, err := hub.RequestJoin(created.Room.Code, "0000"); !errors.Is(err, ErrInvalidPIN) {
		t.Fatalf("RequestJoin(with wrong PIN) error = %v, want ErrInvalidPIN", err)
	}
	request, statusToken, _, err := hub.RequestJoin(created.Room.Code, "4821")
	if err != nil {
		t.Fatalf("RequestJoin(with correct PIN) error = %v", err)
	}

	secondHash := testRoomPINHash(t, "9173")
	if err := hub.SetPINHash(created.Room.ID, created.ParticipantToken, secondHash); err != nil {
		t.Fatalf("SetPINHash(updated) error = %v", err)
	}
	status, err := hub.GetJoinStatus(request.ID, statusToken)
	if err != nil || status.Status != "rejected" {
		t.Fatalf("GetJoinStatus(after PIN change) = %#v, %v; want rejected", status, err)
	}
	if _, _, _, err := hub.RequestJoin(created.Room.Code, "4821"); !errors.Is(err, ErrInvalidPIN) {
		t.Fatalf("RequestJoin(with previous PIN) error = %v, want ErrInvalidPIN", err)
	}
	if _, _, _, err := hub.RequestJoin(created.Room.Code, "9173"); err != nil {
		t.Fatalf("RequestJoin(with updated PIN) error = %v", err)
	}
}

func TestRoomPINCorrectlyEnteredApprovesJoinWithoutSenderAction(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if err := hub.SetPINHash(created.Room.ID, created.ParticipantToken, testRoomPINHash(t, "4821")); err != nil {
		t.Fatalf("SetPINHash() error = %v", err)
	}
	// A room that is not active yet still waits for the sender to start it.
	pendingRequest, _, _, err := hub.RequestJoin(created.Room.Code, "4821")
	if err != nil {
		t.Fatalf("RequestJoin(inactive room) error = %v", err)
	}
	if pendingRequest.Status != "pending" {
		t.Fatalf("RequestJoin(inactive room) status = %q, want pending", pendingRequest.Status)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}

	request, statusToken, participantToken, err := hub.RequestJoin(created.Room.Code, "4821")
	if err != nil {
		t.Fatalf("RequestJoin(with correct PIN) error = %v", err)
	}
	if request.Status != "approved" {
		t.Fatalf("RequestJoin(with correct PIN) status = %q, want approved", request.Status)
	}
	status, err := hub.GetJoinStatus(request.ID, statusToken)
	if err != nil || status.Status != "approved" {
		t.Fatalf("GetJoinStatus(PIN-approved) = %#v, %v; want approved", status, err)
	}
	if _, err := hub.IssueTicket(created.Room.ID, participantToken); err != nil {
		t.Fatalf("IssueTicket(PIN-approved participant) error = %v", err)
	}
	if _, _, _, err := hub.RequestJoin(created.Room.Code, "0000"); !errors.Is(err, ErrInvalidPIN) {
		t.Fatalf("RequestJoin(with wrong PIN) error = %v, want ErrInvalidPIN", err)
	}
}

func TestRejoinRequiresApprovalFromAnActiveParticipant(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}
	request, _, participantToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, request.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin() error = %v", err)
	}
	joiningTicket, err := hub.IssueTicket(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("IssueTicket() error = %v", err)
	}
	joining, err := hub.join(created.Room.ID, joiningTicket.Token)
	if err != nil {
		t.Fatalf("join(participant) error = %v", err)
	}
	for len(host.participant.outbound) > 0 {
		<-host.participant.outbound
	}
	hub.detach(joining)
	// Returning approved members can rejoin immediately without re-approval.
	rejoinTicket, err := hub.IssueTicket(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("IssueTicket(returning member) error = %v", err)
	}
	rejoined, err := hub.join(created.Room.ID, rejoinTicket.Token)
	if err != nil {
		t.Fatalf("join(returning member) error = %v", err)
	}
	// RequestRejoin also auto-approves a disconnected approved member.
	hub.detach(rejoined)
	rejoin, statusToken, err := hub.RequestRejoin(created.Room.ID, participantToken)
	if err != nil || rejoin.Status != "approved" {
		t.Fatalf("RequestRejoin() = %#v, %v; want approved", rejoin, err)
	}
	status, err := hub.GetJoinStatus(rejoin.ID, statusToken)
	if err != nil || status.Status != "approved" {
		t.Fatalf("GetJoinStatus(rejoin) = %#v, %v", status, err)
	}
	rejoinTicket2, err := hub.IssueTicket(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("IssueTicket(approved rejoin) error = %v", err)
	}
	if _, err := hub.join(created.Room.ID, rejoinTicket2.Token); err != nil {
		t.Fatalf("join(approved rejoin) error = %v", err)
	}
}

func TestRoomJoinStatusTokenIsScopedAndExpires(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	request, statusToken, _, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if _, err := hub.GetJoinStatus(request.ID, "wrong"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("GetJoinStatus(wrong token) error = %v, want ErrUnauthenticated", err)
	}
	now = now.Add(3 * time.Minute)
	status, err := hub.GetJoinStatus(request.ID, statusToken)
	if err != nil || status.Status != "expired" {
		t.Fatalf("GetJoinStatus(expired) = %#v, %v", status, err)
	}
}

func TestReservedCodeWaitsForSenderApprovalBeforeRoomActivation(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	request, _, receiverToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	pending, err := hub.ListPending(created.Room.ID, created.ParticipantToken)
	if err != nil || len(pending) != 1 || pending[0].ID != request.ID {
		t.Fatalf("ListPending() = %#v, %v", pending, err)
	}
	if _, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken); !errors.Is(err, ErrInactive) {
		t.Fatalf("IssueTicket before acceptance error = %v, want ErrInactive", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, request.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin(sender) error = %v", err)
	}
	if _, err := hub.IssueTicket(created.Room.ID, receiverToken); err != nil {
		t.Fatalf("IssueTicket after acceptance error = %v", err)
	}
}

func TestRoomReservationCanBindUploadCodeOrBeReleased(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if !hub.IsCodeReserved(created.Room.Code) {
		t.Fatal("allocated code is not reserved")
	}
	request, statusToken, _, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() before link binding error = %v", err)
	}
	code, err := hub.BindCodeToLink(created.Room.ID, created.ParticipantToken)
	if err != nil || code != created.Room.Code {
		t.Fatalf("BindCodeToLink() = %q, %v; want reserved code %q", code, err, created.Room.Code)
	}
	status, err := hub.GetJoinStatus(request.ID, statusToken)
	if err != nil || status.Status != "rejected" {
		t.Fatalf("GetJoinStatus(after link binding) = %#v, %v; want rejected", status, err)
	}
	if _, _, _, err := hub.RequestJoin(code, ""); !errors.Is(err, ErrNotFound) {
		t.Fatalf("RequestJoin while binding link error = %v, want ErrNotFound", err)
	}
	if err := hub.ReleaseReservation(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("ReleaseReservation() error = %v", err)
	}
	if hub.IsCodeReserved(code) {
		t.Fatal("link-bound code remained reserved as a room")
	}

	another, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create(second) error = %v", err)
	}
	if err := hub.ReleaseReservation(another.Room.ID, another.ParticipantToken); err != nil {
		t.Fatalf("ReleaseReservation(second) error = %v", err)
	}
	if hub.IsCodeReserved(another.Room.Code) {
		t.Fatal("released code remained reserved")
	}
	active, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create(active) error = %v", err)
	}
	if _, err := hub.Activate(active.Room.ID, active.ParticipantToken); err != nil {
		t.Fatalf("Activate(active) error = %v", err)
	}
	if err := hub.Close(active.Room.ID, active.ParticipantToken); err != nil {
		t.Fatalf("Close() error = %v", err)
	}
	if hub.IsCodeReserved(active.Room.Code) {
		t.Fatal("closed room code remained reserved")
	}
}

func TestOnlyConnectedNonHostCanCloseRoomWhenAlone(t *testing.T) {
	hub := NewHub(func() time.Time { return time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC) })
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
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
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
	if _, err := hub.join(created.Room.ID, participantTicket.Token); err != nil {
		t.Fatalf("join(participant) error = %v", err)
	}

	if err := hub.Close(created.Room.ID, participantToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("Close(connected peer) error = %v, want ErrUnauthenticated", err)
	}
	hub.detach(host)
	if err := hub.Close(created.Room.ID, participantToken); err != nil {
		t.Fatalf("Close(only connected peer) error = %v", err)
	}
	if hub.IsCodeReserved(created.Room.Code) {
		t.Fatal("closed room code remained reserved")
	}
}

func TestRoomCodeAllocationChecksPersistentCodes(t *testing.T) {
	checks := 0
	hub := NewHub(nil, WithCodeInUse(func(_ context.Context, _ string) (bool, error) {
		checks++
		return checks == 1, nil
	}))
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if checks < 2 {
		t.Fatalf("code availability checks = %d, want retry after a collision", checks)
	}
	if !hub.IsCodeReserved(created.Room.Code) {
		t.Fatalf("allocated code %q was not reserved", created.Room.Code)
	}
}

func TestRoomMeshSupportsThreePeersAndTargetedMessages(t *testing.T) {
	now := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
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
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}

	firstRequest, _, firstToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin(first) error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, firstRequest.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin(first) error = %v", err)
	}
	firstTicket, err := hub.IssueTicket(created.Room.ID, firstToken)
	if err != nil {
		t.Fatalf("IssueTicket(first) error = %v", err)
	}
	first, err := hub.join(created.Room.ID, firstTicket.Token)
	if err != nil {
		t.Fatalf("join(first) error = %v", err)
	}

	secondRequest, _, secondToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin(second) error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, secondRequest.ID, firstToken, true); err != nil {
		t.Fatalf("DecideJoin(second by non-owner) error = %v", err)
	}
	secondTicket, err := hub.IssueTicket(created.Room.ID, secondToken)
	if err != nil {
		t.Fatalf("IssueTicket(second) error = %v", err)
	}
	second, err := hub.join(created.Room.ID, secondTicket.Token)
	if err != nil {
		t.Fatalf("join(second) error = %v", err)
	}

	for _, current := range []*peer{host, first, second} {
		for len(current.participant.outbound) > 0 {
			<-current.participant.outbound
		}
	}
	if err := hub.forward(first, Message{Type: "offer", To: second.participantID, SDP: "v=0"}); err != nil {
		t.Fatalf("forward(first to second) error = %v", err)
	}
	relayed := <-second.participant.outbound
	if relayed.From != first.participantID || relayed.To != second.participantID {
		t.Fatalf("relayed message = %#v", relayed)
	}
	if len(host.participant.outbound) != 0 || len(first.participant.outbound) != 0 {
		t.Fatal("a peer other than the addressed participant received signaling")
	}
}

func TestLeaveClosesRoomAndDropsRemainingParticipantWhenOnlyOneRemains(t *testing.T) {
	for _, hostLeaves := range []bool{false, true} {
		name := "guest_leaves"
		if hostLeaves {
			name = "host_leaves"
		}
		t.Run(name, func(t *testing.T) {
			hub := NewHub(nil)
			created, err := hub.Create(context.Background())
			if err != nil {
				t.Fatalf("Create() error = %v", err)
			}
			if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
				t.Fatalf("Activate() error = %v", err)
			}
			hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
			host, err := hub.join(created.Room.ID, hostTicket.Token)
			if err != nil {
				t.Fatalf("join(host) error = %v", err)
			}
			req, _, guestToken, err := hub.RequestJoin(created.Room.Code, "")
			if err != nil {
				t.Fatalf("RequestJoin() error = %v", err)
			}
			if _, err := hub.DecideJoin(created.Room.ID, req.ID, created.ParticipantToken, true); err != nil {
				t.Fatalf("DecideJoin() error = %v", err)
			}
			guestTicket, _ := hub.IssueTicket(created.Room.ID, guestToken)
			guest, err := hub.join(created.Room.ID, guestTicket.Token)
			if err != nil {
				t.Fatalf("join(guest) error = %v", err)
			}
			for _, current := range []*peer{host, guest} {
				for len(current.participant.outbound) > 0 {
					<-current.participant.outbound
				}
			}

			leaving, leavingToken := guest, guestToken
			remaining, remainingToken := host, created.ParticipantToken
			if hostLeaves {
				leaving, leavingToken = host, created.ParticipantToken
				remaining, remainingToken = guest, guestToken
			}

			if err := hub.Leave(created.Room.ID, leavingToken); err != nil {
				t.Fatalf("Leave() error = %v", err)
			}
			firstMsg := <-remaining.participant.outbound
			if firstMsg.Type != "peer_status" || firstMsg.Status != "left" || firstMsg.ParticipantID != leaving.participantID {
				t.Fatalf("remaining first message = %#v, want left for %q", firstMsg, leaving.participantID)
			}
			secondMsg := <-remaining.participant.outbound
			if secondMsg.Type != "peer_status" || secondMsg.Status != "room_closed" || secondMsg.ParticipantID != remaining.participantID {
				t.Fatalf("remaining second message = %#v, want room_closed for %q", secondMsg, remaining.participantID)
			}
			if _, err := hub.GetRoom(created.Room.ID, remainingToken); !errors.Is(err, ErrNotFound) {
				t.Fatalf("GetRoom(after solo leave) error = %v, want ErrNotFound", err)
			}
			if hub.IsCodeReserved(created.Room.Code) {
				t.Fatal("room code remained reserved after room closed on leave")
			}
			// Subsequent detach from WebSocket cleanup must be a safe no-op.
			hub.detach(leaving)
			hub.detach(remaining)
		})
	}
}

func TestLeaveKeepsRoomOpenWhenMoreThanOneParticipantRemains(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}
	joinGuest := func() (*peer, string) {
		t.Helper()
		req, _, token, err := hub.RequestJoin(created.Room.Code, "")
		if err != nil {
			t.Fatalf("RequestJoin() error = %v", err)
		}
		if _, err := hub.DecideJoin(created.Room.ID, req.ID, created.ParticipantToken, true); err != nil {
			t.Fatalf("DecideJoin() error = %v", err)
		}
		ticket, _ := hub.IssueTicket(created.Room.ID, token)
		joined, err := hub.join(created.Room.ID, ticket.Token)
		if err != nil {
			t.Fatalf("join() error = %v", err)
		}
		return joined, token
	}
	first, firstToken := joinGuest()
	second, secondToken := joinGuest()
	for _, current := range []*peer{host, first, second} {
		for len(current.participant.outbound) > 0 {
			<-current.participant.outbound
		}
	}

	// Host leaves while 2 other connected participants remain: room stays open.
	if err := hub.Leave(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Leave(host) error = %v", err)
	}
	for _, remaining := range []*peer{first, second} {
		msg := <-remaining.participant.outbound
		if msg.Type != "peer_status" || msg.Status != "left" || msg.ParticipantID != host.participantID {
			t.Fatalf("remaining received %#v, want left for host %q", msg, host.participantID)
		}
		if len(remaining.participant.outbound) != 0 {
			t.Fatalf("unexpected extra message in remaining outbound: %#v", <-remaining.participant.outbound)
		}
	}
	if _, _, err := hub.RequestRejoin(created.Room.ID, created.ParticipantToken); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("RequestRejoin(left host) error = %v, want ErrUnauthenticated", err)
	}
	if err := hub.forward(first, Message{Type: "offer", To: second.participantID, SDP: "v=0"}); err != nil {
		t.Fatalf("forward(first to second after host left) error = %v", err)
	}
	if got := <-second.participant.outbound; got.Type != "offer" || got.From != first.participantID {
		t.Fatalf("second received %#v, want offer from first", got)
	}

	// Now first leaves, leaving only second (1 remaining): room closes and second is dropped.
	if err := hub.Leave(created.Room.ID, firstToken); err != nil {
		t.Fatalf("Leave(first) error = %v", err)
	}
	leftMsg := <-second.participant.outbound
	if leftMsg.Type != "peer_status" || leftMsg.Status != "left" || leftMsg.ParticipantID != first.participantID {
		t.Fatalf("second first message = %#v, want left for %q", leftMsg, first.participantID)
	}
	closedMsg := <-second.participant.outbound
	if closedMsg.Type != "peer_status" || closedMsg.Status != "room_closed" || closedMsg.ParticipantID != second.participantID {
		t.Fatalf("second second message = %#v, want room_closed for %q", closedMsg, second.participantID)
	}
	if _, err := hub.GetRoom(created.Room.ID, secondToken); !errors.Is(err, ErrNotFound) {
		t.Fatalf("GetRoom(after second leave) error = %v, want ErrNotFound", err)
	}
}

func TestConnectionDropDistinguishedFromExplicitLeave(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	host, _ := hub.join(created.Room.ID, hostTicket.Token)
	req, _, guestToken, _ := hub.RequestJoin(created.Room.Code, "")
	_, _ = hub.DecideJoin(created.Room.ID, req.ID, created.ParticipantToken, true)
	guestTicket, _ := hub.IssueTicket(created.Room.ID, guestToken)
	guest, _ := hub.join(created.Room.ID, guestTicket.Token)
	for len(host.participant.outbound) > 0 {
		<-host.participant.outbound
	}

	// Unintentional connection drop keeps the room open and sends "disconnected" for rejoin.
	hub.detach(guest)
	msg := <-host.participant.outbound
	if msg.Type != "peer_status" || msg.Status != "disconnected" || msg.ParticipantID != guest.participantID {
		t.Fatalf("host received %#v after detach, want disconnected", msg)
	}
	if len(host.participant.outbound) != 0 {
		t.Fatalf("unexpected extra message after detach: %#v", <-host.participant.outbound)
	}
	if _, _, err := hub.RequestRejoin(created.Room.ID, guestToken); err != nil {
		t.Fatalf("RequestRejoin(after connection drop) error = %v, want nil", err)
	}
}

func TestQuickSendAutoApprovesFirstReceiverAndSupportsUpgradeToSession(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	room, err := hub.ActivateWithMode(created.Room.ID, created.ParticipantToken, "quick_send")
	if err != nil || room.Mode != "quick_send" {
		t.Fatalf("ActivateWithMode(quick_send) = %#v, %v", room, err)
	}
	hostTicket, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("IssueTicket(host) error = %v", err)
	}
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}

	req, _, guestToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin(quick_send) error = %v", err)
	}
	if req.Status != "approved" || req.Mode != "quick_send" {
		t.Fatalf("RequestJoin(quick_send) = %#v, want approved quick_send", req)
	}
	guestTicket, err := hub.IssueTicket(created.Room.ID, guestToken)
	if err != nil {
		t.Fatalf("IssueTicket(auto-approved guest) error = %v", err)
	}
	guest, err := hub.join(created.Room.ID, guestTicket.Token)
	if err != nil {
		t.Fatalf("join(guest) error = %v", err)
	}
	for _, current := range []*peer{host, guest} {
		for len(current.participant.outbound) > 0 {
			<-current.participant.outbound
		}
	}

	upgraded, err := hub.UpgradeToSession(created.Room.ID, created.ParticipantToken)
	if err != nil || upgraded.Mode != "session" {
		t.Fatalf("UpgradeToSession() = %#v, %v", upgraded, err)
	}
	for _, current := range []*peer{host, guest} {
		msg := <-current.participant.outbound
		if msg.Type != "peer_status" || msg.Status != "session_upgraded" {
			t.Fatalf("participant received %#v, want session_upgraded", msg)
		}
	}

	// Both peers can detach and reconnect immediately during the UI handoff without rejoin approval.
	hub.detach(host)
	hub.detach(guest)
	if _, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("IssueTicket(host after upgrade) error = %v", err)
	}
	if _, err := hub.IssueTicket(created.Room.ID, guestToken); err != nil {
		t.Fatalf("IssueTicket(guest after upgrade) error = %v", err)
	}
}

func TestQuickSendMutualSessionUpgradeRequestApproveAndDecline(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.ActivateWithMode(created.Room.ID, created.ParticipantToken, "quick_send"); err != nil {
		t.Fatalf("ActivateWithMode() error = %v", err)
	}
	hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	host, _ := hub.join(created.Room.ID, hostTicket.Token)
	_, _, guestToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	guestTicket, _ := hub.IssueTicket(created.Room.ID, guestToken)
	guest, _ := hub.join(created.Room.ID, guestTicket.Token)
	for _, current := range []*peer{host, guest} {
		for len(current.participant.outbound) > 0 {
			<-current.participant.outbound
		}
	}

	// Receiver requests session upgrade -> host receives session_upgrade_requested.
	_, upgraded, err := hub.RequestSessionUpgrade(created.Room.ID, guestToken)
	if err != nil || upgraded {
		t.Fatalf("RequestSessionUpgrade(guest) = upgraded:%v, err:%v; want false, nil", upgraded, err)
	}
	reqMsg := <-host.participant.outbound
	if reqMsg.Type != "peer_status" || reqMsg.Status != "session_upgrade_requested" || reqMsg.ParticipantID != guest.participantID {
		t.Fatalf("host received %#v, want session_upgrade_requested", reqMsg)
	}

	// Host declines -> guest receives session_upgrade_declined.
	_, upgraded, err = hub.DecideSessionUpgrade(created.Room.ID, created.ParticipantToken, false)
	if err != nil || upgraded {
		t.Fatalf("DecideSessionUpgrade(reject) = upgraded:%v, err:%v; want false, nil", upgraded, err)
	}
	decMsg := <-guest.participant.outbound
	if decMsg.Type != "peer_status" || decMsg.Status != "session_upgrade_declined" {
		t.Fatalf("guest received %#v, want session_upgrade_declined", decMsg)
	}

	// Host requests session upgrade -> guest receives request -> guest approves -> both upgraded.
	_, upgraded, err = hub.RequestSessionUpgrade(created.Room.ID, created.ParticipantToken)
	if err != nil || upgraded {
		t.Fatalf("RequestSessionUpgrade(host) = upgraded:%v, err:%v; want false, nil", upgraded, err)
	}
	if msg := <-guest.participant.outbound; msg.Status != "session_upgrade_requested" {
		t.Fatalf("guest received %#v, want session_upgrade_requested", msg)
	}
	room, upgraded, err := hub.DecideSessionUpgrade(created.Room.ID, guestToken, true)
	if err != nil || !upgraded || room.Mode != "session" {
		t.Fatalf("DecideSessionUpgrade(approve) = %#v, upgraded:%v, err:%v", room, upgraded, err)
	}
	for _, current := range []*peer{host, guest} {
		if msg := <-current.participant.outbound; msg.Status != "session_upgraded" {
			t.Fatalf("peer received %#v, want session_upgraded", msg)
		}
	}
}

func TestActiveQuickSendRoomCanBindSameCodeToLink(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.ActivateWithMode(created.Room.ID, created.ParticipantToken, "quick_send"); err != nil {
		t.Fatalf("ActivateWithMode() error = %v", err)
	}
	code, err := hub.BindCodeToLink(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("BindCodeToLink(active quick_send) error = %v", err)
	}
	if code != created.Room.Code {
		t.Fatalf("bound code = %q, want %q", code, created.Room.Code)
	}
	if err := hub.ReleaseReservation(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("ReleaseReservation(after link binding) error = %v", err)
	}
	if hub.IsCodeReserved(created.Room.Code) {
		t.Fatal("code remained reserved in hub after releasing link binding")
	}
}

func TestDirectSessionAutoApprovesOnlyFirstInvitedParticipant(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	room, err := hub.ActivateWithMode(created.Room.ID, created.ParticipantToken, "direct_session")
	if err != nil || room.Mode != "session" {
		t.Fatalf("ActivateWithMode(direct_session) = %#v, %v", room, err)
	}
	firstReq, _, firstToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin(first) error = %v", err)
	}
	if firstReq.Status != "approved" || firstReq.Mode != "session" {
		t.Fatalf("first join = %#v, want approved session", firstReq)
	}
	if _, err := hub.IssueTicket(created.Room.ID, firstToken); err != nil {
		t.Fatalf("IssueTicket(first) error = %v", err)
	}
	secondReq, _, _, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin(second) error = %v", err)
	}
	if secondReq.Status != "pending" {
		t.Fatalf("second join = %#v, want pending", secondReq)
	}
}

func TestBothParticipantsRefreshingBreaksDeadlockAndReconnects(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}
	req, _, guestToken, err := hub.RequestJoin(created.Room.Code, "")
	if err != nil {
		t.Fatalf("RequestJoin() error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, req.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin() error = %v", err)
	}
	guestTicket, _ := hub.IssueTicket(created.Room.ID, guestToken)
	guest, err := hub.join(created.Room.ID, guestTicket.Token)
	if err != nil {
		t.Fatalf("join(guest) error = %v", err)
	}

	// Both devices refresh simultaneously -> both detach so connected == 0.
	hub.detach(host)
	hub.detach(guest)

	// First returning participant gets a ticket immediately without deadlocking on approval.
	reHostTicket, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	if err != nil {
		t.Fatalf("IssueTicket(first returning host) error = %v, want nil", err)
	}
	if _, err := hub.join(created.Room.ID, reHostTicket.Token); err != nil {
		t.Fatalf("join(returning host) error = %v", err)
	}

	// Second returning participant also rejoins immediately without re-approval.
	rejoinReq, _, err := hub.RequestRejoin(created.Room.ID, guestToken)
	if err != nil || rejoinReq.Status != "approved" {
		t.Fatalf("RequestRejoin(second returning guest) = %#v, %v; want approved", rejoinReq, err)
	}
	reGuestTicket, err := hub.IssueTicket(created.Room.ID, guestToken)
	if err != nil {
		t.Fatalf("IssueTicket(returning guest) error = %v", err)
	}
	if _, err := hub.join(created.Room.ID, reGuestTicket.Token); err != nil {
		t.Fatalf("join(returning guest) error = %v", err)
	}
}

func TestForwardKeyCommitValidationAndDelivery(t *testing.T) {
	hub := NewHub(nil)
	created, err := hub.Create(context.Background())
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	hostTicket, _ := hub.IssueTicket(created.Room.ID, created.ParticipantToken)
	host, err := hub.join(created.Room.ID, hostTicket.Token)
	if err != nil {
		t.Fatalf("join(host) error = %v", err)
	}
	req, _, guestToken, _ := hub.RequestJoin(created.Room.Code, "")
	_, _ = hub.DecideJoin(created.Room.ID, req.ID, created.ParticipantToken, true)
	guestTicket, _ := hub.IssueTicket(created.Room.ID, guestToken)
	guest, err := hub.join(created.Room.ID, guestTicket.Token)
	if err != nil {
		t.Fatalf("join(guest) error = %v", err)
	}
	for len(guest.participant.outbound) > 0 {
		<-guest.participant.outbound
	}

	commit := "0123456789abcdefghijklmnopqrstuvwxyzABCDEFG"
	if err := hub.forward(host, Message{Type: "key_commit", To: guest.participantID, Key: commit}); err != nil {
		t.Fatalf("forward(key_commit) error = %v", err)
	}
	got := <-guest.participant.outbound
	if got.Type != "key_commit" || got.From != host.participantID || got.Key != commit {
		t.Fatalf("guest received %#v, want key_commit from host", got)
	}
	if err := hub.forward(host, Message{Type: "key_commit", To: guest.participantID, Key: "bad key!"}); err != ErrInvalidSignal {
		t.Fatalf("forward(invalid key_commit) = %v, want ErrInvalidSignal", err)
	}
}
