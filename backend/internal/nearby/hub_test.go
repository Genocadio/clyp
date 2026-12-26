package nearby

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestGroupForRequestDistinguishesLANSubnetAndPublicIP(t *testing.T) {
	reqA := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
	reqA.RemoteAddr = "192.168.0.10:54321"
	reqB := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
	reqB.RemoteAddr = "192.168.0.42:12345"
	reqC := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
	reqC.RemoteAddr = "192.168.1.10:12345"

	groupA, scopeA := groupForRequest(reqA, false)
	groupB, scopeB := groupForRequest(reqB, false)
	groupC, _ := groupForRequest(reqC, false)

	if scopeA != "lan" || scopeB != "lan" {
		t.Fatalf("scopes = %q, %q; want lan", scopeA, scopeB)
	}
	if groupA != groupB {
		t.Fatalf("same /24 subnet produced different groups: %q vs %q", groupA, groupB)
	}
	if groupA == groupC {
		t.Fatalf("different /24 subnets produced same group: %q", groupA)
	}

	pubA := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
	pubA.RemoteAddr = "203.0.113.5:40000"
	pubB := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
	pubB.RemoteAddr = "203.0.113.5:50000"
	gPubA, sPubA := groupForRequest(pubA, false)
	gPubB, _ := groupForRequest(pubB, false)
	if sPubA != "network" || gPubA != gPubB {
		t.Fatalf("public IP grouping = (%q,%q) vs %q", gPubA, sPubA, gPubB)
	}
}

func TestNearbyPresenceBusyStatusAndInviteFlow(t *testing.T) {
	hub := NewHub(false)
	devA, err := hub.register("lan:192.168.0.0/24", "lan", "desktop", "Chrome", "Mint Robin")
	if err != nil {
		t.Fatalf("register(A) error = %v", err)
	}
	if devA.info.Name != "Mint Robin" {
		t.Fatalf("devA.info.Name = %q, want Mint Robin", devA.info.Name)
	}
	devB, err := hub.register("lan:192.168.0.0/24", "lan", "phone", "Firefox", "")
	if err != nil {
		t.Fatalf("register(B) error = %v", err)
	}
	// Drain welcome and peer updates.
	for _, c := range []*client{devA, devB} {
		for len(c.outbound) > 0 {
			<-c.outbound
		}
	}

	// Device B becomes busy -> Device A receives updated peer list with B marked busy.
	hub.handleMessage(devB, ClientMessage{Type: "status", Status: "busy"})
	update := <-devA.outbound
	if update.Type != "peers" || len(update.Peers) != 1 || update.Peers[0].Status != "busy" {
		t.Fatalf("devA received %#v, want peers with B busy", update)
	}

	// Device A tries to invite busy Device B -> rejected with invite_error.
	hub.handleMessage(devA, ClientMessage{Type: "invite", To: devB.info.ID, Mode: "quick_send", Code: "1234566", FileCount: 1})
	errMsg := <-devA.outbound
	if errMsg.Type != "invite_error" || errMsg.To != devB.info.ID {
		t.Fatalf("devA received %#v, want invite_error for busy target", errMsg)
	}

	// Device B becomes available again -> invite succeeds and response relays back.
	hub.handleMessage(devB, ClientMessage{Type: "status", Status: "available"})
	<-devA.outbound // peers update
	hub.handleMessage(devA, ClientMessage{Type: "invite", To: devB.info.ID, Mode: "quick_send", Code: "1234566", FileCount: 2})
	inv := <-devB.outbound
	if inv.Type != "invite" || inv.From != devA.info.ID || inv.Code != "1234566" || inv.FileCount != 2 {
		t.Fatalf("devB received %#v, want invite from A", inv)
	}

	hub.handleMessage(devB, ClientMessage{Type: "invite_response", To: devA.info.ID, Accepted: true})
	resp := <-devA.outbound
	if resp.Type != "invite_response" || resp.From != devB.info.ID || resp.Accepted == nil || !*resp.Accepted {
		t.Fatalf("devA received %#v, want accepted invite_response", resp)
	}

	hub.unregister(devB)
	afterLeave := <-devA.outbound
	if afterLeave.Type != "peers" || len(afterLeave.Peers) != 0 {
		t.Fatalf("devA received %#v after B left, want empty peers", afterLeave)
	}
}

