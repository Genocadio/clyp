package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/abuse"
	"clyp.app/backend/internal/capabilities"
	sqlitedb "clyp.app/backend/internal/db/sqlite"
	"clyp.app/backend/internal/downloads"
	downloadservice "clyp.app/backend/internal/downloads/service"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/signaling"
	"clyp.app/backend/internal/transfers"
	"clyp.app/backend/internal/turn"
)

type recipientAuthenticatorStub struct {
	share      sessions.Share
	capability capabilities.Capability
}

func (a recipientAuthenticatorStub) AuthenticateRecipient(context.Context, string) (sessions.Share, capabilities.Capability, error) {
	return a.share, a.capability, nil
}

type managementAuthenticatorStub struct {
	share      sessions.Share
	capability capabilities.Capability
}

func (a managementAuthenticatorStub) Authenticate(context.Context, string) (sessions.Share, capabilities.Capability, error) {
	return a.share, a.capability, nil
}

// durableTransferStub accepts session writes so a test can drive the create
// handler without a database. It implements the durable and completion
// interfaces that NewTransferHandlers derives from one value.
type durableTransferStub struct{}

func (durableTransferStub) CreateSession(context.Context, transfers.Session) error { return nil }

func (durableTransferStub) LoadSessions(context.Context) ([]transfers.Session, error) {
	return nil, nil
}

func (durableTransferStub) SaveSession(context.Context, transfers.Session) error { return nil }

func (durableTransferStub) RequestRecipientJoin(context.Context, string, capabilities.Capability) (transfers.JoinRequest, error) {
	return transfers.JoinRequest{}, nil
}

func (durableTransferStub) ListPendingRecipientJoins(context.Context, string, string) ([]transfers.JoinRequest, error) {
	return nil, nil
}

func (durableTransferStub) ApproveRecipientJoin(context.Context, string, string, string) (transfers.JoinRequest, error) {
	return transfers.JoinRequest{}, nil
}

func (durableTransferStub) RejectRecipientJoin(context.Context, string, string, string) (transfers.JoinRequest, error) {
	return transfers.JoinRequest{}, nil
}

func (durableTransferStub) CompleteDirect(context.Context, transfers.Session, string, string) (sessions.Item, sessions.Share, error) {
	return sessions.Item{}, sessions.Share{}, nil
}

type capabilityValidatorStub struct {
	err error
}

func (v capabilityValidatorStub) ValidateCapabilityHash(context.Context, string, string, [32]byte, capabilities.Kind, capabilities.Permission) error {
	return v.err
}

type turnIssuerStub struct{}

func (turnIssuerStub) IssueWithPolicy(string, time.Time, bool) ([]turn.ICEServer, error) {
	return nil, nil
}

func (turnIssuerStub) SupportsRelayOnly() bool { return false }

func TestCreateTransferRejectsMoreActiveSessionsThanPerIPLimit(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	shareExpiry := now.Add(time.Hour)
	share := sessions.Share{
		ID:        "shr_test",
		Status:    sessions.StatusActive,
		ExpiresAt: &shareExpiry,
	}
	owner := capabilities.Capability{
		ID:          "cap_owner",
		ShareID:     share.ID,
		Kind:        capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute),
		ExpiresAt:   shareExpiry,
	}
	hub := signaling.NewHubWithLimits(func() time.Time { return now }, signaling.Limits{
		SessionLifetime:  time.Hour,
		MaxSessionsPerIP: 1,
	})
	handler := NewTransferHandlers(hub, nil, durableTransferStub{}, turnIssuerStub{}, nil)
	handler.now = func() time.Time { return now }

	throttle := middleware.NewThrottle(abuse.NewLimiter(nil), false)
	create := middleware.RequireManagement(
		managementAuthenticatorStub{share: share, capability: owner},
		capabilities.PermissionInvite,
	)(http.HandlerFunc(handler.Create))
	create = throttle.PerIP("transfers.create", abuse.Policy{Limit: 10, Window: time.Minute})(create)

	body := `{"route":"direct","file":{"name":"a.bin","content_type":"application/octet-stream","size":1,"sha256":"` + strings.Repeat("a", 64) + `"}}`
	createTransfer := func(remoteAddr string, want int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/shares/"+share.ID+"/transfers", strings.NewReader(body))
		request.RemoteAddr = remoteAddr
		request.Header.Set("Authorization", "Bearer owner-token")
		response := httptest.NewRecorder()
		create.ServeHTTP(response, request)
		if response.Code != want {
			t.Fatalf("POST transfer from %s status = %d, want %d; body = %s", remoteAddr, response.Code, want, response.Body)
		}
	}

	createTransfer("203.0.113.7:4000", http.StatusCreated)
	createTransfer("203.0.113.7:4001", http.StatusTooManyRequests)
	// A different client address is counted on its own.
	createTransfer("198.51.100.9:4000", http.StatusCreated)
}

