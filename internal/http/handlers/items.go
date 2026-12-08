package handlers

import (
	"context"
	"errors"
	"net/http"
	"strings"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/sessions"
	uploadservice "clyp.app/backend/internal/uploads/service"
)

// ShareTextCreator adds inline text items to a share.
type ShareTextCreator interface {
	CreateText(ctx context.Context, shareID string, input uploadservice.TextInput) (uploadservice.TextResult, error)
}

type createTextItemRequest struct {
	Name string `json:"name"`
	Text string `json:"text"`
}

type createTextItemResponse struct {
	Item  itemResponse  `json:"item"`
	Share shareResponse `json:"share"`
}

// CreateTextItem handles POST /v1/shares/{id}/items. Inline text is admitted
// like any other content: it counts against the share's file and size limits,
// and it activates a pending share on its first item.
func CreateTextItem(svc ShareTextCreator) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var request createTextItemRequest
		if err := decodeOptionalJSON(w, r, &request); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_request", "request body must be valid JSON")
			return
		}
		if strings.TrimSpace(request.Text) == "" {
			writeError(w, http.StatusBadRequest, "invalid_text", "text is required")
			return
		}

		result, err := svc.CreateText(r.Context(), chi.URLParam(r, "id"), uploadservice.TextInput{
			Name: request.Name,
			Text: request.Text,
		})
		if err != nil {
			switch {
			case errors.Is(err, sessions.ErrNotFound):
				writeError(w, http.StatusNotFound, "not_found", "share not found")
			case errors.Is(err, sessions.ErrConflict):
				writeError(w, http.StatusConflict, "conflict", "share was modified concurrently; retry the request")
			default:
				writeUploadError(w, err)
			}
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, createTextItemResponse{
			Item:  newItemResponse(result.Item),
			Share: newShareResponse(result.Share),
		})
	}
}
