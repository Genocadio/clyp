// Package routes assembles the HTTP router for the Clyp backend.
package routes

import (
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/http/middleware"
)

// Deps contains the handlers and services mounted by the router.
type Deps struct {
	Logger *slog.Logger
	Health http.HandlerFunc

	// Ready reports readiness, including dependencies. Optional.
	Ready http.HandlerFunc
	// Metrics serves process metrics. Optional.
	Metrics http.HandlerFunc
	// Instrument wraps every route with request instrumentation. Optional.
	Instrument func(http.Handler) http.Handler
	// Web serves the static frontend export for non-API paths. Optional in tests.
	Web http.Handler
	// StorageProxy forwards signed storage paths on the app origin to the
	// object storage endpoint. Optional; without it storage must be reachable
	// by the browser.
	StorageProxy http.Handler

	CreateShare         http.HandlerFunc
	CreateShareThrottle func(http.Handler) http.Handler

	// ManagementAuth returns middleware enforcing a management permission.
	ManagementAuth func(capabilities.Permission) func(http.Handler) http.Handler

	GetShare           http.HandlerFunc
	CloseShare         http.HandlerFunc
	RevokeShare        http.HandlerFunc
	ExtendShare        http.HandlerFunc
	UpdateShare        http.HandlerFunc
	DeleteShare        http.HandlerFunc
	IssueShareRecovery http.HandlerFunc
	DetachShare        http.HandlerFunc

	ListShareItems  http.HandlerFunc
	DeleteShareItem http.HandlerFunc
	CreateTextItem  http.HandlerFunc

	// UploadAuth returns middleware enforcing a management permission and
	// upload ownership.
	UploadAuth func(capabilities.Permission) func(http.Handler) http.Handler

	CreateUpload     http.HandlerFunc
	GetUpload        http.HandlerFunc
	WriteUploadChunk http.HandlerFunc
	CompleteUpload   http.HandlerFunc
	AbortUpload      http.HandlerFunc
	ListUploads      http.HandlerFunc

	IssueAccessCode        http.HandlerFunc
	BindRoomLinkCode       http.HandlerFunc
	ResolveAccessCode      http.HandlerFunc
	CreateAccessRequest    http.HandlerFunc
	ApproveAccessRequest   http.HandlerFunc
	RejectAccessRequest    http.HandlerFunc
	ClaimAccess            http.HandlerFunc
	ListAccessRequests     http.HandlerFunc
	GetAccessRequestStatus http.HandlerFunc

	// ResolveThrottle, RequestThrottle, and ClaimThrottle are optional per-route
	// attempt limiters for the public access endpoints.
	ResolveThrottle func(http.Handler) http.Handler
	RequestThrottle func(http.Handler) http.Handler
	ClaimThrottle   func(http.Handler) http.Handler

	// RecipientAuth returns middleware enforcing a recipient capability and
	// permission.
	RecipientAuth func(capabilities.Permission) func(http.Handler) http.Handler

	ClaimDownload      http.HandlerFunc
	GetDownload        http.HandlerFunc
	CompleteDownload   http.HandlerFunc
	ReleaseDownload    http.HandlerFunc
	ListRecipientItems http.HandlerFunc

	CreateTransfer              http.HandlerFunc
	CreateTransferThrottle      func(http.Handler) http.Handler
	StartFallbackUpload         http.HandlerFunc
	RequestTransferJoinThrottle func(http.Handler) http.Handler
	SenderTransferTicket        http.HandlerFunc
	SenderICECredentials        http.HandlerFunc
	ListRecipientJoinRequests   http.HandlerFunc
	ApproveRecipientJoin        http.HandlerFunc
	RejectRecipientJoin         http.HandlerFunc
	RequestRecipientJoin        http.HandlerFunc
	RecipientTransferTicket     http.HandlerFunc
	RecipientICECredentials     http.HandlerFunc
	CompleteTransfer            http.HandlerFunc
	CancelTransfer              http.HandlerFunc
	SignalTransfer              http.HandlerFunc

	CreateRoom              http.HandlerFunc
	ActivateRoom            http.HandlerFunc
	UpgradeRoom             http.HandlerFunc
	SetRoomPIN              http.HandlerFunc
	ReleaseRoomReservation  http.HandlerFunc
	CloseRoom               http.HandlerFunc
	LeaveRoom               http.HandlerFunc
	RemoveRoomParticipant   http.HandlerFunc
	CreateRoomThrottle      func(http.Handler) http.Handler
	RequestRoomJoin         http.HandlerFunc
	RequestRoomJoinThrottle func(http.Handler) http.Handler
	RoomJoinStatus          http.HandlerFunc
	RoomJoinEvents          http.HandlerFunc
	RoomPendingEvents       http.HandlerFunc
	RequestRoomRejoin       http.HandlerFunc
	ListRoomJoins           http.HandlerFunc
	ApproveRoomJoin         http.HandlerFunc
	RejectRoomJoin          http.HandlerFunc
	ListRoomParticipants    http.HandlerFunc
	RoomTicket              http.HandlerFunc
	RoomICEServers          http.HandlerFunc
	SignalRoom              http.HandlerFunc
	RelayRoomUpload         http.HandlerFunc
	RelayRoomDownload       http.HandlerFunc
	RelayRoomStatus         http.HandlerFunc
	NearbyWS                http.HandlerFunc
}

