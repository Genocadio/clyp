package signaling

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/transfers"
)

type hubFixture struct {
	hub       *Hub
	now       time.Time
	owner     capabilities.Capability
	recipient capabilities.Capability
	session   transfers.Session
	sender    Ticket
	receiver  Ticket
}

func newHubFixture(t *testing.T, route transfers.RouteMode) *hubFixture {
	t.Helper()
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	recipient := issueTestCapability(t, "shr_test", capabilities.KindRecipient,
		[]capabilities.Permission{capabilities.PermissionDownload}, now)
	session, sender, err := hub.CreateSession("shr_test", owner, route, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := hub.BindApprovedRecipient(session.ID, recipient.ID); err != nil {
		t.Fatalf("BindApprovedRecipient() error = %v", err)
	}
	receiver, err := hub.IssueTicket(session.ID, recipient, RoleRecipient)
	if err != nil {
		t.Fatalf("IssueTicket(recipient) error = %v", err)
	}
	return &hubFixture{hub: hub, now: now, owner: owner, recipient: recipient, session: session, sender: sender, receiver: receiver}
}

func issueTestCapability(t *testing.T, shareID string, kind capabilities.Kind, permissions []capabilities.Permission, now time.Time) capabilities.Capability {
	t.Helper()
	issued, err := capabilities.Issue(shareID, kind, permissions, now.Add(-time.Minute), now.Add(time.Hour), nil)
	if err != nil {
		t.Fatalf("Issue() error = %v", err)
	}
	return issued.Capability
}

func TestCreateSessionRequiresInviteCapabilityForSameShare(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	owner := issueTestCapability(t, "shr_other", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	if _, _, err := hub.CreateSession("shr_test", owner, transfers.RouteDirect, now.Add(time.Hour)); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("CreateSession() error = %v, want %v", err, ErrUnauthenticated)
	}
}

func TestCreateSessionWithOptionsPreservesRelayOnlyPolicy(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	session, _, err := hub.CreateSessionWithOptions(
		"shr_test", owner, transfers.RouteHybrid, true, now.Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("CreateSessionWithOptions() error = %v", err)
	}
	if !session.RelayOnly {
		t.Fatal("RelayOnly = false, want true")
	}
}

func TestCreateSessionDropsLocalRoomWhenDurabilityFails(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	var stored transfers.SenderTicket
	hub.SetSessionCreator(func(_ context.Context, session transfers.Session, ticket transfers.SenderTicket) error {
		if session.ID == "" || ticket.Hash == ([32]byte{}) {
			t.Fatal("creator received an incomplete session or ticket")
		}
		stored = ticket
		return errors.New("ticket insert failed")
	})

	if _, _, err := hub.CreateSession("shr_test", owner, transfers.RouteDirect, now.Add(time.Hour)); !errors.Is(err, ErrPersistence) {
		t.Fatalf("CreateSession() error = %v, want %v", err, ErrPersistence)
	}
	if stored.Hash == ([32]byte{}) {
		t.Fatal("creator was not called with the sender ticket")
	}
	hub.mu.Lock()
	defer hub.mu.Unlock()
	if len(hub.sessions) != 0 {
		t.Fatalf("local sessions after a failed create = %d, want 0", len(hub.sessions))
	}
}

func TestCreateSessionForClientEnforcesPerIPLimit(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHubWithLimits(func() time.Time { return now }, Limits{
		SessionLifetime:  time.Hour,
		MaxSessionsPerIP: 2,
	})
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	const clientIP = "203.0.113.7"

	first, _, err := hub.CreateSessionForClient(clientIP, "shr_test", owner, transfers.RouteDirect, false, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("CreateSessionForClient(first) error = %v", err)
	}
	if _, _, err := hub.CreateSessionForClient(clientIP, "shr_test", owner, transfers.RouteDirect, false, now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateSessionForClient(second) error = %v", err)
	}
	if _, _, err := hub.CreateSessionForClient(clientIP, "shr_test", owner, transfers.RouteDirect, false, now.Add(time.Hour)); !errors.Is(err, ErrCapacity) {
		t.Fatalf("CreateSessionForClient(over limit) error = %v, want %v", err, ErrCapacity)
	}

	// Another address is counted on its own.
	if _, _, err := hub.CreateSessionForClient("198.51.100.9", "shr_test", owner, transfers.RouteDirect, false, now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateSessionForClient(other address) error = %v", err)
	}
	// Without an address the per-address limit does not apply.
	if _, _, err := hub.CreateSession("shr_test", owner, transfers.RouteDirect, now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateSession(no address) error = %v", err)
	}

	// A cancelled session frees its slot.
	if err := hub.CancelSession(first.ID, "shr_test", owner); err != nil {
		t.Fatalf("CancelSession() error = %v", err)
	}
	if _, _, err := hub.CreateSessionForClient(clientIP, "shr_test", owner, transfers.RouteDirect, false, now.Add(time.Hour)); err != nil {
		t.Fatalf("CreateSessionForClient(after cancel) error = %v", err)
	}
}

func TestBrokerRelaysMessagesAcrossHubInstances(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	broker := NewInMemoryBroker()
	senderHub := NewHub(func() time.Time { return now })
	recipientHub := NewHub(func() time.Time { return now })
	if err := senderHub.SetBroker(broker); err != nil {
		t.Fatalf("sender SetBroker() error = %v", err)
	}
	if err := recipientHub.SetBroker(broker); err != nil {
		t.Fatalf("recipient SetBroker() error = %v", err)
	}
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	recipient := issueTestCapability(t, "shr_test", capabilities.KindRecipient,
		[]capabilities.Permission{capabilities.PermissionDownload}, now)

	session, senderTicket, err := senderHub.CreateSession("shr_test", owner, transfers.RouteDirect, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	if err := recipientHub.RestoreSessions([]transfers.Session{session}); err != nil {
		t.Fatalf("RestoreSessions(recipient) error = %v", err)
	}
	if err := recipientHub.BindApprovedRecipient(session.ID, recipient.ID); err != nil {
		t.Fatalf("BindApprovedRecipient() error = %v", err)
	}
	recipientTicket, err := recipientHub.IssueTicket(session.ID, recipient, RoleRecipient)
	if err != nil {
		t.Fatalf("IssueTicket(recipient) error = %v", err)
	}
	senderPeer, err := senderHub.join(session.ID, senderTicket.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	recipientPeer, err := recipientHub.join(session.ID, recipientTicket.Token)
	if err != nil {
		t.Fatalf("join(recipient) error = %v", err)
	}
	defer senderHub.detach(senderPeer)
	defer recipientHub.detach(recipientPeer)

	if err := senderHub.forward(context.Background(), senderPeer, Message{Type: "offer", SDP: "sdp"}, nil); err == nil {
		t.Fatal("forward should reject without a participant validator")
	}
	validate := func(context.Context, Principal) error { return nil }
	if err := senderHub.forward(context.Background(), senderPeer, Message{Type: "offer", SDP: "sdp"}, validate); err != nil {
		t.Fatalf("forward(offer) error = %v", err)
	}
	foundOffer := false
	for {
		select {
		case message := <-recipientPeer.outbound:
			if message.Type == "offer" && message.SDP == "sdp" {
				foundOffer = true
			}
			if foundOffer {
				goto done
			}
		default:
			goto done
		}
	}
done:
	if !foundOffer {
		t.Fatal("recipient did not receive brokered offer")
	}
}

func TestTicketIsOneUseAndBoundToTransferAndRole(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	peer, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	defer fixture.hub.detach(peer)
	if peer.principal.CapabilityID != fixture.owner.ID || peer.role != RoleSender {
		t.Fatalf("joined peer = %+v, want sender bound to owner capability", peer)
	}
	if _, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("reusing ticket error = %v, want %v", err, ErrUnauthenticated)
	}
	if _, err := fixture.hub.join("trf_other", fixture.receiver.Token); !errors.Is(err, ErrNotFound) {
		t.Fatalf("ticket on another transfer error = %v, want %v", err, ErrNotFound)
	}
}

func TestHubRejectsWrongCapabilityRole(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteHybrid)
	if _, err := fixture.hub.IssueTicket(fixture.session.ID, fixture.owner, RoleRecipient); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("IssueTicket(management as recipient) error = %v, want %v", err, ErrUnauthenticated)
	}
	if _, err := fixture.hub.IssueTicket(fixture.session.ID, fixture.recipient, RoleSender); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("IssueTicket(recipient as sender) error = %v, want %v", err, ErrUnauthenticated)
	}
}

