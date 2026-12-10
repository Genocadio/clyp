package middleware

import (
	"context"
	"net/http"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/sessions"
)

// RecipientAuthenticator resolves a recipient capability token.
type RecipientAuthenticator interface {
	AuthenticateRecipient(ctx context.Context, token string) (sessions.Share, capabilities.Capability, error)
}

// Recipient is an authenticated share capability. A recipient capability is
// always scoped to exactly one share, so routes do not check URL share ids.
type Recipient = Management

type recipientKey struct{}

// RecipientFromContext returns the authenticated recipient context.
func RecipientFromContext(ctx context.Context) (Recipient, bool) {
	value, ok := ctx.Value(recipientKey{}).(Recipient)
	return value, ok
}

// RequireRecipient authenticates a recipient bearer token and enforces the
// required permission.
func RequireRecipient(auth RecipientAuthenticator, permission capabilities.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authenticated, ok := authenticate(w, r, auth.AuthenticateRecipient, permission)
			if !ok {
				return
			}

			ctx := context.WithValue(r.Context(), recipientKey{}, authenticated)
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
