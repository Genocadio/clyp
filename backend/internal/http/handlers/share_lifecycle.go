package handlers

import (
	"context"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

// ShareReader loads a share.
type ShareReader interface {
	Get(ctx context.Context, id string) (sessions.Share, error)
}

// ShareCloser ends an active share.
type ShareCloser interface {
	Close(ctx context.Context, id string) (sessions.Share, error)
}

// ShareRevoker revokes an active share.
type ShareRevoker interface {
	Revoke(ctx context.Context, id string) (sessions.Share, error)
}

// ShareExtender extends an active share's expiry.
type ShareExtender interface {
	Extend(ctx context.Context, id string, additional time.Duration) (sessions.Share, error)
}

// ShareUpdater changes share metadata before activation.
type ShareUpdater interface {
	Update(ctx context.Context, id string, input shares.UpdateInput) (sessions.Share, error)
}

// ShareDeleter permanently removes a share and its content.
type ShareDeleter interface {
	Delete(ctx context.Context, id string) (sessions.Share, error)
}

// ShareRecoveryIssuer generates management recovery file metadata on demand.
type ShareRecoveryIssuer interface {
	IssueRecovery(ctx context.Context, id, token string, expiresAt time.Time) (shares.RecoveryBundle, error)
}

// ShareDetacher ends a creator's local session while leaving the link active,
// applying a 20-minute idle expiry when no recovery file was generated.
type ShareDetacher interface {
	Detach(ctx context.Context, id string, hasRecovery bool) (sessions.Share, error)
}

// ShareActivityToucher bumps the idle window for detached shares when a
// recipient actively accesses them.
type ShareActivityToucher interface {
	TouchActivity(ctx context.Context, id string)
}

// ShareItemLister lists the items in an accessible share.
type ShareItemLister interface {
	ListItems(ctx context.Context, id string) ([]sessions.Item, error)
}

// ShareItemDeleter removes one item from a share.
type ShareItemDeleter interface {
	DeleteItem(ctx context.Context, shareID, itemID string) error
}

type shareEnvelope struct {
	Share shareResponse `json:"share"`
}

type itemsEnvelope struct {
	Items []itemResponse `json:"items"`
}

type extendShareRequest struct {
	AdditionalSeconds *int64 `json:"additional_seconds"`
}

type updateShareRequest struct {
	LifetimeSeconds *int64  `json:"lifetime_seconds"`
	PIN             *string `json:"pin"`
}

type detachShareRequest struct {
	RecoveryGenerated bool `json:"recovery_generated"`
}

type recoveryBundleResponse struct {
	ShareID                  string    `json:"share_id"`
	ManagementTokenExpiresAt time.Time `json:"management_token_expires_at"`
	RecoveryHash             string    `json:"recovery_hash"`
}

// GetShare handles GET /v1/shares/{id}.
func GetShare(service ShareReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		share, err := service.Get(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, shareEnvelope{Share: newShareResponse(share)})
	}
}

// CloseShare handles POST /v1/shares/{id}/close.
func CloseShare(service ShareCloser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		share, err := service.Close(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, shareEnvelope{Share: newShareResponse(share)})
	}
}

// RevokeShare handles POST /v1/shares/{id}/revoke.
func RevokeShare(service ShareRevoker) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		share, err := service.Revoke(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, shareEnvelope{Share: newShareResponse(share)})
	}
}

// ExtendShare handles POST /v1/shares/{id}/extend. The request adds seconds to
// the current expiry; the domain enforces the hard maximum lifetime.
func ExtendShare(service ShareExtender) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request extendShareRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if request.AdditionalSeconds == nil {
			writeError(w, http.StatusBadRequest, "invalid_extension", "additional_seconds is required")
			return
		}
		if *request.AdditionalSeconds <= 0 || *request.AdditionalSeconds > int64(math.MaxInt64/time.Second) {
			writeError(w, http.StatusBadRequest, "invalid_extension", "additional_seconds is out of range")
			return
		}

		additional := time.Duration(*request.AdditionalSeconds) * time.Second
		share, err := service.Extend(r.Context(), chi.URLParam(r, "id"), additional)
		if err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, shareEnvelope{Share: newShareResponse(share)})
	}
}

