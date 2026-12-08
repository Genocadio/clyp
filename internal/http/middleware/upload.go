package middleware

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/go-chi/chi/v5"
	chimw "github.com/go-chi/chi/v5/middleware"

	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/uploads"
)

// UploadReader loads an upload by id.
type UploadReader interface {
	Get(ctx context.Context, id string) (uploads.Upload, error)
}

// UploadContext contains the authenticated management context for an upload.
type UploadContext struct {
	Management Management
	Upload     uploads.Upload
}

type uploadKey struct{}

// UploadFromContext returns the authenticated upload context.
func UploadFromContext(ctx context.Context) (UploadContext, bool) {
	value, ok := ctx.Value(uploadKey{}).(UploadContext)
	return value, ok
}

// RequireUpload authenticates a management bearer token, enforces the required
// permission, and ensures the upload belongs to the authenticated share.
func RequireUpload(auth ManagementAuthenticator, reader UploadReader, permission capabilities.Permission) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			authenticated, ok := authenticate(w, r, auth.Authenticate, permission)
			if !ok {
				return
			}

			upload, err := reader.Get(r.Context(), chi.URLParam(r, "id"))
			if err != nil {
				if errors.Is(err, uploads.ErrNotFound) {
					writeAuthError(w, http.StatusNotFound, "not_found", "upload not found")
					return
				}
				slog.Error("load upload failed", "error", err, "request_id", chimw.GetReqID(r.Context()))
				writeAuthError(w, http.StatusInternalServerError, "internal_error", "could not load upload")
				return
			}
			if upload.ShareID != authenticated.Share.ID {
				writeAuthError(w, http.StatusNotFound, "not_found", "upload not found")
				return
			}

			ctx := context.WithValue(r.Context(), uploadKey{}, UploadContext{
				Management: authenticated,
				Upload:     upload,
			})
			next.ServeHTTP(w, r.WithContext(ctx))
		})
	}
}
