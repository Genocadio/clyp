package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"time"

	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

const maxJSONBody = 1 << 20 // 1 MiB

// CreateShareService is the share use case used by the create handler.
type CreateShareService interface {
	Create(ctx context.Context, input shares.CreateInput) (shares.CreateResult, error)
}

type createShareRequest struct {
	LifetimeSeconds *int64 `json:"lifetime_seconds"`
	RequireApproval *bool  `json:"require_approval"`
}

type createShareResponse struct {
	Share                    shareResponse `json:"share"`
	ManagementToken          string        `json:"management_token"`
	ManagementTokenExpiresAt time.Time     `json:"management_token_expires_at"`
	RecoveryHash             string        `json:"recovery_hash"`
}

type shareResponse struct {
	ID             string     `json:"id"`
	Status         string     `json:"status"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	UploadDeadline time.Time  `json:"upload_deadline"`
	ActivatedAt    *time.Time `json:"activated_at,omitempty"`
	ExpiresAt      *time.Time `json:"expires_at,omitempty"`
	MaxExpiresAt   *time.Time `json:"max_expires_at,omitempty"`
	TerminatedAt   *time.Time `json:"terminated_at,omitempty"`
}

func newShareResponse(share sessions.Share) shareResponse {
	return shareResponse{
		ID:             share.ID,
		Status:         string(share.Status),
		CreatedAt:      share.CreatedAt,
		UpdatedAt:      share.UpdatedAt,
		UploadDeadline: share.UploadDeadline,
		ActivatedAt:    share.ActivatedAt,
		ExpiresAt:      share.ExpiresAt,
		MaxExpiresAt:   share.MaxExpiresAt,
		TerminatedAt:   share.TerminatedAt,
	}
}

// CreateShare handles POST /v1/shares. It issues the creator management
// capability and returns it exactly once in the response body.
func CreateShare(service CreateShareService) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request createShareRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}

		var lifetime time.Duration
		if request.LifetimeSeconds != nil {
			if *request.LifetimeSeconds <= 0 {
				writeError(w, http.StatusBadRequest, "invalid_lifetime", "lifetime_seconds must be positive")
				return
			}
			lifetime = time.Duration(*request.LifetimeSeconds) * time.Second
		}

		result, err := service.Create(r.Context(), shares.CreateInput{
			Lifetime:        lifetime,
			RequireApproval: request.RequireApproval,
		})
		if err != nil {
			if errors.Is(err, shares.ErrInvalidLifetime) {
				writeError(w, http.StatusBadRequest, "invalid_lifetime", "requested lifetime is not allowed")
				return
			}
			writeError(w, http.StatusInternalServerError, "internal_error", "could not create share")
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, createShareResponse{
			Share:                    newShareResponse(result.Share),
			ManagementToken:          result.ManagementToken,
			ManagementTokenExpiresAt: result.ManagementTokenExpiresAt,
			RecoveryHash:             result.RecoveryHash,
		})
	}
}

func decodeOptionalJSON(w http.ResponseWriter, r *http.Request, target any) error {
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()

	if err := decoder.Decode(target); err != nil {
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	return nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}

func writeError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
