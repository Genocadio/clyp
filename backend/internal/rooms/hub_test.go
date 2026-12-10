package rooms

import (
	"context"
	"errors"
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
	if len(created.Room.Code) != 6 {
		t.Fatalf("room code length = %d, want 6", len(created.Room.Code))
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
	if _, err := hub.IssueTicket(created.Room.ID, participantToken); !errors.Is(err, ErrJoinPending) {
		t.Fatalf("IssueTicket(rejoin without approval) error = %v, want ErrJoinPending", err)
	}
	rejoin, statusToken, err := hub.RequestRejoin(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("RequestRejoin() error = %v", err)
	}
	if _, err := hub.DecideJoin(created.Room.ID, rejoin.ID, created.ParticipantToken, true); err != nil {
		t.Fatalf("DecideJoin(rejoin) error = %v", err)
	}
	status, err := hub.GetJoinStatus(rejoin.ID, statusToken)
	if err != nil || status.Status != "approved" {
		t.Fatalf("GetJoinStatus(rejoin) = %#v, %v", status, err)
	}
	rejoinTicket, err := hub.IssueTicket(created.Room.ID, participantToken)
	if err != nil {
		t.Fatalf("IssueTicket(approved rejoin) error = %v", err)
	}
	if _, err := hub.join(created.Room.ID, rejoinTicket.Token); err != nil {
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
