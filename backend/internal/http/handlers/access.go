package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/access"
	accessservice "clyp.app/backend/internal/access/service"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
)

// AccessCodeIssuer creates numeric discovery codes.
type AccessCodeIssuer interface {
	IssueCode(ctx context.Context, shareID string) (accessservice.IssueResult, error)
}

// AccessResolver resolves a numeric code without consuming anything. client
// keys the per-code attempt budget.
type AccessResolver interface {
	Resolve(ctx context.Context, code, client string) (accessservice.Resolution, error)
}

// AccessRequester opens sender-approval requests.
type AccessRequester interface {
	RequestAccess(ctx context.Context, code, client string) (access.Request, error)
	EnsureStatusToken(requestID string) (string, error)
}

// AccessRequestLister lists approval requests for a share manager.
type AccessRequestLister interface {
	ListRequests(ctx context.Context, shareID string) ([]access.Request, error)
}

// AccessRequestStatusReader reads one approval request with a scoped status token.
type AccessRequestStatusReader interface {
	GetRequestStatus(ctx context.Context, requestID, token string) (access.Request, error)
}

func bearerFromRequest(r *http.Request) string {
	authorization := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.Fields(authorization)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return ""
	}
	return strings.TrimSpace(parts[1])
}

// AccessDecider approves or rejects approval requests.
type AccessDecider interface {
	ApproveRequest(ctx context.Context, shareID, requestID string) (access.Request, error)
	RejectRequest(ctx context.Context, shareID, requestID string) (access.Request, error)
}

// AccessClaimer exchanges a code for a recipient capability. client keys the
// per-code attempt budget and PIN throttling.
type AccessClaimer interface {
	Claim(ctx context.Context, code, pin, client string) (accessservice.Grant, error)
}

type issueCodeResponse struct {
	ShareID   string    `json:"share_id"`
	Code      string    `json:"code"`
	ExpiresAt time.Time `json:"expires_at"`
}

type codeRequest struct {
	Code string `json:"code"`
}

type claimRequest struct {
	Code string `json:"code"`
	PIN  string `json:"pin"`
}

type resolveResponse struct {
	ShareID          string     `json:"share_id"`
	ShareStatus      string     `json:"share_status"`
	ExpiresAt        *time.Time `json:"expires_at,omitempty"`
	CodeExpiresAt    time.Time  `json:"code_expires_at"`
	RequiresApproval bool       `json:"requires_approval"`
	RequiresPIN      bool       `json:"requires_pin"`
}

