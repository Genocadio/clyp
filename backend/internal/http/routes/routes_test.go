package routes

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/http/handlers"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/metrics"
	webassets "clyp.app/backend/internal/web"
)

func TestShareMetadataRoutesRequireExpectedPermissions(t *testing.T) {
	tests := []struct {
		name       string
		method     string
		target     string
		permission capabilities.Permission
	}{
		{name: "get share", method: http.MethodGet, target: "/v1/shares/shr_test", permission: capabilities.PermissionView},
		{name: "list items", method: http.MethodGet, target: "/v1/shares/shr_test/items", permission: capabilities.PermissionView},
		{name: "patch share", method: http.MethodPatch, target: "/v1/shares/shr_test", permission: capabilities.PermissionEdit},
		{name: "delete share", method: http.MethodDelete, target: "/v1/shares/shr_test", permission: capabilities.PermissionDelete},
		{name: "create transfer", method: http.MethodPost, target: "/v1/shares/shr_test/transfers", permission: capabilities.PermissionInvite},
		{name: "sender ticket", method: http.MethodPost, target: "/v1/shares/shr_test/transfers/trf_test/sender-ticket", permission: capabilities.PermissionInvite},
		{name: "sender ICE servers", method: http.MethodGet, target: "/v1/shares/shr_test/transfers/trf_test/sender-ice-servers", permission: capabilities.PermissionInvite},
		{name: "list recipient join requests", method: http.MethodGet, target: "/v1/shares/shr_test/transfers/trf_test/join-requests", permission: capabilities.PermissionInvite},
		{name: "approve recipient join request", method: http.MethodPost, target: "/v1/shares/shr_test/transfers/trf_test/join-requests/jnr_test/approve", permission: capabilities.PermissionInvite},
		{name: "reject recipient join request", method: http.MethodPost, target: "/v1/shares/shr_test/transfers/trf_test/join-requests/jnr_test/reject", permission: capabilities.PermissionInvite},
		{name: "cancel transfer", method: http.MethodDelete, target: "/v1/shares/shr_test/transfers/trf_test", permission: capabilities.PermissionInvite},
		{name: "complete transfer", method: http.MethodPost, target: "/v1/shares/shr_test/transfers/trf_test/complete", permission: capabilities.PermissionDownload},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var gotPermission capabilities.Permission
			called := false

			auth := func(permission capabilities.Permission) func(http.Handler) http.Handler {
				return func(next http.Handler) http.Handler {
					return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						gotPermission = permission
						next.ServeHTTP(w, r)
					})
				}
			}

			handler := func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			}

			router := New(Deps{
				Logger:                    slog.New(slog.NewTextHandler(io.Discard, nil)),
				ManagementAuth:            auth,
				RecipientAuth:             auth,
				GetShare:                  handler,
				UpdateShare:               handler,
				DeleteShare:               handler,
				ListShareItems:            handler,
				CreateTransfer:            handler,
				SenderTransferTicket:      handler,
				SenderICECredentials:      handler,
				ListRecipientJoinRequests: handler,
				ApproveRecipientJoin:      handler,
				RejectRecipientJoin:       handler,
				CancelTransfer:            handler,
				CompleteTransfer:          handler,
			})

			recorder := httptest.NewRecorder()
			router.ServeHTTP(recorder, httptest.NewRequest(tt.method, tt.target, http.NoBody))

			if !called {
				t.Fatalf("%s %s did not reach the handler", tt.method, tt.target)
			}
			if gotPermission != tt.permission {
				t.Errorf("permission = %q, want %q", gotPermission, tt.permission)
			}
		})
	}
}