func TestLocalModeUnifiesDualStackAndLoopbackIntoOneLANGroup(t *testing.T) {
	addrs := []string{
		"127.0.0.1:50000",
		"[::1]:50001",
		"192.168.1.42:50002",
		"10.0.0.8:50003",
		"[fe80::1]:50004",
		"[fd12:3456:789a::1]:50005",
	}
	for _, remote := range addrs {
		req := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
		req.RemoteAddr = remote
		group, scope := groupForRequestMode(req, false, true)
		if group != "lan:local" || scope != "lan" {
			t.Fatalf("localMode(%s) = (%q, %q), want (lan:local, lan)", remote, group, scope)
		}
	}
	// Public IPs still stay isolated by exact IP even if localMode is set.
	pub := httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", nil)
	pub.RemoteAddr = "203.0.113.5:50000"
	if group, scope := groupForRequestMode(pub, false, true); group != "pub:203.0.113.5" || scope != "network" {
		t.Fatalf("localMode(public) = (%q, %q)", group, scope)
	}
}

func TestMultiInstanceBrokerSharesPresenceAndInvites(t *testing.T) {
	broker := NewInMemoryBroker()
	hubA := NewHub(false)
	hubB := NewHub(false)
	defer hubA.Close()
	defer hubB.Close()
	if err := hubA.SetBroker(broker); err != nil {
		t.Fatalf("hubA.SetBroker: %v", err)
	}
	if err := hubB.SetBroker(broker); err != nil {
		t.Fatalf("hubB.SetBroker: %v", err)
	}

	devA, err := hubA.register("pub:203.0.113.9", "network", "desktop", "Chrome", "Laptop")
	if err != nil {
		t.Fatalf("register A: %v", err)
	}
	<-devA.outbound // welcome

	devB, err := hubB.register("pub:203.0.113.9", "network", "phone", "Safari", "Phone")
	if err != nil {
		t.Fatalf("register B: %v", err)
	}

	// Wait for async broker propagation to both hubs.
	waitMsg := func(ch <-chan ServerMessage, wantType string) ServerMessage {
		t.Helper()
		deadline := time.After(2 * time.Second)
		for {
			select {
			case msg := <-ch:
				if msg.Type == wantType {
					return msg
				}
			case <-deadline:
				t.Fatalf("timed out waiting for %q", wantType)
			}
		}
	}

	// devA should hear about devB via the broker.
	peersA := waitMsg(devA.outbound, "peers")
	if len(peersA.Peers) != 1 || peersA.Peers[0].ID != devB.info.ID {
		t.Fatalf("hubA peers = %+v, want devB (%s)", peersA.Peers, devB.info.ID)
	}

	// devA invites remote devB across instances.
	hubA.handleMessage(devA, ClientMessage{Type: "invite", To: devB.info.ID, Mode: "quick_send", Code: "1234566", FileCount: 3})
	inv := waitMsg(devB.outbound, "invite")
	if inv.From != devA.info.ID || inv.Code != "1234566" || inv.FileCount != 3 {
		t.Fatalf("remote invite = %+v", inv)
	}

	// devB accepts -> devA receives invite_response across instances.
	hubB.handleMessage(devB, ClientMessage{Type: "invite_response", To: devA.info.ID, Accepted: true})
	resp := waitMsg(devA.outbound, "invite_response")
	if resp.From != devB.info.ID || resp.Accepted == nil || !*resp.Accepted {
		t.Fatalf("remote invite_response = %+v", resp)
	}

	// devB disconnects -> devA sees empty peers.
	hubB.unregister(devB)
	after := waitMsg(devA.outbound, "peers")
	if len(after.Peers) != 0 {
		t.Fatalf("hubA peers after B left = %+v, want empty", after.Peers)
	}
}
