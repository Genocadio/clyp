package handlers

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/uploads"
	"clyp.app/backend/internal/uploads/service"
)

// UploadCreator opens an upload session for a share.
type UploadCreator interface {
	Create(ctx context.Context, shareID string, input service.CreateInput) (uploads.Upload, error)
}

// UploadReader loads an upload.
type UploadReader interface {
	Get(ctx context.Context, id string) (uploads.Upload, error)
}

// UploadWriter appends a chunk to an upload.
type UploadWriter interface {
	WriteChunk(ctx context.Context, id string, offset int64, reader io.Reader, size int64) (uploads.Upload, error)
}

// UploadCompleter finalizes an upload.
type UploadCompleter interface {
	Complete(ctx context.Context, id string) (service.CompleteResult, error)
}

// UploadHashCompleter finalizes an upload with the sender's SHA-256, so
// identical files in one share can share one stored object.
type UploadHashCompleter interface {
	CompleteWithHash(ctx context.Context, id, sha256 string) (service.CompleteResult, error)
}

// UploadAborter discards an upload.
type UploadAborter interface {
	Abort(ctx context.Context, id string) (uploads.Upload, error)
}

// UploadLister lists upload sessions belonging to a share.
type UploadLister interface {
	ListByShare(ctx context.Context, shareID string) ([]uploads.Upload, error)
}

type createUploadRequest struct {
	Name        string `json:"name"`
	Size        *int64 `json:"size"`
	ContentType string `json:"content_type"`
}

type uploadResponse struct {
	ID          string     `json:"id"`
	ShareID     string     `json:"share_id"`
	Name        string     `json:"name"`
	ContentType string     `json:"content_type"`
	Size        int64      `json:"size"`
	Offset      int64      `json:"offset"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
}

type uploadEnvelope struct {
	Upload uploadResponse `json:"upload"`
}

type createUploadResponse struct {
	Upload   uploadResponse `json:"upload"`
	Location string         `json:"location"`
}

type uploadsEnvelope struct {
	Uploads []uploadResponse `json:"uploads"`
}

type completeUploadResponse struct {
	Upload uploadResponse `json:"upload"`
	Item   itemResponse   `json:"item"`
	Share  shareResponse  `json:"share"`
}

type itemResponse struct {
	ID           string    `json:"id"`
	ShareID      string    `json:"share_id"`
	Kind         string    `json:"kind"`
	DeliveryMode string    `json:"delivery_mode,omitempty"`
	Name         string    `json:"name"`
	ContentType  string    `json:"content_type"`
	Size         int64     `json:"size"`
	SHA256       string    `json:"sha256,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
}

func newUploadResponse(upload uploads.Upload) uploadResponse {
	return uploadResponse{
		ID:          upload.ID,
		ShareID:     upload.ShareID,
		Name:        upload.Name,
		ContentType: upload.ContentType,
		Size:        upload.Size,
		Offset:      upload.Offset,
		Status:      string(upload.Status),
		CreatedAt:   upload.CreatedAt,
		UpdatedAt:   upload.UpdatedAt,
		CompletedAt: upload.CompletedAt,
	}
}

func newItemResponse(item sessions.Item) itemResponse {
	delivery := ""
	if item.Delivery == sessions.DeliveryDirect {
		delivery = string(item.Delivery)
	}
	return itemResponse{
		ID:           item.ID,
		ShareID:      item.ShareID,
		Kind:         string(item.Kind),
		DeliveryMode: delivery,
		Name:         item.Name,
		ContentType:  item.ContentType,
		Size:         item.Size,
		SHA256:       item.SHA256,
		CreatedAt:    item.CreatedAt,
	}
}

// CreateUpload handles POST /v1/shares/{id}/uploads.
func CreateUpload(svc UploadCreator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request createUploadRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if request.Size == nil {
			writeError(w, http.StatusBadRequest, "invalid_size", "size is required")
			return
		}

		upload, err := svc.Create(r.Context(), chi.URLParam(r, "id"), service.CreateInput{
			Name:        request.Name,
			Size:        *request.Size,
			ContentType: request.ContentType,
		})
		if err != nil {
			writeUploadError(w, err)
			return
		}

		location := "/v1/uploads/" + upload.ID
		w.Header().Set("Location", location)
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, createUploadResponse{
			Upload:   newUploadResponse(upload),
			Location: location,
		})
	}
}

// ListUploads handles GET /v1/shares/{id}/uploads.
func ListUploads(svc UploadLister) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		management, ok := middleware.ManagementFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing management context")
			return
		}
		stored, err := svc.ListByShare(r.Context(), management.Share.ID)
		if err != nil {
			writeUploadError(w, err)
			return
		}
		response := uploadsEnvelope{Uploads: make([]uploadResponse, 0, len(stored))}
		for _, upload := range stored {
			response.Uploads = append(response.Uploads, newUploadResponse(upload))
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, response)
	}
}

// GetUpload handles GET /v1/uploads/{id}.
func GetUpload() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uploadCtx, ok := middleware.UploadFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing upload context")
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, uploadEnvelope{Upload: newUploadResponse(uploadCtx.Upload)})
	}
}

