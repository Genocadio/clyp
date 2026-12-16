// Package service implements content admission for a share: creating resumable
// uploads, writing chunks and completing them into items, adding inline text
// items, and aborting uploads. Both admissions draw on one quota and activate a
// pending share.
package service

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/uploads"
)

var (
	// ErrInvalidName is returned when an upload name is missing.
	ErrInvalidName = errors.New("uploads: invalid upload name")
	// ErrInvalidSize is returned when an upload size is negative.
	ErrInvalidSize = errors.New("uploads: invalid upload size")
	// ErrInvalidText is returned when a text item has no content.
	ErrInvalidText = errors.New("uploads: text content is required")
	// ErrInvalidHash is returned when a declared SHA-256 is malformed.
	ErrInvalidHash = errors.New("uploads: invalid content hash")
	// ErrFileTooLarge is returned when an upload exceeds the per-file limit.
	ErrFileTooLarge = errors.New("uploads: file exceeds the maximum size")
	// ErrShareQuotaExceeded is returned when a share's total size would be exceeded.
	ErrShareQuotaExceeded = errors.New("uploads: share size quota exceeded")
	// ErrTooManyFiles is returned when a share has reached its file count limit.
	ErrTooManyFiles = errors.New("uploads: share has reached its file limit")
	// ErrTooManyConcurrentUploads is returned when too many uploads are active.
	ErrTooManyConcurrentUploads = errors.New("uploads: too many concurrent uploads")
	// ErrShareClosed is returned when a share no longer accepts content.
	ErrShareClosed = errors.New("uploads: share is not accepting uploads")
	// ErrUploadWindowClosed is returned when the pending upload window elapsed.
	ErrUploadWindowClosed = errors.New("uploads: upload window has closed")
	// ErrOffsetMismatch is returned when a chunk offset is not the persisted offset.
	ErrOffsetMismatch = errors.New("uploads: chunk offset does not match the upload")
	// ErrChunkTooLarge is returned when a chunk exceeds the declared upload size.
	ErrChunkTooLarge = errors.New("uploads: chunk exceeds the declared upload size")
	// ErrUploadIncomplete is returned when completion is attempted too early.
	ErrUploadIncomplete = errors.New("uploads: upload is incomplete")
	// ErrUploadCompleted is returned when a completed upload is modified.
	ErrUploadCompleted = errors.New("uploads: upload is already completed")
	// ErrUploadAborted is returned when an aborted upload is used.
	ErrUploadAborted            = errors.New("uploads: upload was aborted")
	ErrFallbackUnavailable      = errors.New("uploads: transfer fallback is unavailable")
	ErrFallbackDeadlineExceeded = errors.New("uploads: transfer fallback start deadline exceeded")
)

// Repository is the persistence surface required by the upload service.
type Repository interface {
	dbpkg.Repository
	dbpkg.Transactioner
}

// Limits contains the upload limits the service enforces.
type Limits struct {
	DefaultLifetime       time.Duration
	MaxLifetime           time.Duration
	MaxFileSize           int64
	MaxShareSize          int64
	MaxFilesPerShare      int
	MaxConcurrentUploads  int
	FallbackStartLifetime time.Duration
}

// Service implements upload use cases.
type Service struct {
	repo    Repository
	storage storage.ObjectStorage
	limits  Limits
	now     func() time.Time
}

// NewService constructs an upload service. If now is nil, time.Now is used.
func NewService(repo Repository, objectStorage storage.ObjectStorage, limits Limits, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{repo: repo, storage: objectStorage, limits: limits, now: now}
}

// CreateInput describes a new upload session.
type CreateInput struct {
	Name        string
	Size        int64
	ContentType string
}

// CompleteResult contains the finalized item and the current share state.
type CompleteResult struct {
	Upload uploads.Upload
	Item   sessions.Item
	Share  sessions.Share
}

// TextInput describes an inline text item. An empty name selects a default so a
// note remains downloadable with a sensible filename.
type TextInput struct {
	Name string
	Text string
}

// TextResult contains the created text item and the current share state.
type TextResult struct {
	Item  sessions.Item
	Share sessions.Share
}

var errAlreadyCompleted = errors.New("uploads: upload completed concurrently")