func TestCreateTransferStoresDurableSessionBeforeSenderTicket(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("sqlitedb.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	share, err := sessions.NewShare(now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now, time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	if err := store.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}
	owner := capabilities.Capability{
		ID: "cap_owner", ShareID: share.ID, Kind: capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	_, owner.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(owner) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, owner); err != nil {
		t.Fatalf("Capabilities().Create(owner) error = %v", err)
	}

	hub := signaling.NewHubWithLimits(func() time.Time { return now }, signaling.Limits{SessionLifetime: time.Hour})
	transferService := transfers.NewService(store, transfers.Limits{}, func() time.Time { return now })
	hub.SetSessionCreator(transferService.CreateSessionWithSenderTicket)
	hub.SetSessionPersister(transferService.SaveSession)
	hub.SetTicketStore(transferService.PersistTicket,
		func(context.Context, string, [32]byte, time.Time) (string, string, string, string, string, [32]byte, error) {
			return "", "", "", "", "", [32]byte{}, signaling.ErrUnauthenticated
		})

	handler := NewTransferHandlers(hub, nil, transferService, turnIssuerStub{}, nil)
	handler.now = func() time.Time { return now }
	create := middleware.RequireManagement(
		managementAuthenticatorStub{share: share, capability: owner},
		capabilities.PermissionInvite,
	)(http.HandlerFunc(handler.Create))

	body := `{"route":"direct","file":{"name":"a.bin","content_type":"application/octet-stream","size":1,"sha256":"` + strings.Repeat("a", 64) + `"}}`
	request := httptest.NewRequest(http.MethodPost, "/v1/shares/"+share.ID+"/transfers", strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer owner-token")
	response := httptest.NewRecorder()
	create.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST transfer status = %d, want %d; body = %s", response.Code, http.StatusCreated, response.Body)
	}

	var created createTransferResponse
	if err := json.Unmarshal(response.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal create response: %v", err)
	}
	if created.SenderTicket.Token == "" {
		t.Fatal("sender ticket is empty")
	}
	persisted, err := transferService.LoadSessions(ctx)
	if err != nil {
		t.Fatalf("LoadSessions() error = %v", err)
	}
	found := false
	for _, session := range persisted {
		if session.ID == created.Transfer.ID {
			found = true
		}
	}
	if !found {
		t.Fatalf("created transfer %q was not persisted", created.Transfer.ID)
	}
}

func TestRecipientICECredentialsDoesNotMutateBoundTransfer(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	shareExpiry := now.Add(time.Hour)
	share := sessions.Share{
		ID:        "shr_test",
		Status:    sessions.StatusActive,
		ExpiresAt: &shareExpiry,
	}
	owner := capabilities.Capability{
		ID:          "cap_owner",
		ShareID:     share.ID,
		Kind:        capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute),
		ExpiresAt:   shareExpiry,
	}
	recipient := capabilities.Capability{
		ID:          "cap_recipient",
		ShareID:     share.ID,
		Kind:        capabilities.KindRecipient,
		Permissions: []capabilities.Permission{capabilities.PermissionDownload},
		CreatedAt:   now.Add(-time.Minute),
		ExpiresAt:   shareExpiry,
	}
	hub := signaling.NewHub(func() time.Time { return now })
	session, _, err := hub.CreateSession(share.ID, owner, transfers.RouteDirect, shareExpiry)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	approveTestRecipient(t, hub, session.ID, owner, recipient)
	if _, err := hub.IssueTicket(session.ID, recipient, signaling.RoleRecipient); err != nil {
		t.Fatalf("IssueTicket(recipient) error = %v", err)
	}
	before, err := hub.Session(session.ID)
	if err != nil {
		t.Fatalf("Session(before) error = %v", err)
	}

	handler := NewTransferHandlers(hub, nil, nil, turnIssuerStub{}, nil)
	handler.now = func() time.Time { return now }
	router := chi.NewRouter()
	router.With(
		middleware.RequireRecipient(recipientAuthenticatorStub{share: share, capability: recipient}, capabilities.PermissionDownload),
	).Get("/v1/shares/{id}/transfers/{transferID}/recipient-ice-servers", handler.ICECredentials)
	request := httptest.NewRequest(
		http.MethodGet,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/recipient-ice-servers",
		nil,
	)
	request.Header.Set("Authorization", "Bearer recipient-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET recipient ICE credentials status = %d, body = %s", response.Code, response.Body)
	}
	if response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("Cache-Control = %q, want no-store", response.Header().Get("Cache-Control"))
	}
	after, err := hub.Session(session.ID)
	if err != nil {
		t.Fatalf("Session(after) error = %v", err)
	}
	if !reflect.DeepEqual(after, before) {
		t.Fatalf("recipient ICE GET mutated transfer:\nbefore: %+v\nafter:  %+v", before, after)
	}
}

