package handlers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"

	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/http/middleware"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
)

// DownloadClaimer reserves a logical download slot.
type DownloadClaimer interface {
	Claim(ctx context.Context, shareID, itemID, capabilityID string) (downloads.Lease, sessions.Item, error)
}

// DownloadReader serves content for a lease.
type DownloadReader interface {
	ItemForLease(ctx context.Context, leaseID, shareID string) (sessions.Item, error)
	Open(ctx context.Context, item sessions.Item, offset, length int64) (io.ReadCloser, int64, error)
}

// DownloadPresigner can hand out a direct storage URL. It is optional: a
// backend without it keeps streaming through this server.
type DownloadPresigner interface {
	Presign(ctx context.Context, item sessions.Item, ttl time.Duration, disposition string) (string, bool, error)
}

// presignTTL bounds how long a direct download link stays valid. A download
// that starts inside the window may run past it.
const presignTTL = 15 * time.Minute

// StorageProxyPrefix is the same-origin path the API mounts in front of the
// object storage, so signed download links work on the app domain.
const StorageProxyPrefix = "/s3"

// DownloadCompleter commits a lease and records the download.
type DownloadCompleter interface {
	Complete(ctx context.Context, leaseID, shareID string) (downloads.Lease, sessions.Share, error)
}

// DownloadReleaser releases a lease without counting it.
type DownloadReleaser interface {
	Release(ctx context.Context, leaseID, shareID string) (downloads.Lease, error)
}