// maxCompleteAttempts bounds retries when two uploads race to activate the same
// share. Each retry re-reads the share and commits the item independently.
const maxCompleteAttempts = 4

// ListByShare returns upload sessions belonging to a share.
func (s *Service) ListByShare(ctx context.Context, shareID string) ([]uploads.Upload, error) {
	return s.repo.Uploads().ListByShare(ctx, shareID)
}

// Create opens a resumable upload for a share. The share's file-count,
// concurrent-upload, and size limits are reserved atomically with the database
// record; if storage or the reservation fails, the other side is rolled back
// when possible.
func (s *Service) Create(ctx context.Context, shareID string, input CreateInput) (uploads.Upload, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return uploads.Upload{}, ErrInvalidName
	}
	if input.Size < 0 {
		return uploads.Upload{}, ErrInvalidSize
	}
	if s.limits.MaxFileSize > 0 && input.Size > s.limits.MaxFileSize {
		return uploads.Upload{}, ErrFileTooLarge
	}
	contentType := strings.TrimSpace(input.ContentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	now := s.now().UTC()
	share, err := s.repo.Shares().GetByID(ctx, shareID)
	if err != nil {
		return uploads.Upload{}, err
	}
	if err := s.ensureAccepting(share, now); err != nil {
		return uploads.Upload{}, err
	}

	objectID, err := id.New("obj")
	if err != nil {
		return uploads.Upload{}, err
	}
	storageKey := shareID + "/" + objectID

	handle, err := s.storage.BeginUpload(ctx, storageKey, storage.UploadOptions{
		Size:        input.Size,
		ContentType: contentType,
	})
	if err != nil {
		return uploads.Upload{}, err
	}

	upload := uploads.Upload{
		ID:          handle.ID,
		ShareID:     shareID,
		Name:        name,
		ContentType: contentType,
		Size:        input.Size,
		Offset:      0,
		StorageKey:  storageKey,
		Status:      uploads.StatusInProgress,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		return s.reserve(ctx, tx, upload, now)
	}); err != nil {
		abortErr := s.storage.AbortUpload(ctx, handle)
		if abortErr != nil {
			return uploads.Upload{}, errors.Join(err, fmt.Errorf("uploads: abort storage after reservation failure: %w", abortErr))
		}
		return uploads.Upload{}, err
	}
	return upload, nil
}