func TestJoinDoesNotConsumeTicketWhenLifecyclePersistenceFails(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	fixture.hub.SetSessionPersister(func(context.Context, transfers.Session) error {
		return errors.New("database unavailable")
	})
	if _, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token); !errors.Is(err, ErrPersistence) {
		t.Fatalf("join() persistence failure = %v, want ErrPersistence", err)
	}
	session, err := fixture.hub.Session(fixture.session.ID)
	if err != nil || session.State != transfers.StatePending {
		t.Fatalf("session after failed persistence = %+v, %v; want pending", session, err)
	}

	fixture.hub.SetSessionPersister(nil)
	peer, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join() retry error = %v; failed persistence must not consume ticket", err)
	}
	fixture.hub.detach(peer)
}

func TestValidateParticipantDoesNotBindRecipientCapability(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	unbound, _, err := fixture.hub.CreateSession(
		"shr_test",
		fixture.owner,
		transfers.RouteDirect,
		fixture.now.Add(time.Hour),
	)
	if err != nil {
		t.Fatalf("CreateSession(unbound) error = %v", err)
	}
	if err := fixture.hub.ValidateParticipant(unbound.ID, fixture.recipient, RoleRecipient); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("ValidateParticipant(unbound recipient) error = %v, want ErrUnauthenticated", err)
	}
	session, err := fixture.hub.Session(unbound.ID)
	if err != nil {
		t.Fatalf("Session(unbound) error = %v", err)
	}
	if session.RecipientCapabilityID != "" {
		t.Fatalf("GET-style validation bound recipient %q", session.RecipientCapabilityID)
	}

	if _, err := fixture.hub.IssueTicket(unbound.ID, fixture.recipient, RoleRecipient); !errors.Is(err, ErrApprovalRequired) {
		t.Fatalf("IssueTicket(unapproved recipient) error = %v, want ErrApprovalRequired", err)
	}
	if err := fixture.hub.BindApprovedRecipient(unbound.ID, fixture.recipient.ID); err != nil {
		t.Fatalf("BindApprovedRecipient() error = %v", err)
	}
	if _, err := fixture.hub.IssueTicket(unbound.ID, fixture.recipient, RoleRecipient); err != nil {
		t.Fatalf("IssueTicket(approved recipient) error = %v", err)
	}
	if err := fixture.hub.ValidateParticipant(unbound.ID, fixture.recipient, RoleRecipient); err != nil {
		t.Fatalf("ValidateParticipant(bound recipient) error = %v", err)
	}
	otherRecipient := issueTestCapability(t, "shr_test", capabilities.KindRecipient,
		[]capabilities.Permission{capabilities.PermissionDownload}, fixture.now)
	if err := fixture.hub.ValidateParticipant(unbound.ID, otherRecipient, RoleRecipient); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("ValidateParticipant(other recipient) error = %v, want ErrUnauthenticated", err)
	}
	if err := fixture.hub.ValidateParticipant(unbound.ID, fixture.owner, RoleSender); err != nil {
		t.Fatalf("ValidateParticipant(sender) error = %v", err)
	}
}