// withThrottle applies an optional per-route attempt limiter.
func withThrottle(mw func(http.Handler) http.Handler, handler http.HandlerFunc) http.HandlerFunc {
	if mw == nil {
		return handler
	}
	return mw(handler).ServeHTTP
}

// New builds the root router. Domain routes are mounted under /v1 as their
// modules are implemented.
func New(d Deps) http.Handler {
	r := chi.NewRouter()

	r.Use(chimw.RequestID)
	if d.Instrument != nil {
		r.Use(d.Instrument)
	}
	r.Use(middleware.RequestLogger(d.Logger))
	r.Use(chimw.Recoverer)
	r.Use(middleware.SecurityHeaders)

	r.Get("/healthz", d.Health)
	if d.Ready != nil {
		r.Get("/readyz", d.Ready)
	}
	if d.Metrics != nil {
		r.Get("/metrics", d.Metrics)
	}

	r.Route("/v1", func(r chi.Router) {
		if d.CreateShare != nil {
			r.Post("/shares", withThrottle(d.CreateShareThrottle, d.CreateShare))
		}

		if d.ManagementAuth != nil {
			r.Group(func(r chi.Router) {
				r.Use(d.ManagementAuth(capabilities.PermissionView))
				if d.GetShare != nil {
					r.Get("/shares/{id}", d.GetShare)
				}
				if d.ListShareItems != nil {
					r.Get("/shares/{id}/items", d.ListShareItems)
				}
				if d.ListUploads != nil {
					r.Get("/shares/{id}/uploads", d.ListUploads)
				}
			})
			r.Group(func(r chi.Router) {
				r.Use(d.ManagementAuth(capabilities.PermissionClose))
				if d.CloseShare != nil {
					r.Post("/shares/{id}/close", d.CloseShare)
				}
			})
			r.Group(func(r chi.Router) {
				r.Use(d.ManagementAuth(capabilities.PermissionManage))
				if d.RevokeShare != nil {
					r.Post("/shares/{id}/revoke", d.RevokeShare)
				}
				if d.ExtendShare != nil {
					r.Post("/shares/{id}/extend", d.ExtendShare)
				}
				if d.IssueShareRecovery != nil {
					r.Post("/shares/{id}/recovery", d.IssueShareRecovery)
				}
				if d.DetachShare != nil {
					r.Post("/shares/{id}/detach", d.DetachShare)
				}
				if d.IssueAccessCode != nil {
					r.Post("/access/codes", d.IssueAccessCode)
				}
				if d.BindRoomLinkCode != nil {
					r.Post("/rooms/{roomID}/bind-link", d.BindRoomLinkCode)
				}
				if d.ListAccessRequests != nil {
					r.Get("/shares/{id}/access-requests", d.ListAccessRequests)
				}
				if d.ApproveAccessRequest != nil {
					r.Post("/access/requests/{requestID}/approve", d.ApproveAccessRequest)
				}
				if d.RejectAccessRequest != nil {
					r.Post("/access/requests/{requestID}/reject", d.RejectAccessRequest)
				}
			})
			r.Group(func(r chi.Router) {
				r.Use(d.ManagementAuth(capabilities.PermissionEdit))
				if d.UpdateShare != nil {
					r.Patch("/shares/{id}", d.UpdateShare)
				}
				if d.CreateUpload != nil {
					r.Post("/shares/{id}/uploads", d.CreateUpload)
				}
				if d.CreateTextItem != nil {
					r.Post("/shares/{id}/items", d.CreateTextItem)
				}
			})
			r.Group(func(r chi.Router) {
				r.Use(d.ManagementAuth(capabilities.PermissionDelete))
				if d.DeleteShare != nil {
					r.Delete("/shares/{id}", d.DeleteShare)
				}
				if d.DeleteShareItem != nil {
					r.Delete("/shares/{id}/items/{itemID}", d.DeleteShareItem)
				}
			})
			r.Group(func(r chi.Router) {
				r.Use(d.ManagementAuth(capabilities.PermissionInvite))
				if d.CreateTransfer != nil {
					handler := d.CreateTransfer
					if d.CreateTransferThrottle != nil {
						handler = withThrottle(d.CreateTransferThrottle, handler)
					}
					r.Post("/shares/{id}/transfers", handler)
				}
				if d.StartFallbackUpload != nil {
					r.Post("/shares/{id}/transfers/{transferID}/fallback-upload", d.StartFallbackUpload)
				}
				if d.SenderTransferTicket != nil {
					r.Post("/shares/{id}/transfers/{transferID}/sender-ticket", d.SenderTransferTicket)
				}
				if d.SenderICECredentials != nil {
					r.Get("/shares/{id}/transfers/{transferID}/sender-ice-servers", d.SenderICECredentials)
				}
				if d.ListRecipientJoinRequests != nil {
					r.Get("/shares/{id}/transfers/{transferID}/join-requests", d.ListRecipientJoinRequests)
				}
				if d.ApproveRecipientJoin != nil {
					r.Post("/shares/{id}/transfers/{transferID}/join-requests/{requestID}/approve", d.ApproveRecipientJoin)
				}
				if d.RejectRecipientJoin != nil {
					r.Post("/shares/{id}/transfers/{transferID}/join-requests/{requestID}/reject", d.RejectRecipientJoin)
				}
				if d.CancelTransfer != nil {
					r.Delete("/shares/{id}/transfers/{transferID}", d.CancelTransfer)
				}
			})
		}

		// Recipient access endpoints. Resolution is read-only so a link scanner
		// or chat preview cannot consume a one-time allowance; only the explicit
		// claim issues a capability.
		if d.ResolveAccessCode != nil {
			r.Post("/access/resolve", withThrottle(d.ResolveThrottle, d.ResolveAccessCode))
		}
		if d.CreateAccessRequest != nil {
			r.Post("/access/requests", withThrottle(d.RequestThrottle, d.CreateAccessRequest))
		}
		if d.GetAccessRequestStatus != nil {
			r.Get("/access/requests/{requestID}", d.GetAccessRequestStatus)
		}
		if d.ClaimAccess != nil {
			r.Post("/access/claim", withThrottle(d.ClaimThrottle, d.ClaimAccess))
		}

		if d.RecipientAuth != nil {
			r.Group(func(r chi.Router) {
				r.Use(d.RecipientAuth(capabilities.PermissionDownload))
				if d.ListRecipientItems != nil {
					r.Get("/access/items", d.ListRecipientItems)
				}
				if d.RequestRecipientJoin != nil {
					handler := d.RequestRecipientJoin
					if d.RequestTransferJoinThrottle != nil {
						handler = withThrottle(d.RequestTransferJoinThrottle, handler)
					}
					r.Post("/shares/{id}/transfers/{transferID}/join-requests", handler)
				}
				if d.RecipientTransferTicket != nil {
					r.Post("/shares/{id}/transfers/{transferID}/recipient-ticket", d.RecipientTransferTicket)
				}
				if d.RecipientICECredentials != nil {
					r.Get("/shares/{id}/transfers/{transferID}/recipient-ice-servers", d.RecipientICECredentials)
				}
				if d.CompleteTransfer != nil {
					r.Post("/shares/{id}/transfers/{transferID}/complete", d.CompleteTransfer)
				}
				if d.ClaimDownload != nil {
					r.Post("/items/{itemID}/download-claims", d.ClaimDownload)
				}
				if d.GetDownload != nil {
					r.Get("/downloads/{leaseID}", d.GetDownload)
				}
				if d.CompleteDownload != nil {
					r.Post("/downloads/{leaseID}/complete", d.CompleteDownload)
				}
				if d.ReleaseDownload != nil {
					r.Delete("/downloads/{leaseID}", d.ReleaseDownload)
				}
			})
		}
		if d.SignalTransfer != nil {
			r.Get("/transfers/{transferID}/signal", d.SignalTransfer)
		}

		if d.CreateRoom != nil {
			r.Post("/rooms", withThrottle(d.CreateRoomThrottle, d.CreateRoom))
		}
		if d.ActivateRoom != nil {
			r.Post("/rooms/{roomID}/activate", d.ActivateRoom)
		}
		if d.UpgradeRoom != nil {
			r.Post("/rooms/{roomID}/upgrade", d.UpgradeRoom)
		}
		if d.SetRoomPIN != nil {
			r.Patch("/rooms/{roomID}/pin", d.SetRoomPIN)
		}
		if d.ReleaseRoomReservation != nil {
			r.Delete("/rooms/{roomID}/reservation", d.ReleaseRoomReservation)
		}
		if d.CloseRoom != nil {
			r.Post("/rooms/{roomID}/close", d.CloseRoom)
		}
		if d.LeaveRoom != nil {
			r.Post("/rooms/{roomID}/leave", d.LeaveRoom)
		}
		if d.RequestRoomJoin != nil {
			r.Post("/rooms/join-requests", withThrottle(d.RequestRoomJoinThrottle, d.RequestRoomJoin))
		}
		if d.RoomJoinStatus != nil {
			r.Get("/rooms/join-requests/{requestID}", d.RoomJoinStatus)
		}
		if d.RoomJoinEvents != nil {
			r.Get("/rooms/join-requests/{requestID}/events", d.RoomJoinEvents)
		}
		if d.RequestRoomRejoin != nil {
			r.Post("/rooms/{roomID}/rejoin-requests", d.RequestRoomRejoin)
		}
		if d.ListRoomJoins != nil {
			r.Get("/rooms/{roomID}/join-requests", d.ListRoomJoins)
		}
		if d.RoomPendingEvents != nil {
			r.Get("/rooms/{roomID}/join-requests/events", d.RoomPendingEvents)
		}
		if d.ApproveRoomJoin != nil {
			r.Post("/rooms/{roomID}/join-requests/{requestID}/approve", d.ApproveRoomJoin)
		}
		if d.RejectRoomJoin != nil {
			r.Post("/rooms/{roomID}/join-requests/{requestID}/reject", d.RejectRoomJoin)
		}
		if d.ListRoomParticipants != nil {
			r.Get("/rooms/{roomID}/participants", d.ListRoomParticipants)
		}
		if d.RemoveRoomParticipant != nil {
			r.Delete("/rooms/{roomID}/participants/{participantID}", d.RemoveRoomParticipant)
		}
		if d.RoomTicket != nil {
			r.Post("/rooms/{roomID}/ticket", d.RoomTicket)
		}
		if d.RoomICEServers != nil {
			r.Get("/rooms/{roomID}/ice-servers", d.RoomICEServers)
		}
		if d.SignalRoom != nil {
			r.Get("/rooms/{roomID}/signal", d.SignalRoom)
		}
		if d.RelayRoomUpload != nil {
			r.Put("/rooms/{roomID}/relay/{transferID}", d.RelayRoomUpload)
		}
		if d.RelayRoomDownload != nil {
			r.Get("/rooms/{roomID}/relay/{transferID}", d.RelayRoomDownload)
		}
		if d.RelayRoomStatus != nil {
			r.Get("/rooms/{roomID}/relay/{transferID}/status", d.RelayRoomStatus)
		}
		if d.NearbyWS != nil {
			r.Get("/nearby/ws", d.NearbyWS)
		}

		if d.UploadAuth == nil {
			return
		}
		r.Group(func(r chi.Router) {
			r.Use(d.UploadAuth(capabilities.PermissionView))
			if d.GetUpload != nil {
				r.Get("/uploads/{id}", d.GetUpload)
			}
		})
		r.Group(func(r chi.Router) {
			r.Use(d.UploadAuth(capabilities.PermissionEdit))
			if d.WriteUploadChunk != nil {
				r.Patch("/uploads/{id}", d.WriteUploadChunk)
			}
			if d.CompleteUpload != nil {
				r.Post("/uploads/{id}/complete", d.CompleteUpload)
			}
			if d.AbortUpload != nil {
				r.Delete("/uploads/{id}", d.AbortUpload)
			}
		})
	})

	if d.StorageProxy != nil {
		// Signed URLs use the storage path without the bucket fixed in the
		// route, so strip only the proxy prefix before forwarding.
		r.Handle("/s3/*", http.StripPrefix("/s3", d.StorageProxy))
	}

	if d.Web != nil {
		r.NotFound(d.Web.ServeHTTP)
	}

	return r
}