// CreateFallback starts or returns the correlated resumable upload for a
// hybrid transfer that has entered fallback state.
func (s *Service) CreateFallback(ctx context.Context, shareID, transferID, ownerCapabilityID string, input CreateInput) (uploads.Upload, error) {
	name := strings.TrimSpace(input.Name)
	if name == "" {
		return uploads.Upload{}, ErrInvalidName
	}
	if input.Size < 0 {
		return uploads.Upload{}, ErrInvalidSize
	}
	if s.limits.MaxFileSize > 0 && input.Size > s.limits.MaxFileSize {
		return uploads.Upload{}, ErrFileTooLarge
	}
	contentType := strings.TrimSpace(input.ContentType)
	if contentType == "" {
		contentType = "application/octet-stream"
	}

	now := s.now().UTC()
	var existingID string
	if err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		transfer, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			if errors.Is(err, dbpkg.ErrTransferSessionNotFound) {
				return ErrFallbackUnavailable
			}
			return err
		}
		if transfer.ShareID != shareID || transfer.OwnerCapabilityID != ownerCapabilityID ||
			transfer.Route != "hybrid" || transfer.State != "fallback" ||
			transfer.RecipientCapabilityID == "" || !now.Before(transfer.ExpiresAt) {
			return ErrFallbackUnavailable
		}
		existingID = transfer.FallbackUploadID
		return nil
	}); err != nil {
		return uploads.Upload{}, err
	}
	if existingID != "" {
		existing, err := s.repo.Uploads().GetByID(ctx, existingID)
		if err != nil {
			return uploads.Upload{}, err
		}
		if existing.Status == uploads.StatusInProgress {
			return existing, nil
		}
		if existing.Status == uploads.StatusCompleted {
			return existing, nil
		}
		return uploads.Upload{}, uploads.ErrInvalidTransition
	}

	objectID, err := id.New("obj")
	if err != nil {
		return uploads.Upload{}, err
	}
	storageKey := shareID + "/" + objectID
	handle, err := s.storage.BeginUpload(ctx, storageKey, storage.UploadOptions{
		Size:        input.Size,
		ContentType: contentType,
	})
	if err != nil {
		return uploads.Upload{}, err
	}
	upload := uploads.Upload{
		ID:          handle.ID,
		ShareID:     shareID,
		Name:        name,
		ContentType: contentType,
		Size:        input.Size,
		Offset:      0,
		StorageKey:  storageKey,
		Status:      uploads.StatusInProgress,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		transfer, err := tx.Transfers().LockSessionByID(ctx, transferID)
		if err != nil {
			return err
		}
		if transfer.ShareID != shareID || transfer.OwnerCapabilityID != ownerCapabilityID ||
			transfer.Route != "hybrid" || transfer.State != "fallback" ||
			transfer.RecipientCapabilityID == "" || !now.Before(transfer.ExpiresAt) {
			return ErrFallbackUnavailable
		}
		if transfer.FallbackUploadID != "" {
			existingID = transfer.FallbackUploadID
			return nil
		}
		if err := s.ensureFallbackStartDeadline(transfer.UpdatedAt, now); err != nil {
			return err
		}
		reservation, err := tx.Downloads().GetByTransferID(ctx, transferID)
		if err != nil {
			if errors.Is(err, downloads.ErrNotFound) {
				return ErrFallbackUnavailable
			}
			return err
		}
		if reservation.ShareID != shareID ||
			reservation.CapabilityID != transfer.RecipientCapabilityID ||
			reservation.Status != downloads.StatusActive ||
			reservation.Route != downloads.RouteDirect {
			return ErrFallbackUnavailable
		}
		if err := tx.Downloads().TransferToServer(ctx, reservation.ID); err != nil {
			return err
		}
		if err := s.reserve(ctx, tx, upload, now); err != nil {
			return err
		}
		transfer.FallbackUploadID = upload.ID
		transfer.UpdatedAt = now
		return tx.Transfers().UpdateSession(ctx, transfer)
	})
	if err != nil {
		abortErr := s.storage.AbortUpload(ctx, handle)
		if abortErr != nil {
			return uploads.Upload{}, errors.Join(err, fmt.Errorf("uploads: abort fallback storage after transaction failure: %w", abortErr))
		}
		return uploads.Upload{}, err
	}
	if existingID != "" {
		if abortErr := s.storage.AbortUpload(ctx, handle); abortErr != nil {
			return uploads.Upload{}, fmt.Errorf("uploads: abort redundant fallback upload: %w", abortErr)
		}
		return s.repo.Uploads().GetByID(ctx, existingID)
	}
	return upload, nil
}

// CreateText adds an inline text item to a share. Inline text is admitted like
// any other content: it draws on the share's file count and size quota, and it
// activates a pending share on its first item, so a text-only share becomes
// accessible without an upload.
func (s *Service) CreateText(ctx context.Context, shareID string, input TextInput) (TextResult, error) {
	if strings.TrimSpace(input.Text) == "" {
		return TextResult{}, ErrInvalidText
	}
	size := int64(len(input.Text))
	if s.limits.MaxFileSize > 0 && size > s.limits.MaxFileSize {
		return TextResult{}, ErrFileTooLarge
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = "note.txt"
	}

	now := s.now().UTC()
	item, err := sessions.NewTextItem(shareID, name, input.Text, now)
	if err != nil {
		return TextResult{}, err
	}

	var share sessions.Share
	for attempt := 0; attempt < maxCompleteAttempts; attempt++ {
		err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
			current, err := tx.Shares().LockByID(ctx, shareID)
			if err != nil {
				return err
			}
			if err := s.ensureAccepting(current, now); err != nil {
				return err
			}
			usage, err := s.usage(ctx, tx, shareID)
			if err != nil {
				return err
			}
			if err := s.checkQuota(usage, size); err != nil {
				return err
			}
			if err := tx.Items().Create(ctx, item); err != nil {
				return err
			}
			share, err = s.activate(ctx, tx, current, now)
			return err
		})
		if !errors.Is(err, sessions.ErrConflict) {
			break
		}
	}
	if err != nil {
		return TextResult{}, err
	}
	return TextResult{Item: item, Share: share}, nil
}