func TestTicketUsesStableJSONKeys(t *testing.T) {
	ticket := Ticket{
		Token:     "one-use-ticket",
		ExpiresAt: time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC),
	}
	encoded, err := json.Marshal(ticket)
	if err != nil {
		t.Fatalf("json.Marshal(Ticket) error = %v", err)
	}
	var response map[string]json.RawMessage
	if err := json.Unmarshal(encoded, &response); err != nil {
		t.Fatalf("json.Unmarshal(Ticket) error = %v", err)
	}
	if _, ok := response["token"]; !ok {
		t.Fatalf("ticket JSON has no token key: %s", encoded)
	}
	if _, ok := response["expires_at"]; !ok {
		t.Fatalf("ticket JSON has no expires_at key: %s", encoded)
	}
	if _, ok := response["Token"]; ok {
		t.Fatalf("ticket JSON contains unstable Token key: %s", encoded)
	}
	if _, ok := response["ExpiresAt"]; ok {
		t.Fatalf("ticket JSON contains unstable ExpiresAt key: %s", encoded)
	}
}

func TestCompleteSessionRequiresBoundRecipientAndIsIdempotent(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	fixture.hub.mu.Lock()
	sessionRoom := fixture.hub.sessions[fixture.session.ID]
	if err := sessionRoom.session.BeginSignaling(fixture.now.Add(time.Second)); err != nil {
		fixture.hub.mu.Unlock()
		t.Fatal(err)
	}
	if err := sessionRoom.session.MarkConnected(fixture.now.Add(2 * time.Second)); err != nil {
		fixture.hub.mu.Unlock()
		t.Fatal(err)
	}
	fixture.hub.now = func() time.Time { return fixture.now.Add(3 * time.Second) }
	fixture.hub.mu.Unlock()

	if err := fixture.hub.CompleteSession(fixture.session.ID, "other_capability", "itm_direct"); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("CompleteSession(wrong recipient) error = %v, want ErrUnauthenticated", err)
	}
	if err := fixture.hub.CompleteSession(fixture.session.ID, fixture.recipient.ID, "itm_direct"); err != nil {
		t.Fatalf("CompleteSession() error = %v", err)
	}
	if err := fixture.hub.CompleteSession(fixture.session.ID, fixture.recipient.ID, "itm_direct"); err != nil {
		t.Fatalf("CompleteSession(retry) error = %v, want idempotent success", err)
	}
	if err := fixture.hub.CompleteSession(fixture.session.ID, fixture.recipient.ID, "itm_other"); !errors.Is(err, ErrSessionNotActive) {
		t.Fatalf("CompleteSession(different item) error = %v, want ErrSessionNotActive", err)
	}
	session, err := fixture.hub.Session(fixture.session.ID)
	if err != nil {
		t.Fatalf("Session() error = %v", err)
	}
	if session.State != transfers.StateCompleted || session.DirectItemID != "itm_direct" {
		t.Fatalf("completed session = %+v", session)
	}
}

