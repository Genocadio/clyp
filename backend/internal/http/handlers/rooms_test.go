package handlers

import (
	"bytes"
	"clyp.app/backend/internal/damm"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/rooms"
)

func TestSenderCodeReservationAndReceiverApprovalAPI(t *testing.T) {
	hub := rooms.NewHub(nil)
	handler := NewRoomHandlers(hub, nil, nil)
	router := chi.NewRouter()
	router.Post("/v1/rooms", handler.Create)
	router.Post("/v1/rooms/join-requests", handler.RequestJoin)
	router.Get("/v1/rooms/{roomID}/join-requests", handler.ListPending)
	router.Post("/v1/rooms/{roomID}/join-requests/{requestID}/approve", handler.DecideJoin(true))

	create := httptest.NewRecorder()
	router.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/v1/rooms", bytes.NewBufferString("{}")))
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d: %s", create.Code, http.StatusCreated, create.Body.String())
	}

	var created rooms.Created
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created reservation: %v", err)
	}
	if len(created.Room.Code) != 7 || !damm.Valid(created.Room.Code) {
		t.Fatalf("reserved code = %q, want six digits plus a check digit", created.Room.Code)
	}

	body, _ := json.Marshal(map[string]string{"code": created.Room.Code})
	join := httptest.NewRecorder()
	router.ServeHTTP(join, httptest.NewRequest(http.MethodPost, "/v1/rooms/join-requests", bytes.NewReader(body)))
	if join.Code != http.StatusAccepted {
		t.Fatalf("join status = %d, want %d: %s", join.Code, http.StatusAccepted, join.Body.String())
	}
	var requested struct {
		Request rooms.JoinRequest `json:"request"`
	}
	if err := json.Unmarshal(join.Body.Bytes(), &requested); err != nil {
		t.Fatalf("decode join request: %v", err)
	}
	if requested.Request.Status != "pending" {
		t.Fatalf("join status = %q, want pending", requested.Request.Status)
	}

	pending := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+created.Room.ID+"/join-requests", http.NoBody)
	request.Header.Set("Authorization", "Bearer "+created.ParticipantToken)
	router.ServeHTTP(pending, request)
	if pending.Code != http.StatusOK {
		t.Fatalf("list pending status = %d, want %d: %s", pending.Code, http.StatusOK, pending.Body.String())
	}

	approve := httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/v1/rooms/"+created.Room.ID+"/join-requests/"+requested.Request.ID+"/approve", http.NoBody)
	request.Header.Set("Authorization", "Bearer "+created.ParticipantToken)
	router.ServeHTTP(approve, request)
	if approve.Code != http.StatusOK {
		t.Fatalf("approve status = %d, want %d: %s", approve.Code, http.StatusOK, approve.Body.String())
	}
	if _, err := hub.IssueTicket(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("room was not activated by sender approval: %v", err)
	}
}

func TestRoomICECredentialsReturnsEmptyArrayWithoutConfiguredServers(t *testing.T) {
	hub := rooms.NewHub(nil)
	handler := NewRoomHandlers(hub, nil, nil)
	router := chi.NewRouter()
	router.Post("/v1/rooms", handler.Create)
	router.Get("/v1/rooms/{roomID}/ice-servers", handler.ICECredentials)

	create := httptest.NewRecorder()
	router.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/v1/rooms", bytes.NewBufferString("{}")))
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d: %s", create.Code, http.StatusCreated, create.Body.String())
	}
	var created rooms.Created
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created reservation: %v", err)
	}
	if _, err := hub.Activate(created.Room.ID, created.ParticipantToken); err != nil {
		t.Fatalf("activate room: %v", err)
	}

	ice := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/v1/rooms/"+created.Room.ID+"/ice-servers", http.NoBody)
	request.Header.Set("Authorization", "Bearer "+created.ParticipantToken)
	router.ServeHTTP(ice, request)
	if ice.Code != http.StatusOK {
		t.Fatalf("ICE status = %d, want %d: %s", ice.Code, http.StatusOK, ice.Body.String())
	}
	var response struct {
		ICEServers []json.RawMessage `json:"ice_servers"`
	}
	if err := json.Unmarshal(ice.Body.Bytes(), &response); err != nil {
		t.Fatalf("decode ICE response: %v", err)
	}
	if response.ICEServers == nil || len(response.ICEServers) != 0 {
		t.Fatalf("ice_servers = %s, want an empty array", ice.Body.String())
	}
}

func TestRoomPINAPIRequiresPINBeforeCreatingJoinRequest(t *testing.T) {
	hub := rooms.NewHub(nil)
	handler := NewRoomHandlers(hub, nil, nil)
	router := chi.NewRouter()
	router.Post("/v1/rooms", handler.Create)
	router.Patch("/v1/rooms/{roomID}/pin", handler.SetPIN)
	router.Post("/v1/rooms/join-requests", handler.RequestJoin)

	create := httptest.NewRecorder()
	router.ServeHTTP(create, httptest.NewRequest(http.MethodPost, "/v1/rooms", bytes.NewBufferString("{}")))
	if create.Code != http.StatusCreated {
		t.Fatalf("create status = %d, want %d: %s", create.Code, http.StatusCreated, create.Body.String())
	}
	var created rooms.Created
	if err := json.Unmarshal(create.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created reservation: %v", err)
	}

	setPIN := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPatch, "/v1/rooms/"+created.Room.ID+"/pin", bytes.NewBufferString(`{"pin":"4821"}`))
	request.Header.Set("Authorization", "Bearer "+created.ParticipantToken)
	router.ServeHTTP(setPIN, request)
	if setPIN.Code != http.StatusNoContent {
		t.Fatalf("set PIN status = %d, want %d: %s", setPIN.Code, http.StatusNoContent, setPIN.Body.String())
	}

	joinWithoutPIN := httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/v1/rooms/join-requests", bytes.NewBufferString(`{"code":"`+created.Room.Code+`"}`))
	router.ServeHTTP(joinWithoutPIN, request)
	if joinWithoutPIN.Code != http.StatusUnauthorized || !bytes.Contains(joinWithoutPIN.Body.Bytes(), []byte(`"pin_required"`)) {
		t.Fatalf("join without PIN = %d %s, want PIN required", joinWithoutPIN.Code, joinWithoutPIN.Body.String())
	}

	joinWithPIN := httptest.NewRecorder()
	request = httptest.NewRequest(http.MethodPost, "/v1/rooms/join-requests", bytes.NewBufferString(`{"code":"`+created.Room.Code+`","pin":"4821"}`))
	router.ServeHTTP(joinWithPIN, request)
	if joinWithPIN.Code != http.StatusAccepted {
		t.Fatalf("join with PIN status = %d, want %d: %s", joinWithPIN.Code, http.StatusAccepted, joinWithPIN.Body.String())
	}
}