// reserve re-checks the share's limits while holding its row lock and records
// the upload in the same transaction. Concurrent creates for one share
// serialize here, so the file count, in-progress count, and total size cannot
// be overshot between a check and the insert.
func (s *Service) reserve(ctx context.Context, tx dbpkg.Repository, upload uploads.Upload, now time.Time) error {
	share, err := tx.Shares().LockByID(ctx, upload.ShareID)
	if err != nil {
		return err
	}
	if err := s.ensureAccepting(share, now); err != nil {
		return err
	}

	usage, err := s.usage(ctx, tx, upload.ShareID)
	if err != nil {
		return err
	}
	if s.limits.MaxConcurrentUploads > 0 && usage.inProgress >= s.limits.MaxConcurrentUploads {
		return ErrTooManyConcurrentUploads
	}
	if err := s.checkQuota(usage, upload.Size); err != nil {
		return err
	}
	return tx.Uploads().Create(ctx, upload)
}

// contentUsage is the capacity a share has already reserved.
type contentUsage struct {
	files      int
	inProgress int
	size       int64
}

// usage counts a share's reserved content: every upload that is not aborted,
// plus inline text items, which have no upload row. File items are left out
// because each one mirrors a completed upload.
func (s *Service) usage(ctx context.Context, repo dbpkg.Repository, shareID string) (contentUsage, error) {
	var usage contentUsage

	stored, err := repo.Uploads().ListByShare(ctx, shareID)
	if err != nil {
		return contentUsage{}, err
	}
	for _, current := range stored {
		if current.Status == uploads.StatusAborted {
			continue
		}
		usage.files++
		usage.size += current.Size
		if current.Status == uploads.StatusInProgress {
			usage.inProgress++
		}
	}

	items, err := repo.Items().ListByShare(ctx, shareID)
	if err != nil {
		return contentUsage{}, err
	}
	for _, item := range items {
		if item.Kind != sessions.ItemKindText && item.Delivery != sessions.DeliveryDirect {
			continue
		}
		usage.files++
		usage.size += item.Size
	}
	return usage, nil
}

// checkQuota enforces the file-count and total-size limits for one more item.
func (s *Service) checkQuota(usage contentUsage, size int64) error {
	if s.limits.MaxFilesPerShare > 0 && usage.files >= s.limits.MaxFilesPerShare {
		return ErrTooManyFiles
	}
	if s.limits.MaxShareSize > 0 && (usage.size > s.limits.MaxShareSize || size > s.limits.MaxShareSize-usage.size) {
		return ErrShareQuotaExceeded
	}
	return nil
}

// activate makes a pending share live once it holds its first item. It returns
// the share unchanged when it is already active or terminal.
func (s *Service) activate(ctx context.Context, tx dbpkg.Repository, share sessions.Share, now time.Time) (sessions.Share, error) {
	if share.Status != sessions.StatusCreated && share.Status != sessions.StatusUploading {
		return share, nil
	}

	expectedVersion := share.Version
	if share.Status == sessions.StatusCreated {
		if err := share.BeginUploading(now); err != nil {
			return sessions.Share{}, err
		}
	}
	lifetime := share.RequestedLifetime
	if lifetime <= 0 {
		lifetime = s.limits.DefaultLifetime
	}
	if err := share.Activate(now, lifetime, s.limits.MaxLifetime); err != nil {
		return sessions.Share{}, err
	}
	if err := tx.Shares().Update(ctx, share, expectedVersion); err != nil {
		return sessions.Share{}, err
	}
	return share, nil
}

// Get returns an upload. In-progress uploads are reconciled with storage so the
// reported offset reflects persisted bytes even if a prior progress write
// failed.
func (s *Service) Get(ctx context.Context, id string) (uploads.Upload, error) {
	upload, err := s.repo.Uploads().GetByID(ctx, id)
	if err != nil {
		return uploads.Upload{}, err
	}
	if upload.Status == uploads.StatusInProgress {
		handle, err := s.storage.ResumeUpload(ctx, upload.ID)
		switch {
		case err == nil:
			upload.Offset = handle.Offset
		case errors.Is(err, storage.ErrUploadNotFound):
			// Keep the database value; cleanup or recovery will reconcile it.
		default:
			return uploads.Upload{}, err
		}
	}
	return upload, nil
}