func TestTicketAndSessionCapacityLimits(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	for range maxTicketsPerRole - 1 {
		if _, err := fixture.hub.IssueTicket(fixture.session.ID, fixture.owner, RoleSender); err != nil {
			t.Fatalf("IssueTicket() before capacity error = %v", err)
		}
	}
	if _, err := fixture.hub.IssueTicket(fixture.session.ID, fixture.owner, RoleSender); !errors.Is(err, ErrCapacity) {
		t.Fatalf("IssueTicket() at capacity error = %v, want %v", err, ErrCapacity)
	}

	for range maxSessionsShare - 1 {
		if _, _, err := fixture.hub.CreateSession("shr_test", fixture.owner, transfers.RouteDirect, fixture.now.Add(time.Hour)); err != nil {
			t.Fatalf("CreateSession() before per-share capacity error = %v", err)
		}
	}
	if _, _, err := fixture.hub.CreateSession("shr_test", fixture.owner, transfers.RouteDirect, fixture.now.Add(time.Hour)); !errors.Is(err, ErrCapacity) {
		t.Fatalf("CreateSession() at per-share capacity error = %v, want %v", err, ErrCapacity)
	}
}

func TestHubForwardsOnlyRoleAppropriateSignals(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteHybrid)
	sender, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	defer fixture.hub.detach(sender)
	recipient, err := fixture.hub.join(fixture.session.ID, fixture.receiver.Token)
	if err != nil {
		t.Fatalf("join(recipient) error = %v", err)
	}
	defer fixture.hub.detach(recipient)

	validate := func(context.Context, Principal) error { return nil }
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "offer", SDP: "offer-sdp"}, validate); err != nil {
		t.Fatalf("forward(offer) error = %v", err)
	}
	if got := nextMessage(t, recipient, "offer"); got.SDP != "offer-sdp" {
		t.Fatalf("relayed offer = %+v", got)
	}
	if err := fixture.hub.forward(context.Background(), recipient, Message{Type: "answer", SDP: "answer-sdp"}, validate); err != nil {
		t.Fatalf("forward(answer) error = %v", err)
	}
	if got := nextMessage(t, sender, "answer"); got.SDP != "answer-sdp" {
		t.Fatalf("relayed answer = %+v", got)
	}

	if err := fixture.hub.forward(context.Background(), recipient, Message{Type: "offer", SDP: "not-allowed"}, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("recipient offer error = %v, want %v", err, ErrInvalidMessage)
	}
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "answer", SDP: "not-allowed"}, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("sender answer error = %v, want %v", err, ErrInvalidMessage)
	}

	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "transport_connected"}, validate); err != nil {
		t.Fatalf("sender transport_connected error = %v", err)
	}
	if err := fixture.hub.forward(context.Background(), recipient, Message{Type: "transport_connected"}, validate); err != nil {
		t.Fatalf("recipient transport_connected error = %v", err)
	}
	if got, err := fixture.hub.Session(fixture.session.ID); err != nil || got.State != transfers.StateConnected {
		t.Fatalf("Session() = %q, %v; want connected", got.State, err)
	}

	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "fallback"}, validate); err != nil {
		t.Fatalf("hybrid fallback error = %v", err)
	}
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "offer", SDP: "after-fallback"}, validate); !errors.Is(err, ErrSessionNotActive) {
		t.Fatalf("signal after fallback error = %v, want %v", err, ErrSessionNotActive)
	}
}