// UpdateShare handles PATCH /v1/shares/{id}. Only metadata that is meaningful
// before activation can change; active expiry is managed by the extend action.
func UpdateShare(service ShareUpdater) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request updateShareRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if request.LifetimeSeconds == nil && request.PIN == nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "lifetime_seconds or pin is required")
			return
		}

		input := shares.UpdateInput{PIN: request.PIN}
		if request.LifetimeSeconds != nil {
			if *request.LifetimeSeconds <= 0 || *request.LifetimeSeconds > int64(math.MaxInt64/time.Second) {
				writeError(w, http.StatusBadRequest, "invalid_lifetime", "lifetime_seconds is out of range")
				return
			}
			lifetime := time.Duration(*request.LifetimeSeconds) * time.Second
			input.Lifetime = &lifetime
		}

		share, err := service.Update(r.Context(), chi.URLParam(r, "id"), input)
		if err != nil {
			if errors.Is(err, shares.ErrInvalidPIN) {
				writeError(w, http.StatusBadRequest, "invalid_pin", "a PIN must be between 4 and 128 characters")
				return
			}
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, shareEnvelope{Share: newShareResponse(share)})
	}
}

// DeleteShare handles DELETE /v1/shares/{id}. The share becomes inaccessible
// before content is removed, and repeated requests remain idempotent.
func DeleteShare(service ShareDeleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if _, err := service.Delete(r.Context(), chi.URLParam(r, "id")); err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

// IssueShareRecovery handles POST /v1/shares/{id}/recovery. It generates the
// management recovery hash on demand the first time the creator requests a
// recovery file.
func IssueShareRecovery(service ShareRecoveryIssuer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		management, ok := middleware.ManagementFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
			return
		}
		header := strings.TrimSpace(r.Header.Get("Authorization"))
		scheme, token, found := strings.Cut(header, " ")
		token = strings.TrimSpace(token)
		if !found || !strings.EqualFold(scheme, "Bearer") || token == "" {
			writeError(w, http.StatusUnauthorized, "unauthenticated", "a bearer capability token is required")
			return
		}

		bundle, err := service.IssueRecovery(r.Context(), management.Share.ID, token, management.Capability.ExpiresAt)
		if err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, recoveryBundleResponse{
			ShareID:                  bundle.ShareID,
			ManagementTokenExpiresAt: bundle.ManagementTokenExpiresAt,
			RecoveryHash:             bundle.RecoveryHash,
		})
	}
}

// DetachShare handles POST /v1/shares/{id}/detach. When the creator leaves a
// link active without generating a recovery file, an active share's expiry is
// capped to 20 minutes of inactivity.
func DetachShare(service ShareDetacher) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request detachShareRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		share, err := service.Detach(r.Context(), chi.URLParam(r, "id"), request.RecoveryGenerated)
		if err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, shareEnvelope{Share: newShareResponse(share)})
	}
}

// ListShareItems handles GET /v1/shares/{id}/items.
func ListShareItems(service ShareItemLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		items, err := service.ListItems(r.Context(), chi.URLParam(r, "id"))
		if err != nil {
			writeShareError(w, err)
			return
		}

		response := itemsEnvelope{Items: make([]itemResponse, 0, len(items))}
		for _, item := range items {
			response.Items = append(response.Items, newItemResponse(item))
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, response)
	}
}

// DeleteShareItem handles DELETE /v1/shares/{id}/items/{itemID}.
func DeleteShareItem(service ShareItemDeleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if err := service.DeleteItem(r.Context(), chi.URLParam(r, "id"), chi.URLParam(r, "itemID")); err != nil {
			writeShareError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

// ListRecipientItems handles GET /v1/access/items. It lists only items visible
// to the authenticated recipient and never exposes another share.
func ListRecipientItems(service ShareItemLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		recipient, ok := middleware.RecipientFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
			return
		}
		if toucher, ok := service.(ShareActivityToucher); ok {
			toucher.TouchActivity(r.Context(), recipient.Share.ID)
		}
		items, err := service.ListItems(r.Context(), recipient.Share.ID)
		if err != nil {
			writeShareError(w, err)
			return
		}
		response := struct {
			ShareID string         `json:"share_id"`
			Items   []itemResponse `json:"items"`
		}{ShareID: recipient.Share.ID, Items: make([]itemResponse, 0, len(items))}
		for _, item := range items {
			response.Items = append(response.Items, newItemResponse(item))
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, response)
	}
}

func writeShareError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sessions.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "share not found")
	case errors.Is(err, sessions.ErrItemNotFound):
		writeError(w, http.StatusNotFound, "item_not_found", "item not found")
	case errors.Is(err, sessions.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "share was modified concurrently; retry the request")
	case errors.Is(err, sessions.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_state", "share is not in a state that allows this action")
	case errors.Is(err, shares.ErrContentUnavailable):
		writeError(w, http.StatusGone, "content_unavailable", "share content is no longer accessible")
	case errors.Is(err, sessions.ErrInvalidShare),
		errors.Is(err, shares.ErrInvalidLifetime),
		errors.Is(err, shares.ErrInvalidExtension):
		writeError(w, http.StatusBadRequest, "invalid_request", "request is not allowed for this share")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not complete the request")
	}
}