func TestRoomRoutesAreMounted(t *testing.T) {
	handler := func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}
	auth := func(_ capabilities.Permission) func(http.Handler) http.Handler {
		return func(next http.Handler) http.Handler { return next }
	}
	router := New(Deps{
		Logger:                 slog.New(slog.NewTextHandler(io.Discard, nil)),
		ManagementAuth:         auth,
		CreateRoom:             handler,
		ActivateRoom:           handler,
		UpgradeRoom:            handler,
		ReleaseRoomReservation: handler,
		CloseRoom:              handler,
		LeaveRoom:              handler,
		BindRoomLinkCode:       handler,
		RequestRoomJoin:        handler,
		RoomJoinStatus:         handler,
		RequestRoomRejoin:      handler,
		ListRoomJoins:          handler,
		ApproveRoomJoin:        handler,
		RejectRoomJoin:         handler,
		ListRoomParticipants:   handler,
		RemoveRoomParticipant:  handler,
		RoomTicket:             handler,
		RoomICEServers:         handler,
		SignalRoom:             handler,
		NearbyWS:               handler,
	})
	for _, request := range []*http.Request{
		httptest.NewRequest(http.MethodPost, "/v1/rooms", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/activate", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/upgrade", http.NoBody),
		httptest.NewRequest(http.MethodDelete, "/v1/rooms/rom_test/reservation", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/close", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/leave", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/bind-link", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/join-requests", http.NoBody),
		httptest.NewRequest(http.MethodGet, "/v1/rooms/join-requests/jrn_test", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/rejoin-requests", http.NoBody),
		httptest.NewRequest(http.MethodGet, "/v1/rooms/rom_test/join-requests", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/join-requests/jrn_test/approve", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/join-requests/jrn_test/reject", http.NoBody),
		httptest.NewRequest(http.MethodGet, "/v1/rooms/rom_test/participants", http.NoBody),
		httptest.NewRequest(http.MethodDelete, "/v1/rooms/rom_test/participants/par_test", http.NoBody),
		httptest.NewRequest(http.MethodPost, "/v1/rooms/rom_test/ticket", http.NoBody),
		httptest.NewRequest(http.MethodGet, "/v1/rooms/rom_test/ice-servers", http.NoBody),
		httptest.NewRequest(http.MethodGet, "/v1/rooms/rom_test/signal", http.NoBody),
		httptest.NewRequest(http.MethodGet, "/v1/nearby/ws", http.NoBody),
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, request)
		if response.Code != http.StatusNoContent {
			t.Errorf("%s %s status = %d, want %d", request.Method, request.URL.Path, response.Code, http.StatusNoContent)
		}
	}
}

func TestRecipientTransferTicketRequiresDownloadPermission(t *testing.T) {
	var gotPermission capabilities.Permission
	called := false
	router := New(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotPermission = permission
					next.ServeHTTP(w, r)
				})
			}
		},
		RequestRecipientJoin: func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		},
		RecipientTransferTicket: func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		},
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/shr_test/transfers/trf_test/join-requests",
		http.NoBody,
	))
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("recipient join route called=%v status=%d", called, response.Code)
	}
	if gotPermission != capabilities.PermissionDownload {
		t.Fatalf("join request permission = %q, want %q", gotPermission, capabilities.PermissionDownload)
	}

	called = false
	response = httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/shr_test/transfers/trf_test/recipient-ticket",
		http.NoBody,
	))
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("recipient ticket route called=%v status=%d", called, response.Code)
	}
	if gotPermission != capabilities.PermissionDownload {
		t.Fatalf("permission = %q, want %q", gotPermission, capabilities.PermissionDownload)
	}
}

func TestRecipientICECredentialsRequireDownloadPermission(t *testing.T) {
	var gotPermission capabilities.Permission
	called := false
	router := New(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotPermission = permission
					next.ServeHTTP(w, r)
				})
			}
		},
		RecipientICECredentials: func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		},
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(
		http.MethodGet,
		"/v1/shares/shr_test/transfers/trf_test/recipient-ice-servers",
		http.NoBody,
	))
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("recipient ICE route called=%v status=%d", called, response.Code)
	}
	if gotPermission != capabilities.PermissionDownload {
		t.Fatalf("permission = %q, want %q", gotPermission, capabilities.PermissionDownload)
	}
}