func TestDirectHubRejectsFallbackAndRecipientCannotCancel(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	sender, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	defer fixture.hub.detach(sender)
	recipient, err := fixture.hub.join(fixture.session.ID, fixture.receiver.Token)
	if err != nil {
		t.Fatalf("join(recipient) error = %v", err)
	}
	defer fixture.hub.detach(recipient)

	validate := func(context.Context, Principal) error { return nil }
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "fallback"}, validate); !errors.Is(err, transfers.ErrFallbackUnavailable) {
		t.Fatalf("direct fallback error = %v, want %v", err, transfers.ErrFallbackUnavailable)
	}
	if err := fixture.hub.forward(context.Background(), recipient, Message{Type: "cancel"}, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("recipient cancel error = %v, want %v", err, ErrInvalidMessage)
	}
}

func TestHubRejectsOutOfOrderAndRepeatedNegotiationMessages(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteHybrid)
	sender, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	defer fixture.hub.detach(sender)
	recipient, err := fixture.hub.join(fixture.session.ID, fixture.receiver.Token)
	if err != nil {
		t.Fatalf("join(recipient) error = %v", err)
	}
	defer fixture.hub.detach(recipient)

	validate := func(context.Context, Principal) error { return nil }
	if err := fixture.hub.forward(context.Background(), recipient, Message{Type: "answer", SDP: "early-answer"}, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("answer before offer error = %v, want %v", err, ErrInvalidMessage)
	}
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "candidate", Candidate: &ICECandidate{Candidate: "early-candidate"}}, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("candidate before offer error = %v, want %v", err, ErrInvalidMessage)
	}
	offer := Message{Type: "offer", SDP: "offer-sdp"}
	if err := fixture.hub.forward(context.Background(), sender, offer, validate); err != nil {
		t.Fatalf("initial offer error = %v", err)
	}
	_ = nextMessage(t, recipient, "offer")
	if err := fixture.hub.forward(context.Background(), sender, offer, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("repeated offer error = %v, want %v", err, ErrInvalidMessage)
	}
	select {
	case message := <-recipient.outbound:
		t.Fatalf("repeated offer was relayed: %+v", message)
	default:
	}
	answer := Message{Type: "answer", SDP: "answer-sdp"}
	if err := fixture.hub.forward(context.Background(), recipient, answer, validate); err != nil {
		t.Fatalf("initial answer error = %v", err)
	}
	_ = nextMessage(t, sender, "answer")
	if err := fixture.hub.forward(context.Background(), recipient, answer, validate); !errors.Is(err, ErrInvalidMessage) {
		t.Fatalf("repeated answer error = %v, want %v", err, ErrInvalidMessage)
	}
}