func TestRecipientICECredentialsRejectsUnboundCapabilityWithoutBinding(t *testing.T) {
	now := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	shareExpiry := now.Add(time.Hour)
	share := sessions.Share{ID: "shr_test", Status: sessions.StatusActive, ExpiresAt: &shareExpiry}
	owner := capabilities.Capability{
		ID: "cap_owner", ShareID: share.ID, Kind: capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: shareExpiry,
	}
	recipient := capabilities.Capability{
		ID: "cap_recipient", ShareID: share.ID, Kind: capabilities.KindRecipient,
		Permissions: []capabilities.Permission{capabilities.PermissionDownload},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: shareExpiry,
	}
	hub := signaling.NewHub(func() time.Time { return now })
	session, _, err := hub.CreateSession(share.ID, owner, transfers.RouteDirect, shareExpiry)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	handler := NewTransferHandlers(hub, nil, nil, turnIssuerStub{}, nil)
	handler.now = func() time.Time { return now }
	router := chi.NewRouter()
	router.With(
		middleware.RequireRecipient(recipientAuthenticatorStub{share: share, capability: recipient}, capabilities.PermissionDownload),
	).Get("/v1/shares/{id}/transfers/{transferID}/recipient-ice-servers", handler.ICECredentials)
	request := httptest.NewRequest(
		http.MethodGet,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/recipient-ice-servers",
		nil,
	)
	request.Header.Set("Authorization", "Bearer recipient-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("GET recipient ICE credentials status = %d, want %d; body = %s", response.Code, http.StatusForbidden, response.Body)
	}
	after, err := hub.Session(session.ID)
	if err != nil {
		t.Fatalf("Session(after) error = %v", err)
	}
	if after.RecipientCapabilityID != "" {
		t.Fatalf("recipient ICE GET bound capability %q", after.RecipientCapabilityID)
	}
}