// WriteChunk appends a chunk at the persisted offset and advances the stored
// progress.
func (s *Service) WriteChunk(ctx context.Context, id string, offset int64, reader io.Reader, size int64) (uploads.Upload, error) {
	upload, err := s.repo.Uploads().GetByID(ctx, id)
	if err != nil {
		return uploads.Upload{}, err
	}
	switch upload.Status {
	case uploads.StatusCompleted:
		return uploads.Upload{}, ErrUploadCompleted
	case uploads.StatusAborted:
		return uploads.Upload{}, ErrUploadAborted
	}
	if size < 0 {
		return uploads.Upload{}, ErrInvalidSize
	}

	now := s.now().UTC()
	share, err := s.repo.Shares().GetByID(ctx, upload.ShareID)
	if err != nil {
		return uploads.Upload{}, err
	}
	if err := s.ensureAccepting(share, now); err != nil {
		return uploads.Upload{}, err
	}

	handle, err := s.storage.ResumeUpload(ctx, upload.ID)
	if err != nil {
		if errors.Is(err, storage.ErrUploadNotFound) {
			return uploads.Upload{}, ErrUploadIncomplete
		}
		return uploads.Upload{}, err
	}
	// Chunks may arrive in any order; storage records which byte ranges it has
	// and reports the contiguous progress after the write.
	if size > upload.Size-offset {
		return uploads.Upload{}, ErrChunkTooLarge
	}

	handle, err = s.storage.WriteChunk(ctx, handle, offset, reader, size)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrOffsetMismatch):
			return uploads.Upload{}, ErrOffsetMismatch
		case errors.Is(err, storage.ErrSizeExceeded):
			return uploads.Upload{}, ErrChunkTooLarge
		case errors.Is(err, storage.ErrUploadNotFound):
			return uploads.Upload{}, ErrUploadIncomplete
		default:
			return uploads.Upload{}, err
		}
	}

	if err := s.repo.Uploads().UpdateProgress(ctx, upload.ID, handle.Offset, now); err != nil {
		return uploads.Upload{}, fmt.Errorf("uploads: record progress: %w", err)
	}
	upload.Offset = handle.Offset
	upload.UpdatedAt = now
	return upload, nil
}

// Complete finalizes storage, creates the item, and activates a pending share
// on its first item. Repeating completion for an already finalized upload
// returns the existing item.
func (s *Service) Complete(ctx context.Context, id string) (CompleteResult, error) {
	return s.complete(ctx, id, "")
}

// CompleteWithHash finalizes an upload and records the SHA-256 the sender
// computed. When the same share already holds a file item with that hash and
// size, the new item points at the existing stored object and the duplicate
// object is removed, so identical files in one share take space once. The hash
// is declarative: the server does not read back the object to verify it.
func (s *Service) CompleteWithHash(ctx context.Context, id, declaredSHA256 string) (CompleteResult, error) {
	sha := strings.ToLower(strings.TrimSpace(declaredSHA256))
	if sha != "" {
		if len(sha) != 64 {
			return CompleteResult{}, ErrInvalidHash
		}
		if _, err := hex.DecodeString(sha); err != nil {
			return CompleteResult{}, ErrInvalidHash
		}
	}
	return s.complete(ctx, id, sha)
}