func TestCompleteTransferRequiresDownloadPermission(t *testing.T) {
	var gotPermission capabilities.Permission
	called := false
	router := New(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		RecipientAuth: func(permission capabilities.Permission) func(http.Handler) http.Handler {
			return func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					gotPermission = permission
					next.ServeHTTP(w, r)
				})
			}
		},
		CompleteTransfer: func(w http.ResponseWriter, r *http.Request) {
			called = true
			w.WriteHeader(http.StatusNoContent)
		},
	})
	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(
		http.MethodPost,
		"/v1/shares/shr_test/transfers/trf_test/complete",
		http.NoBody,
	))
	if !called || response.Code != http.StatusNoContent {
		t.Fatalf("completion route called=%v status=%d", called, response.Code)
	}
	if gotPermission != capabilities.PermissionDownload {
		t.Fatalf("permission = %q, want %q", gotPermission, capabilities.PermissionDownload)
	}
}

func TestOperationalEndpointsAreMountedAndInstrumented(t *testing.T) {
	registry := metrics.New()
	router := New(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Health: handlers.Health(),
		Ready: handlers.Ready(nil, 0,
			handlers.Check{Name: "database", Probe: func(context.Context) error { return nil }},
			handlers.Check{Name: "storage", Probe: func(context.Context) error { return nil }},
		),
		Metrics:    registry.Handler().ServeHTTP,
		Instrument: middleware.RequestMetrics(registry),
		CreateShare: func(http.ResponseWriter, *http.Request) {
			panic("test handler panic")
		},
	})

	for _, path := range []string{"/healthz", "/readyz"} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		if response.Code != http.StatusOK {
			t.Errorf("GET %s status = %d, want %d", path, response.Code, http.StatusOK)
		}
	}

	panicResponse := httptest.NewRecorder()
	router.ServeHTTP(panicResponse, httptest.NewRequest(http.MethodPost, "/v1/shares", nil))
	if panicResponse.Code != http.StatusInternalServerError {
		t.Fatalf("panicking handler status = %d, want %d", panicResponse.Code, http.StatusInternalServerError)
	}

	response := httptest.NewRecorder()
	router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if response.Code != http.StatusOK {
		t.Fatalf("GET /metrics status = %d, want %d", response.Code, http.StatusOK)
	}
	for _, want := range []string{`route="/healthz"`, `route="/readyz"`, `route="/v1/shares",status="500"`} {
		if !strings.Contains(response.Body.String(), want) {
			t.Errorf("/metrics output does not contain %q:\n%s", want, response.Body.String())
		}
	}
}

func TestRouterServesStaticFrontendAndDoesNotMaskAPINotFound(t *testing.T) {
	router := New(Deps{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		Health: handlers.Health(),
		Web: webassets.New(fstest.MapFS{
			"index.html":          {Data: []byte("frontend shell")},
			"404.html":            {Data: []byte("not found page")},
			"clyp-config.json":    {Data: []byte(`{"schemaVersion":1}`)},
			"_next/static/app.js": {Data: []byte("asset")},
		}),
	})
	for _, test := range []struct {
		path   string
		status int
		body   string
	}{
		{path: "/", status: http.StatusOK, body: "frontend shell"},
		{path: "/v1/unknown", status: http.StatusNotFound, body: "404 page not found"},
		{path: "/healthz", status: http.StatusOK, body: "ok"},
	} {
		response := httptest.NewRecorder()
		router.ServeHTTP(response, httptest.NewRequest(http.MethodGet, test.path, nil))
		if response.Code != test.status {
			t.Errorf("GET %s status = %d, want %d", test.path, response.Code, test.status)
		}
		if !strings.Contains(response.Body.String(), test.body) {
			t.Errorf("GET %s body %q does not contain %q", test.path, response.Body.String(), test.body)
		}
	}
}