// WriteUploadChunk handles PATCH /v1/uploads/{id} using the Upload-Offset
// header and a Content-Length body. It intentionally implements the tus
// resumable write shape without making tus a separate authorization system.
func WriteUploadChunk(svc UploadWriter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uploadCtx, ok := middleware.UploadFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing upload context")
			return
		}

		w.Header().Set("Cache-Control", "no-store")

		rawOffset := strings.TrimSpace(r.Header.Get("Upload-Offset"))
		if rawOffset == "" {
			writeError(w, http.StatusBadRequest, "invalid_offset", "Upload-Offset header is required")
			return
		}
		offset, err := strconv.ParseInt(rawOffset, 10, 64)
		if err != nil || offset < 0 {
			writeError(w, http.StatusBadRequest, "invalid_offset", "Upload-Offset must be a non-negative integer")
			return
		}

		size := r.ContentLength
		if size < 0 {
			writeError(w, http.StatusLengthRequired, "length_required", "Content-Length is required for upload chunks")
			return
		}
		if offset > uploadCtx.Upload.Size || size > uploadCtx.Upload.Size-offset {
			w.Header().Set("Upload-Offset", strconv.FormatInt(uploadCtx.Upload.Offset, 10))
			writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", "chunk exceeds the declared upload size")
			return
		}

		body := http.MaxBytesReader(w, r.Body, size)
		upload, err := svc.WriteChunk(r.Context(), uploadCtx.Upload.ID, offset, body, size)
		if err != nil {
			if errors.Is(err, service.ErrOffsetMismatch) {
				w.Header().Set("Upload-Offset", strconv.FormatInt(uploadCtx.Upload.Offset, 10))
			}
			writeUploadError(w, err)
			return
		}

		w.Header().Set("Upload-Offset", strconv.FormatInt(upload.Offset, 10))
		w.Header().Set("Upload-Length", strconv.FormatInt(upload.Size, 10))
		w.WriteHeader(http.StatusNoContent)
	}
}

type completeUploadRequest struct {
	SHA256 string `json:"sha256"`
}

// CompleteUpload handles POST /v1/uploads/{id}/complete.
func CompleteUpload(svc UploadCompleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uploadCtx, ok := middleware.UploadFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing upload context")
			return
		}

		var request completeUploadRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			return
		}

		var (
			result service.CompleteResult
			err    error
		)
		if hashed, ok := svc.(UploadHashCompleter); ok && request.SHA256 != "" {
			result, err = hashed.CompleteWithHash(r.Context(), uploadCtx.Upload.ID, request.SHA256)
		} else {
			result, err = svc.Complete(r.Context(), uploadCtx.Upload.ID)
		}
		if err != nil {
			writeUploadError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, completeUploadResponse{
			Upload: newUploadResponse(result.Upload),
			Item:   newItemResponse(result.Item),
			Share:  newShareResponse(result.Share),
		})
	}
}

// AbortUpload handles DELETE /v1/uploads/{id}.
func AbortUpload(svc UploadAborter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		uploadCtx, ok := middleware.UploadFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing upload context")
			return
		}

		if _, err := svc.Abort(r.Context(), uploadCtx.Upload.ID); err != nil {
			writeUploadError(w, err)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusNoContent)
	}
}

func writeUploadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, service.ErrFallbackDeadlineExceeded):
		writeError(w, http.StatusGone, "fallback_deadline_exceeded", "the transfer fallback start deadline has elapsed")
	case errors.Is(err, service.ErrFallbackUnavailable):
		writeError(w, http.StatusConflict, "fallback_unavailable", "transfer is not eligible for fallback")
	case errors.Is(err, uploads.ErrNotFound), errors.Is(err, sessions.ErrNotFound):
		writeError(w, http.StatusNotFound, "not_found", "upload not found")
	case errors.Is(err, sessions.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "upload finalization raced another update; retry the request")
	case errors.Is(err, service.ErrShareClosed):
		writeError(w, http.StatusGone, "share_closed", "the share is no longer accepting uploads")
	case errors.Is(err, service.ErrUploadWindowClosed):
		writeError(w, http.StatusGone, "upload_window_closed", "the upload window has closed")
	case errors.Is(err, service.ErrFileTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "file_too_large", "file exceeds the maximum size")
	case errors.Is(err, service.ErrShareQuotaExceeded):
		writeError(w, http.StatusRequestEntityTooLarge, "share_quota_exceeded", "share size quota would be exceeded")
	case errors.Is(err, service.ErrChunkTooLarge):
		writeError(w, http.StatusRequestEntityTooLarge, "chunk_too_large", "chunk exceeds the declared upload size")
	case errors.Is(err, service.ErrTooManyFiles):
		writeError(w, http.StatusConflict, "file_limit_reached", "share has reached its file limit")
	case errors.Is(err, service.ErrTooManyConcurrentUploads):
		writeError(w, http.StatusTooManyRequests, "too_many_uploads", "too many concurrent uploads")
	case errors.Is(err, service.ErrOffsetMismatch):
		writeError(w, http.StatusConflict, "offset_mismatch", "chunk offset does not match the upload")
	case errors.Is(err, service.ErrUploadIncomplete):
		writeError(w, http.StatusConflict, "upload_incomplete", "upload is not complete")
	case errors.Is(err, service.ErrUploadCompleted):
		writeError(w, http.StatusConflict, "upload_completed", "upload is already completed")
	case errors.Is(err, service.ErrUploadAborted):
		writeError(w, http.StatusConflict, "upload_aborted", "upload was aborted")
	case errors.Is(err, service.ErrInvalidName), errors.Is(err, service.ErrInvalidSize),
		errors.Is(err, service.ErrInvalidText), errors.Is(err, service.ErrInvalidHash),
		errors.Is(err, uploads.ErrInvalidUpload):
		writeError(w, http.StatusBadRequest, "invalid_request", "upload metadata is invalid")
	case errors.Is(err, uploads.ErrInvalidTransition):
		writeError(w, http.StatusConflict, "invalid_state", "upload is not in a state that allows this action")
	case errors.Is(err, io.ErrUnexpectedEOF), errors.Is(err, io.EOF):
		writeError(w, http.StatusBadRequest, "incomplete_chunk", "request body ended before the declared chunk size")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not complete the upload request")
	}
}