func TestRecipientApprovalReservesSharedDeliveryCapacity(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	store, err := sqlitedb.Open(filepath.Join(t.TempDir(), "clyp.db"))
	if err != nil {
		t.Fatalf("sqlitedb.Open() error = %v", err)
	}
	t.Cleanup(func() {
		if err := store.Close(); err != nil {
			t.Errorf("Close() error = %v", err)
		}
	})
	share, err := sessions.NewShare(now.Add(-time.Hour), now.Add(time.Hour))
	if err != nil {
		t.Fatalf("NewShare() error = %v", err)
	}
	if err := share.BeginUploading(now); err != nil {
		t.Fatalf("BeginUploading() error = %v", err)
	}
	if err := share.Activate(now, time.Hour, 24*time.Hour); err != nil {
		t.Fatalf("Activate() error = %v", err)
	}
	limit := 1
	share.DownloadLimit = &limit
	if err := store.Shares().Create(ctx, share); err != nil {
		t.Fatalf("Shares().Create() error = %v", err)
	}
	owner := capabilities.Capability{
		ID: "cap_owner", ShareID: share.ID, Kind: capabilities.KindManagement,
		Permissions: []capabilities.Permission{capabilities.PermissionInvite},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	recipient := capabilities.Capability{
		ID: "cap_recipient", ShareID: share.ID, Kind: capabilities.KindRecipient,
		Permissions: []capabilities.Permission{capabilities.PermissionDownload},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	_, owner.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(owner) error = %v", err)
	}
	_, recipient.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(recipient) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, owner); err != nil {
		t.Fatalf("Capabilities().Create(owner) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, recipient); err != nil {
		t.Fatalf("Capabilities().Create(recipient) error = %v", err)
	}
	hub := signaling.NewHub(func() time.Time { return now })
	session, _, err := hub.CreateSession(share.ID, owner, transfers.RouteDirect, *share.ExpiresAt)
	if err != nil {
		t.Fatalf("CreateSession() error = %v", err)
	}
	reservations := downloadservice.NewService(store, nil, downloadservice.Limits{
		MaxConcurrent: 5,
		LeaseLifetime: time.Minute,
	}, func() time.Time { return now })
	transferService := transfers.NewService(store, transfers.Limits{}, func() time.Time { return now }, reservations)
	if err := transferService.CreateSession(ctx, session); err != nil {
		t.Fatalf("TransferService.CreateSession() error = %v", err)
	}
	hub.SetSessionPersister(transferService.SaveSession)
	handler := NewTransferHandlers(hub, capabilityValidatorStub{}, transferService, turnIssuerStub{}, reservations)
	handler.now = func() time.Time { return now }
	router := chi.NewRouter()
	router.With(
		middleware.RequireRecipient(recipientAuthenticatorStub{share: share, capability: recipient}, capabilities.PermissionDownload),
	).Post("/v1/shares/{id}/transfers/{transferID}/join-requests", handler.RequestRecipientJoin)
	router.With(
		middleware.RequireManagement(managementAuthenticatorStub{share: share, capability: owner}, capabilities.PermissionInvite),
	).Post("/v1/shares/{id}/transfers/{transferID}/join-requests/{requestID}/approve", handler.ApproveRecipientJoin)
	router.With(
		middleware.RequireManagement(managementAuthenticatorStub{share: share, capability: owner}, capabilities.PermissionInvite),
	).Get("/v1/shares/{id}/transfers/{transferID}/join-requests", handler.ListRecipientJoinRequests)
	router.With(
		middleware.RequireRecipient(recipientAuthenticatorStub{share: share, capability: recipient}, capabilities.PermissionDownload),
	).Post("/v1/shares/{id}/transfers/{transferID}/recipient-ticket", handler.RecipientTicket)

	request := httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/join-requests",
		nil,
	)
	request.Header.Set("Authorization", "Bearer recipient-token")
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("POST recipient join request status = %d, body = %s", response.Code, response.Body)
	}
	if _, err := store.Downloads().GetByTransferID(ctx, session.ID); err == nil {
		t.Fatal("recipient join request reserved delivery capacity before sender approval")
	}

	var joinRequest joinRequestEnvelope
	if err := json.Unmarshal(response.Body.Bytes(), &joinRequest); err != nil {
		t.Fatalf("unmarshal join request: %v", err)
	}
	restoredSessions, err := transferService.LoadSessions(ctx)
	if err != nil {
		t.Fatalf("LoadSessions() error = %v", err)
	}
	restoredHub := signaling.NewHub(func() time.Time { return now })
	if err := restoredHub.RestoreSessions(restoredSessions); err != nil {
		t.Fatalf("RestoreSessions() error = %v", err)
	}
	restoredHub.SetSessionPersister(transferService.SaveSession)
	hub = restoredHub
	handler.hub = restoredHub
	request = httptest.NewRequest(
		http.MethodGet,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/join-requests",
		nil,
	)
	request.Header.Set("Authorization", "Bearer owner-token")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	var pending joinRequestsResponse
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &pending) != nil ||
		len(pending.Requests) != 1 || pending.Requests[0].ID != joinRequest.Request.ID {
		t.Fatalf("GET pending join requests status = %d, body = %s", response.Code, response.Body)
	}

	request = httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/recipient-ticket",
		nil,
	)
	request.Header.Set("Authorization", "Bearer recipient-token")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("POST recipient ticket before approval status = %d, want %d", response.Code, http.StatusForbidden)
	}

	request = httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/join-requests/"+joinRequest.Request.ID+"/approve",
		nil,
	)
	request.Header.Set("Authorization", "Bearer owner-token")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST approve join request status = %d, body = %s", response.Code, response.Body)
	}
	reservation, err := store.Downloads().GetByTransferID(ctx, session.ID)
	if err != nil {
		t.Fatalf("GetByTransferID() after approval error = %v", err)
	}
	if reservation.Route != downloads.RouteDirect || reservation.Status != downloads.StatusActive ||
		reservation.CapabilityID != recipient.ID {
		t.Fatalf("direct reservation = %+v", reservation)
	}
	reservationID := reservation.ID
	request = httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/join-requests/"+joinRequest.Request.ID+"/approve",
		nil,
	)
	request.Header.Set("Authorization", "Bearer owner-token")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("POST approve join request retry status = %d, body = %s", response.Code, response.Body)
	}
	repeatedReservation, err := store.Downloads().GetByTransferID(ctx, session.ID)
	if err != nil || repeatedReservation.ID != reservationID {
		t.Fatalf("repeated approval reservation = %+v, %v; want ID %q", repeatedReservation, err, reservationID)
	}

	request = httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+session.ID+"/recipient-ticket",
		nil,
	)
	request.Header.Set("Authorization", "Bearer recipient-token")
	response = httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != http.StatusCreated {
		t.Fatalf("POST recipient ticket status = %d, body = %s", response.Code, response.Body)
	}

	otherRecipient := capabilities.Capability{
		ID: "cap_other_recipient", ShareID: share.ID, Kind: capabilities.KindRecipient,
		Permissions: []capabilities.Permission{capabilities.PermissionDownload},
		CreatedAt:   now.Add(-time.Minute), ExpiresAt: *share.ExpiresAt,
	}
	_, otherRecipient.TokenHash, err = capabilities.GenerateToken()
	if err != nil {
		t.Fatalf("GenerateToken(other recipient) error = %v", err)
	}
	if err := store.Capabilities().Create(ctx, otherRecipient); err != nil {
		t.Fatalf("Capabilities().Create(other recipient) error = %v", err)
	}
	otherSession, _, err := hub.CreateSession(share.ID, owner, transfers.RouteDirect, *share.ExpiresAt)
	if err != nil {
		t.Fatalf("CreateSession(other recipient) error = %v", err)
	}
	if err := transferService.CreateSession(ctx, otherSession); err != nil {
		t.Fatalf("TransferService.CreateSession(other recipient) error = %v", err)
	}
	otherRouter := chi.NewRouter()
	otherRouter.With(
		middleware.RequireRecipient(recipientAuthenticatorStub{share: share, capability: otherRecipient}, capabilities.PermissionDownload),
	).Post("/v1/shares/{id}/transfers/{transferID}/join-requests", handler.RequestRecipientJoin)
	otherRouter.With(
		middleware.RequireManagement(managementAuthenticatorStub{share: share, capability: owner}, capabilities.PermissionInvite),
	).Post("/v1/shares/{id}/transfers/{transferID}/join-requests/{requestID}/approve", handler.ApproveRecipientJoin)
	request = httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+otherSession.ID+"/join-requests",
		nil,
	)
	request.Header.Set("Authorization", "Bearer other-recipient-token")
	response = httptest.NewRecorder()
	otherRouter.ServeHTTP(response, request)
	if response.Code != http.StatusAccepted {
		t.Fatalf("POST second join request status = %d, body = %s", response.Code, response.Body)
	}
	if err := json.Unmarshal(response.Body.Bytes(), &joinRequest); err != nil {
		t.Fatalf("unmarshal second join request: %v", err)
	}
	request = httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/"+share.ID+"/transfers/"+otherSession.ID+"/join-requests/"+joinRequest.Request.ID+"/approve",
		nil,
	)
	request.Header.Set("Authorization", "Bearer owner-token")
	response = httptest.NewRecorder()
	otherRouter.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Fatalf("POST approve over quota status = %d, want %d; body = %s", response.Code, http.StatusForbidden, response.Body)
	}
	unbound, err := hub.Session(otherSession.ID)
	if err != nil || unbound.RecipientCapabilityID != "" {
		t.Fatalf("over-quota session = %+v, %v; recipient must remain unbound", unbound, err)
	}
	if _, err := store.Downloads().GetByTransferID(ctx, otherSession.ID); err == nil {
		t.Fatal("over-quota approval left an active reservation")
	}

	item, err := sessions.NewTextItem(share.ID, "server.txt", "content", now)
	if err != nil {
		t.Fatalf("NewTextItem() error = %v", err)
	}
	if err := store.Items().Create(ctx, item); err != nil {
		t.Fatalf("Items().Create() error = %v", err)
	}
	if _, _, err := reservations.Claim(ctx, share.ID, item.ID, "cap_server"); !errors.Is(err, downloads.ErrDownloadLimitReached) {
		t.Fatalf("Claim(server while direct ticket reserved) error = %v, want ErrDownloadLimitReached", err)
	}
}

func approveTestRecipient(t *testing.T, hub *signaling.Hub, sessionID string, _ capabilities.Capability, recipient capabilities.Capability) {
	t.Helper()
	if err := hub.BindApprovedRecipient(sessionID, recipient.ID); err != nil {
		t.Fatalf("BindApprovedRecipient() error = %v", err)
	}
}
