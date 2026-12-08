package middleware

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
)

// ManagementAuthenticator resolves a management bearer token.
type ManagementAuthenticator interface {
	Authenticate(ctx context.Context, token string) (sessions.Share, capabilities.Capability, error)
}

// Management holds the authenticated share and capability for a request.
type Management struct {
	Share      sessions.Share
	Capability capabilities.Capability
}

type managementKey struct{}

// ManagementFromContext returns the authenticated management context.
func ManagementFromContext(ctx context.Context) (Management, bool) {
	value, ok := ctx.Value(managementKey{}).(Management)
	return value, ok
}

// resolver resolves a bearer token into its share and capability.
type resolver func(ctx context.Context, token string) (sessions.Share, capabilities.Capability, error)

// authenticate resolves a bearer token and enforces a permission. It writes the
// failure response itself and reports whether the request may proceed. Missing,
// unknown, expired, revoked, and wrong-kind tokens all return 401 so failures
// stay indistinguishable.
func authenticate(w http.ResponseWriter, r *http.Request, resolve resolver, permission capabilities.Permission) (Management, bool) {
	token, ok := bearerToken(r)
	if !ok {
		writeAuthError(w, http.StatusUnauthorized, "unauthenticated", "a bearer capability token is required")
		return Management{}, false
	}

	share, capability, err := resolve(r.Context(), token)
	if err != nil {
		if errors.Is(err, shares.ErrUnauthenticated) {
			writeAuthError(w, http.StatusUnauthorized, "unauthenticated", "the capability is invalid or expired")
			return Management{}, false
		}
		slog.Error("capability authentication failed", "error", err, "request_id", chimw.GetReqID(r.Context()))
		writeAuthError(w, http.StatusInternalServerError, "internal_error", "could not authenticate request")
		return Management{}, false
	}

	if permission != "" && !capability.Has(permission) {
		writeAuthError(w, http.StatusForbidden, "insufficient_scope", "the capability does not allow this action")
		return Management{}, false
	}

	return Management{Share: share, Capability: capability}, true
}

// RequireManagement authenticates a management bearer token, enforces the
// required permission, and rejects tokens scoped to a different share id.
func RequireManagement(auth ManagementAuthenticator, permission capabilities.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authenticated, ok := authenticate(w, r, auth.Authenticate, permission)
			if !ok {
				return
			}

			if id := chi.URLParam(r, "id"); id != "" && id != authenticated.Share.ID {
				writeAuthError(w, http.StatusNotFound, "not_found", "share not found")
				return
			}

			ctx := context.WithValue(r.Context(), managementKey{}, authenticated)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}

func bearerToken(r *http.Request) (string, bool) {
	header := strings.TrimSpace(r.Header.Get("Authorization"))
	parts := strings.SplitN(header, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "Bearer") {
		return "", false
	}
	token := strings.TrimSpace(parts[1])
	if token == "" {
		return "", false
	}
	return token, true
}

func writeAuthError(w http.ResponseWriter, status int, code, message string) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if status == http.StatusUnauthorized {
		w.Header().Set("WWW-Authenticate", "Bearer")
	}
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"error": map[string]string{
			"code":    code,
			"message": message,
		},
	})
}