func TestFallbackSessionDoesNotIssueSignalingTickets(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteHybrid)
	sender, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	defer fixture.hub.detach(sender)
	validate := func(context.Context, Principal) error { return nil }
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "fallback"}, validate); err != nil {
		t.Fatalf("fallback error = %v", err)
	}
	if _, err := fixture.hub.IssueTicket(fixture.session.ID, fixture.recipient, RoleRecipient); !errors.Is(err, ErrSessionNotActive) {
		t.Fatalf("IssueTicket(fallback session) error = %v, want %v", err, ErrSessionNotActive)
	}
}

func TestParticipantCanReconnectAfterDisconnect(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	sender, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	recipient, err := fixture.hub.join(fixture.session.ID, fixture.receiver.Token)
	if err != nil {
		t.Fatalf("join(recipient) error = %v", err)
	}
	_ = nextMessage(t, recipient, "peer_status")
	_ = nextMessage(t, recipient, "peer_status")
	fixture.hub.detach(sender)
	if got := nextMessage(t, recipient, "peer_status"); got.Status != "disconnected" || got.Role != RoleSender {
		t.Fatalf("disconnect status = %+v, want sender disconnected", got)
	}

	ticket, err := fixture.hub.IssueTicket(fixture.session.ID, fixture.owner, RoleSender)
	if err != nil {
		t.Fatalf("IssueTicket(reconnect) error = %v", err)
	}
	reconnected, err := fixture.hub.join(fixture.session.ID, ticket.Token)
	if err != nil {
		t.Fatalf("join(reconnect) error = %v", err)
	}
	defer fixture.hub.detach(reconnected)
	defer fixture.hub.detach(recipient)
	if got := nextMessage(t, recipient, "peer_status"); got.Status != "joined" || got.Role != RoleSender {
		t.Fatalf("reconnect status = %+v, want sender joined", got)
	}
}

func TestHubRevalidatesParentCapabilityForEveryMessage(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	sender, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}
	defer fixture.hub.detach(sender)
	recipient, err := fixture.hub.join(fixture.session.ID, fixture.receiver.Token)
	if err != nil {
		t.Fatalf("join(recipient) error = %v", err)
	}
	defer fixture.hub.detach(recipient)

	revoked := false
	validate := func(context.Context, Principal) error {
		if revoked {
			return ErrUnauthenticated
		}
		return nil
	}
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "offer", SDP: "offer-sdp"}, validate); err != nil {
		t.Fatalf("authorized message error = %v", err)
	}
	revoked = true
	if err := fixture.hub.forward(context.Background(), sender, Message{Type: "candidate", Candidate: &ICECandidate{Candidate: "candidate"}}, validate); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("revoked message error = %v, want %v", err, ErrUnauthenticated)
	}
}