func (s *Service) complete(ctx context.Context, id, sha256 string) (CompleteResult, error) {
	upload, err := s.repo.Uploads().GetByID(ctx, id)
	if err != nil {
		return CompleteResult{}, err
	}
	switch upload.Status {
	case uploads.StatusCompleted:
		return s.completedResult(ctx, upload)
	case uploads.StatusAborted:
		return CompleteResult{}, ErrUploadAborted
	}

	now := s.now().UTC()
	share, err := s.repo.Shares().GetByID(ctx, upload.ShareID)
	if err != nil {
		return CompleteResult{}, err
	}
	if err := s.ensureAccepting(share, now); err != nil {
		return CompleteResult{}, err
	}

	finalized := false
	handle, err := s.storage.ResumeUpload(ctx, upload.ID)
	switch {
	case err == nil:
		if handle.Offset != upload.Size {
			return CompleteResult{}, ErrUploadIncomplete
		}
	case errors.Is(err, storage.ErrUploadNotFound):
		if err := s.objectFinalized(ctx, upload); err != nil {
			return CompleteResult{}, err
		}
		finalized = true
	default:
		return CompleteResult{}, err
	}

	if !finalized {
		if _, err := s.storage.CompleteUpload(ctx, handle); err != nil {
			if errors.Is(err, storage.ErrUploadNotFound) {
				if err := s.objectFinalized(ctx, upload); err != nil {
					return CompleteResult{}, err
				}
			} else {
				return CompleteResult{}, err
			}
		}
	}

	item, err := sessions.NewFileItem(upload.ShareID, upload.Name, upload.ContentType, upload.StorageKey, upload.Size, now)
	if err != nil {
		return CompleteResult{}, err
	}
	item.SHA256 = sha256

	var txErr error
	for attempt := 0; attempt < maxCompleteAttempts; attempt++ {
		txErr = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
			return s.completeInTx(ctx, tx, upload, &item, now)
		})
		if txErr == nil || errors.Is(txErr, errAlreadyCompleted) || !errors.Is(txErr, sessions.ErrConflict) {
			break
		}
	}
	err = txErr
	if err != nil {
		if errors.Is(err, errAlreadyCompleted) {
			latest, getErr := s.repo.Uploads().GetByID(ctx, id)
			if getErr != nil {
				return CompleteResult{}, getErr
			}
			return s.completedResult(ctx, latest)
		}

		latest, getErr := s.repo.Uploads().GetByID(ctx, id)
		if getErr == nil && latest.Status == uploads.StatusCompleted {
			return s.completedResult(ctx, latest)
		}

		// Keep the finalized object when optimistic retries are exhausted so a
		// later completion request can finish database finalization.
		if errors.Is(err, sessions.ErrConflict) {
			return CompleteResult{}, err
		}

		cleanupErr := s.storage.Delete(ctx, upload.StorageKey)
		if cleanupErr != nil {
			return CompleteResult{}, errors.Join(err, fmt.Errorf("uploads: remove unfinalized object: %w", cleanupErr))
		}
		return CompleteResult{}, err
	}

	if item.StorageKey != upload.StorageKey {
		if err := s.storage.Delete(ctx, upload.StorageKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return CompleteResult{}, fmt.Errorf("uploads: remove duplicate object: %w", err)
		}
	}

	upload.Status = uploads.StatusCompleted
	upload.ItemID = item.ID
	upload.Offset = upload.Size
	upload.UpdatedAt = now
	upload.CompletedAt = &now

	updatedShare, err := s.repo.Shares().GetByID(ctx, upload.ShareID)
	if err != nil {
		return CompleteResult{}, err
	}
	return CompleteResult{Upload: upload, Item: item, Share: updatedShare}, nil
}

// Abort discards an in-progress upload. Database abort is idempotent; storage
// cleanup is best-effort so abandoned uploads can be retried by the worker.
func (s *Service) Abort(ctx context.Context, id string) (uploads.Upload, error) {
	upload, err := s.repo.Uploads().GetByID(ctx, id)
	if err != nil {
		return uploads.Upload{}, err
	}
	switch upload.Status {
	case uploads.StatusAborted:
		// Retry storage cleanup so a failed first abort can be repaired by a
		// repeated request while remaining idempotent from the caller's view.
		if err := s.storage.AbortUpload(ctx, storage.UploadHandle{ID: upload.ID, Key: upload.StorageKey}); err != nil {
			return uploads.Upload{}, fmt.Errorf("uploads: remove storage upload: %w", err)
		}
		return upload, nil
	case uploads.StatusCompleted:
		return uploads.Upload{}, ErrUploadCompleted
	}

	now := s.now().UTC()
	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		if err := tx.Uploads().Abort(ctx, upload.ID, now); err != nil {
			return err
		}
		transfers, err := tx.Transfers().ListUnexpiredSessions(ctx, now)
		if err != nil {
			return err
		}
		for _, transfer := range transfers {
			if transfer.FallbackUploadID == upload.ID {
				if reservation, err := tx.Downloads().GetByTransferID(ctx, transfer.ID); err == nil &&
					reservation.Status == downloads.StatusActive {
					if err := tx.Downloads().Release(ctx, reservation.ID, now); err != nil {
						return err
					}
				}
				if transfer.State == "fallback" {
					transfer.State = "failed"
					transfer.UpdatedAt = now
				}
				if err := tx.Transfers().UpdateSession(ctx, transfer); err != nil {
					return err
				}
				break
			}
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, uploads.ErrInvalidTransition) {
			latest, getErr := s.repo.Uploads().GetByID(ctx, id)
			if getErr == nil && latest.Status == uploads.StatusCompleted {
				return uploads.Upload{}, ErrUploadCompleted
			}
		}
		return uploads.Upload{}, err
	}

	if err := s.storage.AbortUpload(ctx, storage.UploadHandle{ID: upload.ID, Key: upload.StorageKey}); err != nil {
		return uploads.Upload{}, fmt.Errorf("uploads: remove storage upload: %w", err)
	}

	upload.Status = uploads.StatusAborted
	upload.UpdatedAt = now
	return upload, nil
}