type requestResponse struct {
	ID          string     `json:"id"`
	ShareID     string     `json:"share_id"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	DecidedAt   *time.Time `json:"decided_at,omitempty"`
	StatusToken string     `json:"status_token,omitempty"`
}

type requestEnvelope struct {
	Request requestResponse `json:"request"`
}

type claimResponse struct {
	ShareID         string    `json:"share_id"`
	CapabilityToken string    `json:"capability_token"`
	ExpiresAt       time.Time `json:"expires_at"`
	Permissions     []string  `json:"permissions"`
}

func newRequestResponse(request access.Request) requestResponse {
	return requestResponse{
		ID:        request.ID,
		ShareID:   request.ShareID,
		Status:    string(request.Status),
		CreatedAt: request.CreatedAt,
		ExpiresAt: request.ExpiresAt,
		DecidedAt: request.DecidedAt,
	}
}

// IssueAccessCode handles POST /v1/access/codes. The management capability
// already identifies the share, so no share id is accepted from the client. The
// code is returned exactly once; only its keyed lookup value is stored.
func IssueAccessCode(svc AccessCodeIssuer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		management, ok := middleware.ManagementFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
			return
		}

		result, err := svc.IssueCode(r.Context(), management.Share.ID)
		if err != nil {
			writeAccessError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, issueCodeResponse{
			ShareID:   result.Code.ShareID,
			Code:      result.Plaintext,
			ExpiresAt: result.Code.ExpiresAt,
		})
	}
}

// ResolveAccessCode handles POST /v1/access/resolve. It is read-only: resolving
// a code never consumes a one-time allowance, so link scanners are harmless.
func ResolveAccessCode(svc AccessResolver) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request codeRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if strings.TrimSpace(request.Code) == "" {
			writeError(w, http.StatusBadRequest, "invalid_code", "code is required")
			return
		}

		resolved, err := svc.Resolve(r.Context(), request.Code, middleware.ClientIPFromContext(r.Context()))
		if err != nil {
			writeAccessError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, resolveResponse{
			ShareID:          resolved.Share.ID,
			ShareStatus:      string(resolved.Share.Status),
			ExpiresAt:        resolved.Share.ExpiresAt,
			CodeExpiresAt:    resolved.Code.ExpiresAt,
			RequiresApproval: resolved.RequiresApproval,
			RequiresPIN:      resolved.RequiresPIN,
		})
	}
}

// CreateAccessRequest handles POST /v1/access/requests.
func CreateAccessRequest(svc AccessRequester) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request codeRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if strings.TrimSpace(request.Code) == "" {
			writeError(w, http.StatusBadRequest, "invalid_code", "code is required")
			return
		}

		created, err := svc.RequestAccess(r.Context(), request.Code, middleware.ClientIPFromContext(r.Context()))
		if err != nil {
			writeAccessError(w, err)
			return
		}
		statusToken, err := svc.EnsureStatusToken(created.ID)
		if err != nil {
			writeAccessError(w, err)
			return
		}

		status := http.StatusCreated
		if created.Status != access.RequestPending {
			status = http.StatusOK
		}
		w.Header().Set("Cache-Control", "no-store")
		response := newRequestResponse(created)
		response.StatusToken = statusToken
		writeJSON(w, status, requestEnvelope{Request: response})
	}
}

// ListAccessRequests handles GET /v1/shares/{id}/access-requests.
func ListAccessRequests(svc AccessRequestLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		management, ok := middleware.ManagementFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
			return
		}
		requests, err := svc.ListRequests(r.Context(), management.Share.ID)
		if err != nil {
			writeAccessError(w, err)
			return
		}
		response := make([]requestResponse, 0, len(requests))
		for _, request := range requests {
			response = append(response, newRequestResponse(request))
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, map[string]any{"requests": response})
	}
}

// GetAccessRequestStatus handles GET /v1/access/requests/{requestID}.
func GetAccessRequestStatus(svc AccessRequestStatusReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		requestID := chi.URLParam(r, "requestID")
		token := bearerFromRequest(r)
		request, err := svc.GetRequestStatus(r.Context(), requestID, token)
		if err != nil {
			writeAccessError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, requestEnvelope{Request: newRequestResponse(request)})
	}
}

// ApproveAccessRequest handles POST /v1/access/requests/{requestID}/approve.
func ApproveAccessRequest(svc AccessDecider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		management, ok := middleware.ManagementFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
			return
		}
		requestID := chi.URLParam(r, "requestID")
		if requestID == "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "request id is required")
			return
		}

		approved, err := svc.ApproveRequest(r.Context(), management.Share.ID, requestID)
		if err != nil {
			writeAccessError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, requestEnvelope{Request: newRequestResponse(approved)})
	}
}

// RejectAccessRequest handles POST /v1/access/requests/{requestID}/reject.
func RejectAccessRequest(svc AccessDecider) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		management, ok := middleware.ManagementFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
			return
		}
		requestID := chi.URLParam(r, "requestID")
		if requestID == "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "request id is required")
			return
		}

		rejected, err := svc.RejectRequest(r.Context(), management.Share.ID, requestID)
		if err != nil {
			writeAccessError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, requestEnvelope{Request: newRequestResponse(rejected)})
	}
}

// ClaimAccess handles POST /v1/access/claim. This is the only endpoint that
// spends a one-time allowance and issues a recipient capability.
func ClaimAccess(svc AccessClaimer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request claimRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if strings.TrimSpace(request.Code) == "" {
			writeError(w, http.StatusBadRequest, "invalid_code", "code is required")
			return
		}

		grant, err := svc.Claim(r.Context(), request.Code, request.PIN, middleware.ClientIPFromContext(r.Context()))
		if err != nil {
			writeAccessError(w, err)
			return
		}

		permissions := make([]string, 0, len(grant.Capability.Permissions))
		for _, permission := range grant.Capability.Permissions {
			permissions = append(permissions, string(permission))
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, claimResponse{
			ShareID:         grant.Capability.ShareID,
			CapabilityToken: grant.Token,
			ExpiresAt:       grant.Capability.ExpiresAt,
			Permissions:     permissions,
		})
	}
}

func writeAccessError(w http.ResponseWriter, err error) {
	var throttled *accessservice.ThrottledError
	if errors.As(err, &throttled) {
		middleware.WriteThrottled(w, throttled.RetryAfter)
		return
	}

	switch {
	case errors.Is(err, sessions.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "share not found")
	case errors.Is(err, accessservice.ErrCodeUnavailable):
		writeError(w, http.StatusNotFound, "code_unavailable", "the code is invalid, expired, or revoked")
	case errors.Is(err, accessservice.ErrShareNotAccessible):
		writeError(w, http.StatusGone, "content_unavailable", "this share is no longer available")
	case errors.Is(err, accessservice.ErrPINRequired):
		writeError(w, http.StatusUnauthorized, "pin_required", "this share requires a PIN")
	case errors.Is(err, accessservice.ErrInvalidPIN):
		writeError(w, http.StatusForbidden, "invalid_pin", "the PIN is not correct")
	case errors.Is(err, accessservice.ErrApprovalRequired):
		writeError(w, http.StatusForbidden, "approval_required", "request sender approval before claiming")
	case errors.Is(err, accessservice.ErrApprovalPending):
		writeError(w, http.StatusAccepted, "approval_pending", "the sender has not decided yet")
	case errors.Is(err, accessservice.ErrApprovalNotRequired):
		writeError(w, http.StatusConflict, "approval_not_required", "this share does not require approval")
	case errors.Is(err, accessservice.ErrRequestNotFound):
		writeError(w, http.StatusNotFound, "request_not_found", "approval request not found")
	case errors.Is(err, access.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_state", "the approval request is not in a decidable state")
	case errors.Is(err, access.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "not found")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not complete the access request")
	}
}