type leaseResponse struct {
	ID          string     `json:"id"`
	ShareID     string     `json:"share_id"`
	ItemID      string     `json:"item_id"`
	Status      string     `json:"status"`
	CreatedAt   time.Time  `json:"created_at"`
	ExpiresAt   time.Time  `json:"expires_at"`
	CompletedAt *time.Time `json:"completed_at,omitempty"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
}

type leaseEnvelope struct {
	Lease leaseResponse `json:"lease"`
}

type claimDownloadResponse struct {
	Lease       leaseResponse `json:"lease"`
	Item        itemResponse  `json:"item"`
	DownloadURL string        `json:"download_url"`
}

type completeDownloadResponse struct {
	Lease leaseResponse `json:"lease"`
	Share shareResponse `json:"share"`
}

func newLeaseResponse(lease downloads.Lease) leaseResponse {
	return leaseResponse{
		ID:          lease.ID,
		ShareID:     lease.ShareID,
		ItemID:      lease.ItemID,
		Status:      string(lease.Status),
		CreatedAt:   lease.CreatedAt,
		ExpiresAt:   lease.ExpiresAt,
		CompletedAt: lease.CompletedAt,
		ReleasedAt:  lease.ReleasedAt,
	}
}

// ClaimDownload handles POST /v1/items/{itemID}/download-claims. A recipient
// capability reserves one logical download; range requests and retries then
// reuse the same lease.
func ClaimDownload(svc DownloadClaimer) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		recipient, ok := middleware.RecipientFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
			return
		}
		itemID := chi.URLParam(r, "itemID")
		if itemID == "" {
			writeError(w, http.StatusBadRequest, "invalid_request", "item id is required")
			return
		}

		lease, item, err := svc.Claim(r.Context(), recipient.Share.ID, itemID, recipient.Capability.ID)
		if err != nil {
			writeDownloadError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusCreated, claimDownloadResponse{
			Lease:       newLeaseResponse(lease),
			Item:        newItemResponse(item),
			DownloadURL: "/v1/downloads/" + lease.ID,
		})
	}
}

// GetDownload handles GET /v1/downloads/{leaseID} and streams content,
// honoring a single HTTP Range request.
func GetDownload(svc DownloadReader) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		recipient, ok := middleware.RecipientFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
			return
		}

		item, err := svc.ItemForLease(r.Context(), chi.URLParam(r, "leaseID"), recipient.Share.ID)
		if err != nil {
			writeDownloadError(w, err)
			return
		}

		// A backend that can sign a direct link serves the bytes itself, so the
		// file does not pass through this server twice. The client follows the
		// redirect and keeps its lease for the completion call.
		if presigner, ok := svc.(DownloadPresigner); ok {
			if target, signed, err := presigner.Presign(r.Context(), item, presignTTL, contentDisposition(item.Name)); err == nil && signed {
				w.Header().Set("Cache-Control", "no-store")
				http.Redirect(w, r, storageProxyURL(r, target), http.StatusFound)
				return
			}
		}

		// A stable tag lets a resuming client send If-Range, so a changed file
		// is never resumed into a wrong half.
		etag := fmt.Sprintf(`"%s-%d"`, item.ID, item.Size)
		w.Header().Set("ETag", etag)
		rangeHeader := r.Header.Get("Range")
		if ifRange := strings.TrimSpace(r.Header.Get("If-Range")); ifRange != "" && ifRange != etag {
			// The client's copy is stale: send the whole file instead of a range.
			rangeHeader = ""
		}

		offset, length, partial, err := parseRangeHeader(rangeHeader, item.Size)
		if err != nil {
			w.Header().Set("Content-Range", "bytes */"+strconv.FormatInt(item.Size, 10))
			writeError(w, http.StatusRequestedRangeNotSatisfiable, "invalid_range", "the requested range is not satisfiable")
			return
		}

		reader, served, err := svc.Open(r.Context(), item, offset, length)
		if err != nil {
			writeDownloadError(w, err)
			return
		}
		defer reader.Close()

		contentType := item.ContentType
		if contentType == "" {
			contentType = "application/octet-stream"
		}

		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Length", strconv.FormatInt(served, 10))
		if disposition := contentDisposition(item.Name); disposition != "" {
			w.Header().Set("Content-Disposition", disposition)
		}

		status := http.StatusOK
		if partial {
			status = http.StatusPartialContent
			w.Header().Set("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, offset+served-1, item.Size))
		}
		w.WriteHeader(status)

		// The response is already committed; a failed copy means the client saw
		// a truncated transfer and can retry with the same lease.
		//
		// A plain file over a whole-object response goes through io.Copy so the
		// HTTP server can use sendfile. CopyN would hide the *os.File behind a
		// limit reader and force a user-space copy of every byte.
		if file, ok := reader.(*os.File); ok && served == item.Size && offset == 0 {
			_, _ = io.Copy(w, file)
			return
		}
		_, _ = io.CopyN(w, reader, served)
	}
}

// CompleteDownload handles POST /v1/downloads/{leaseID}/complete.
func CompleteDownload(svc DownloadCompleter) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		recipient, ok := middleware.RecipientFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
			return
		}

		lease, share, err := svc.Complete(r.Context(), chi.URLParam(r, "leaseID"), recipient.Share.ID)
		if err != nil {
			writeDownloadError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, completeDownloadResponse{
			Lease: newLeaseResponse(lease),
			Share: newShareResponse(share),
		})
	}
}

// ReleaseDownload handles DELETE /v1/downloads/{leaseID}. Releasing does not
// count as a completed download and frees the concurrent slot.
func ReleaseDownload(svc DownloadReleaser) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		recipient, ok := middleware.RecipientFromContext(r.Context())
		if !ok {
			writeError(w, http.StatusInternalServerError, "internal_error", "missing recipient context")
			return
		}

		lease, err := svc.Release(r.Context(), chi.URLParam(r, "leaseID"), recipient.Share.ID)
		if err != nil {
			writeDownloadError(w, err)
			return
		}

		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, leaseEnvelope{Lease: newLeaseResponse(lease)})
	}
}

// parseRangeHeader parses a single byte range. length is -1 when the range runs
// to the end of the object. Multiple or malformed ranges are rejected rather
// than silently served in full.
func parseRangeHeader(header string, size int64) (offset, length int64, partial bool, err error) {
	header = strings.TrimSpace(header)
	if header == "" {
		return 0, -1, false, nil
	}
	if !strings.HasPrefix(header, "bytes=") {
		return 0, 0, false, errors.New("unsupported range unit")
	}

	spec := strings.TrimSpace(strings.TrimPrefix(header, "bytes="))
	if spec == "" || strings.Contains(spec, ",") {
		return 0, 0, false, errors.New("only a single byte range is supported")
	}

	start, end, found := strings.Cut(spec, "-")
	if !found {
		return 0, 0, false, errors.New("malformed range")
	}
	start, end = strings.TrimSpace(start), strings.TrimSpace(end)

	if start == "" {
		suffix, parseErr := strconv.ParseInt(end, 10, 64)
		if parseErr != nil || suffix <= 0 {
			return 0, 0, false, errors.New("malformed suffix range")
		}
		if suffix > size {
			suffix = size
		}
		return size - suffix, suffix, true, nil
	}

	from, parseErr := strconv.ParseInt(start, 10, 64)
	if parseErr != nil || from < 0 {
		return 0, 0, false, errors.New("malformed range start")
	}
	if from >= size {
		return 0, 0, false, errors.New("range starts past the end of the object")
	}

	if end == "" {
		return from, -1, true, nil
	}
	to, parseErr := strconv.ParseInt(end, 10, 64)
	if parseErr != nil || to < from {
		return 0, 0, false, errors.New("malformed range end")
	}
	if to >= size {
		to = size - 1
	}
	return from, to - from + 1, true, nil
}

// storageProxyURL moves a signed storage URL onto the app origin and under the
// storage proxy path. The signature, path suffix, and query stay the same, and
// the proxy restores the storage host, so the storage server still accepts it.
func storageProxyURL(r *http.Request, target string) string {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return target
	}
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if proto := strings.TrimSpace(strings.Split(r.Header.Get("X-Forwarded-Proto"), ",")[0]); proto == "http" || proto == "https" {
		scheme = proto
	}
	proxied := scheme + "://" + r.Host + StorageProxyPrefix + parsed.EscapedPath()
	if parsed.RawQuery != "" {
		proxied += "?" + parsed.RawQuery
	}
	return proxied
}

func contentDisposition(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	// Untrusted names are escaped by FormatMediaType; uploads default to
	// attachment so HTML or SVG is never rendered on the application origin.
	return mime.FormatMediaType("attachment", map[string]string{"filename": name})
}

func writeDownloadError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, downloads.ErrNotFound), errors.Is(err, sessions.ErrItemNotFound):
		writeError(w, http.StatusNotFound, "not_found", "download not found")
	case errors.Is(err, shares.ErrContentUnavailable), errors.Is(err, downloads.ErrNotActive),
		errors.Is(err, storage.ErrNotFound):
		writeError(w, http.StatusGone, "content_unavailable", "this content is no longer available")
	case errors.Is(err, downloads.ErrDownloadLimitReached):
		writeError(w, http.StatusForbidden, "download_limit_reached", "this share has reached its download limit")
	case errors.Is(err, downloads.ErrTooManyConcurrent):
		writeError(w, http.StatusTooManyRequests, "too_many_downloads", "too many concurrent downloads for this share")
	case errors.Is(err, storage.ErrInvalidSize):
		writeError(w, http.StatusRequestedRangeNotSatisfiable, "invalid_range", "the requested range is not satisfiable")
	case errors.Is(err, sessions.ErrConflict):
		writeError(w, http.StatusConflict, "conflict", "the download raced another update; retry the request")
	default:
		writeError(w, http.StatusInternalServerError, "internal_error", "could not complete the download request")
	}
}