func (s *Service) completeInTx(ctx context.Context, tx dbpkg.Repository, upload uploads.Upload, item *sessions.Item, now time.Time) error {
	current, err := tx.Uploads().GetByID(ctx, upload.ID)
	if err != nil {
		return err
	}
	switch current.Status {
	case uploads.StatusCompleted:
		return errAlreadyCompleted
	case uploads.StatusAborted:
		return ErrUploadAborted
	}

	currentShare, err := tx.Shares().GetByID(ctx, upload.ShareID)
	if err != nil {
		return err
	}
	if err := s.ensureAccepting(currentShare, now); err != nil {
		return err
	}

	if item.SHA256 != "" {
		existing, err := tx.Items().FindServerFileByHash(ctx, upload.ShareID, item.SHA256, item.Size)
		switch {
		case err == nil:
			item.StorageKey = existing.StorageKey
		case errors.Is(err, sessions.ErrItemNotFound):
		default:
			return err
		}
	}
	if err := tx.Items().Create(ctx, *item); err != nil {
		return err
	}
	if err := tx.Uploads().Complete(ctx, upload.ID, item.ID, now); err != nil {
		return err
	}

	if _, err := s.activate(ctx, tx, currentShare, now); err != nil {
		return err
	}
	return nil
}

func (s *Service) completedResult(ctx context.Context, upload uploads.Upload) (CompleteResult, error) {
	item, err := s.repo.Items().GetByID(ctx, upload.ItemID)
	if err != nil {
		return CompleteResult{}, err
	}
	share, err := s.repo.Shares().GetByID(ctx, upload.ShareID)
	if err != nil {
		return CompleteResult{}, err
	}
	return CompleteResult{Upload: upload, Item: item, Share: share}, nil
}

func (s *Service) objectFinalized(ctx context.Context, upload uploads.Upload) error {
	info, err := s.storage.Stat(ctx, upload.StorageKey)
	if err != nil {
		if errors.Is(err, storage.ErrNotFound) {
			return ErrUploadIncomplete
		}
		return err
	}
	if info.Size != upload.Size {
		return fmt.Errorf("%w: stored object size %d does not match declared size %d", ErrUploadIncomplete, info.Size, upload.Size)
	}
	return nil
}

func (s *Service) ensureFallbackStartDeadline(fallbackAt, now time.Time) error {
	deadline := s.limits.FallbackStartLifetime
	if deadline <= 0 {
		deadline = 2 * time.Minute
	}
	if now.Before(fallbackAt) {
		return ErrFallbackUnavailable
	}
	if now.Sub(fallbackAt) > deadline {
		return ErrFallbackDeadlineExceeded
	}
	return nil
}

func (s *Service) ensureAccepting(share sessions.Share, now time.Time) error {
	switch share.Status {
	case sessions.StatusCreated, sessions.StatusUploading:
		if !now.Before(share.UploadDeadline) {
			return ErrUploadWindowClosed
		}
	case sessions.StatusActive:
		if !share.Accessible(now) {
			return ErrShareClosed
		}
	default:
		return ErrShareClosed
	}
	return nil
}