func TestConcurrentTicketConsumptionAllowsOneJoin(t *testing.T) {
	fixture := newHubFixture(t, transfers.RouteDirect)
	const attempts = 8
	var wg sync.WaitGroup
	wg.Add(attempts)
	successes := make(chan *participant, attempts)
	for range attempts {
		go func() {
			defer wg.Done()
			peer, err := fixture.hub.join(fixture.session.ID, fixture.sender.Token)
			if err == nil {
				successes <- peer
			}
		}()
	}
	wg.Wait()
	close(successes)
	count := 0
	for peer := range successes {
		count++
		fixture.hub.detach(peer)
	}
	if count != 1 {
		t.Fatalf("successful joins = %d, want 1", count)
	}
}

func TestTicketExpires(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	session, ticket, err := hub.CreateSession("shr_test", owner, transfers.RouteDirect, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	now = ticket.ExpiresAt
	if _, err := hub.join(session.ID, ticket.Token); !errors.Is(err, ErrUnauthenticated) {
		t.Fatalf("join(expired ticket) error = %v, want %v", err, ErrUnauthenticated)
	}
}

func TestExpiredSessionIsPrunedAndClosesPeers(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	hub := NewHub(func() time.Time { return now })
	owner := issueTestCapability(t, "shr_test", capabilities.KindManagement,
		[]capabilities.Permission{capabilities.PermissionInvite}, now)
	session, ticket, err := hub.CreateSession("shr_test", owner, transfers.RouteDirect, now.Add(time.Hour))
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	peer, err := hub.join(session.ID, ticket.Token)
	if err != nil {
		t.Fatalf("join(sender) error = %v", err)
	}

	now = session.ExpiresAt
	if _, err := hub.Session(session.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("Session(expired) error = %v, want %v", err, ErrNotFound)
	}
	select {
	case <-peer.done:
	default:
		t.Fatal("expired session left its WebSocket peer open")
	}
}

func TestValidateMessageBoundsAndSchema(t *testing.T) {
	tests := []struct {
		name    string
		role    Role
		message Message
		wantErr bool
	}{
		{name: "sender offer", role: RoleSender, message: Message{Type: "offer", SDP: "sdp"}},
		{name: "recipient answer", role: RoleRecipient, message: Message{Type: "answer", SDP: "sdp"}},
		{name: "candidate", role: RoleSender, message: Message{Type: "candidate", Candidate: &ICECandidate{Candidate: "candidate"}}},
		{name: "wrong role", role: RoleRecipient, message: Message{Type: "offer", SDP: "sdp"}, wantErr: true},
		{name: "empty offer", role: RoleSender, message: Message{Type: "offer"}, wantErr: true},
		{name: "oversized candidate", role: RoleSender, message: Message{Type: "candidate", Candidate: &ICECandidate{Candidate: string(make([]byte, maxCandidateSize+1))}}, wantErr: true},
		{name: "server fields forbidden", role: RoleSender, message: Message{Type: "offer", SDP: "sdp", Status: "connected"}, wantErr: true},
		{name: "unknown type", role: RoleSender, message: Message{Type: "join"}, wantErr: true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			err := validateMessage(test.role, test.message)
			if test.wantErr && !errors.Is(err, ErrInvalidMessage) {
				t.Fatalf("validateMessage() error = %v, want %v", err, ErrInvalidMessage)
			}
			if !test.wantErr && err != nil {
				t.Fatalf("validateMessage() error = %v", err)
			}
		})
	}
}

func nextMessage(t *testing.T, peer *participant, messageType string) Message {
	t.Helper()
	deadline := time.After(time.Second)
	for {
		select {
		case message := <-peer.outbound:
			if message.Type == messageType {
				return message
			}
		case <-deadline:
			t.Fatalf("timed out waiting for %q message", messageType)
		}
	}
}
