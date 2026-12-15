// Package service implements shared delivery reservations for server
// downloads and direct transfers, plus server-side content streaming.
//
// A lease authorizes its own range requests and retries, so resuming a transfer
// does not consume additional download slots.
package service

import (
	"bytes"
	"context"
	"errors"
	"io"
	"time"

	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/id"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/shares"
	"clyp.app/backend/internal/storage"
)

// Repository is the persistence surface required by the download service.
type Repository interface {
	dbpkg.Repository
	dbpkg.Transactioner
}

// ObjectStorage is the subset of storage used to stream items.
type ObjectStorage interface {
	Get(ctx context.Context, key string) (io.ReadCloser, error)
	GetRange(ctx context.Context, key string, offset int64, length int64) (io.ReadCloser, error)
}

// Limits contains the download limits the service enforces.
type Limits struct {
	// MaxConcurrent bounds active leases per share. Zero means unlimited.
	MaxConcurrent int
	// LeaseLifetime is how long a logical download may run before it is expired.
	LeaseLifetime time.Duration
}

// Service implements download use cases.
type Service struct {
	repo    Repository
	storage ObjectStorage
	limits  Limits
	now     func() time.Time
}

// NewService constructs a download service. If now is nil, time.Now is used.
func NewService(repo Repository, objectStorage ObjectStorage, limits Limits, now func() time.Time) *Service {
	if now == nil {
		now = time.Now
	}
	return &Service{repo: repo, storage: objectStorage, limits: limits, now: now}
}

// Claim reserves one logical download slot and returns the lease plus the item
// it authorizes. The slot and any download-limit check are committed atomically
// with the lease, so racing claims cannot overshoot either.
func (s *Service) Claim(ctx context.Context, shareID, itemID, capabilityID string) (downloads.Lease, sessions.Item, error) {
	now := s.now().UTC()

	share, err := s.repo.Shares().GetByID(ctx, shareID)
	if err != nil {
		if errors.Is(err, sessions.ErrNotFound) {
			return downloads.Lease{}, sessions.Item{}, shares.ErrContentUnavailable
		}
		return downloads.Lease{}, sessions.Item{}, err
	}
	if !share.Accessible(now) {
		return downloads.Lease{}, sessions.Item{}, shares.ErrContentUnavailable
	}

	item, err := s.repo.Items().GetByID(ctx, itemID)
	if err != nil {
		if errors.Is(err, sessions.ErrItemNotFound) {
			return downloads.Lease{}, sessions.Item{}, sessions.ErrItemNotFound
		}
		return downloads.Lease{}, sessions.Item{}, err
	}
	if item.ShareID != share.ID {
		return downloads.Lease{}, sessions.Item{}, sessions.ErrItemNotFound
	}
	if item.Delivery == sessions.DeliveryDirect {
		return downloads.Lease{}, sessions.Item{}, shares.ErrContentUnavailable
	}

	if s.limits.LeaseLifetime <= 0 {
		return downloads.Lease{}, sessions.Item{}, errors.New("downloads: lease lifetime must be positive")
	}

	leaseID, err := id.New("dll")
	if err != nil {
		return downloads.Lease{}, sessions.Item{}, err
	}
	lease := downloads.Lease{
		ID:           leaseID,
		ShareID:      share.ID,
		ItemID:       item.ID,
		Route:        downloads.RouteServer,
		CapabilityID: capabilityID,
		Status:       downloads.StatusActive,
		CreatedAt:    now,
		ExpiresAt:    now.Add(s.limits.LeaseLifetime),
	}
	if err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		return s.reserveSlot(ctx, tx, lease, now)
	}); err != nil {
		// The share may have been deleted between the checks above and the lock.
		if errors.Is(err, sessions.ErrNotFound) {
			return downloads.Lease{}, sessions.Item{}, shares.ErrContentUnavailable
		}
		return downloads.Lease{}, sessions.Item{}, err
	}
	return lease, item, nil
}

// ReserveDirect reserves the same share capacity used by server download
// leases before a direct transfer begins. The transfer ID makes retries
// idempotent and allows fallback to keep the same logical reservation.
func (s *Service) ReserveDirect(ctx context.Context, shareID, transferID, capabilityID string, expiresAt time.Time) (downloads.Lease, bool, error) {
	now := s.now().UTC()
	if shareID == "" || transferID == "" || capabilityID == "" || !expiresAt.After(now) {
		return downloads.Lease{}, false, downloads.ErrInvalidLease
	}

	existing, err := s.repo.Downloads().GetByTransferID(ctx, transferID)
	if err == nil {
		if existing.ShareID != shareID || existing.CapabilityID != capabilityID ||
			existing.Route != downloads.RouteDirect || !existing.Active(now) {
			return downloads.Lease{}, false, downloads.ErrConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, downloads.ErrNotFound) {
		return downloads.Lease{}, false, err
	}

	reservationID, err := id.New("dvr")
	if err != nil {
		return downloads.Lease{}, false, err
	}
	reservation := downloads.Lease{
		ID:           reservationID,
		ShareID:      shareID,
		TransferID:   transferID,
		Route:        downloads.RouteDirect,
		CapabilityID: capabilityID,
		Status:       downloads.StatusActive,
		CreatedAt:    now,
		ExpiresAt:    expiresAt.UTC(),
	}
	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		return s.reserveSlot(ctx, tx, reservation, now)
	})
	if errors.Is(err, downloads.ErrConflict) {
		existing, lookupErr := s.repo.Downloads().GetByTransferID(ctx, transferID)
		if lookupErr == nil && existing.ShareID == shareID &&
			existing.CapabilityID == capabilityID && existing.Route == downloads.RouteDirect &&
			existing.Active(now) {
			return existing, false, nil
		}
		if lookupErr != nil && !errors.Is(lookupErr, downloads.ErrNotFound) {
			return downloads.Lease{}, false, lookupErr
		}
	}
	if err != nil {
		return downloads.Lease{}, false, err
	}
	return reservation, true, nil
}

// ReserveDirectInTx reserves a direct delivery inside the caller's database
// transaction. It is used when recipient approval and binding must commit with
// quota reservation as one operation.
func (s *Service) ReserveDirectInTx(
	ctx context.Context,
	tx dbpkg.Repository,
	shareID, transferID, capabilityID string,
	expiresAt time.Time,
	now time.Time,
) (downloads.Lease, bool, error) {
	now = now.UTC()
	if shareID == "" || transferID == "" || capabilityID == "" || !expiresAt.After(now) {
		return downloads.Lease{}, false, downloads.ErrInvalidLease
	}
	existing, err := tx.Downloads().GetByTransferID(ctx, transferID)
	if err == nil {
		if existing.ShareID != shareID || existing.CapabilityID != capabilityID ||
			existing.Route != downloads.RouteDirect || !existing.Active(now) {
			return downloads.Lease{}, false, downloads.ErrConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, downloads.ErrNotFound) {
		return downloads.Lease{}, false, err
	}
	reservationID, err := id.New("dvr")
	if err != nil {
		return downloads.Lease{}, false, err
	}
	reservation := downloads.Lease{
		ID:           reservationID,
		ShareID:      shareID,
		TransferID:   transferID,
		Route:        downloads.RouteDirect,
		CapabilityID: capabilityID,
		Status:       downloads.StatusActive,
		CreatedAt:    now,
		ExpiresAt:    expiresAt.UTC(),
	}
	if err := s.reserveSlot(ctx, tx, reservation, now); err != nil {
		return downloads.Lease{}, false, err
	}
	return reservation, true, nil
}

// ReleaseByTransfer releases an active reservation associated with a transfer.
// It is safe to call when the transfer never acquired a reservation or has
// already completed.
func (s *Service) ReleaseByTransfer(ctx context.Context, transferID string) error {
	reservation, err := s.repo.Downloads().GetByTransferID(ctx, transferID)
	if errors.Is(err, downloads.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if reservation.Status != downloads.StatusActive {
		return nil
	}
	return s.repo.Downloads().Release(ctx, reservation.ID, s.now().UTC())
}

// TransferToServer changes the route of an active direct reservation without
// allocating another slot.
func (s *Service) TransferToServer(ctx context.Context, transferID string) error {
	reservation, err := s.repo.Downloads().GetByTransferID(ctx, transferID)
	if errors.Is(err, downloads.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if reservation.Status != downloads.StatusActive {
		return downloads.ErrNotActive
	}
	return s.repo.Downloads().TransferToServer(ctx, reservation.ID)
}

// reserveSlot re-checks the share while holding its row lock and records the
// lease in the same transaction. Racing claims serialize on the share, so they
// cannot overshoot its download limit or its concurrent-slot count.
func (s *Service) reserveSlot(ctx context.Context, tx dbpkg.Repository, lease downloads.Lease, now time.Time) error {
	share, err := tx.Shares().LockByID(ctx, lease.ShareID)
	if err != nil {
		return err
	}
	if !share.Accessible(now) {
		return shares.ErrContentUnavailable
	}
	active, err := tx.Downloads().CountActiveByShare(ctx, lease.ShareID, now)
	if err != nil {
		return err
	}
	if share.DownloadLimit != nil && share.DownloadsUsed+active >= *share.DownloadLimit {
		return downloads.ErrDownloadLimitReached
	}
	if s.limits.MaxConcurrent > 0 && active >= s.limits.MaxConcurrent {
		return downloads.ErrTooManyConcurrent
	}
	return tx.Downloads().Create(ctx, lease)
}

// ItemForLease returns the item a live lease authorizes, enforcing that the
// lease is still active and that the share can still serve content.
func (s *Service) ItemForLease(ctx context.Context, leaseID, shareID string) (sessions.Item, error) {
	lease, err := s.repo.Downloads().GetByID(ctx, leaseID)
	if err != nil {
		return sessions.Item{}, err
	}
	if lease.ShareID != shareID {
		return sessions.Item{}, downloads.ErrNotFound
	}

	now := s.now().UTC()
	if !lease.Active(now) {
		return sessions.Item{}, downloads.ErrNotActive
	}

	share, err := s.repo.Shares().GetByID(ctx, shareID)
	if err != nil {
		if errors.Is(err, sessions.ErrNotFound) {
			return sessions.Item{}, shares.ErrContentUnavailable
		}
		return sessions.Item{}, err
	}
	if !share.Accessible(now) {
		return sessions.Item{}, shares.ErrContentUnavailable
	}

	item, err := s.repo.Items().GetByID(ctx, lease.ItemID)
	if err != nil {
		if errors.Is(err, sessions.ErrItemNotFound) {
			return sessions.Item{}, shares.ErrContentUnavailable
		}
		return sessions.Item{}, err
	}
	return item, nil
}

// Open returns a reader for a byte range of item content and the number of
// bytes it will yield. A negative length reads to the end of the item; a range
// past the end is clamped. Inline text items are served from the database.
func (s *Service) Open(ctx context.Context, item sessions.Item, offset, length int64) (io.ReadCloser, int64, error) {
	if item.Delivery == sessions.DeliveryDirect {
		return nil, 0, shares.ErrContentUnavailable
	}
	if offset < 0 || offset > item.Size {
		return nil, 0, storage.ErrInvalidSize
	}

	remaining := item.Size - offset
	if length < 0 || length > remaining {
		length = remaining
	}
	if length == 0 {
		return io.NopCloser(bytes.NewReader(nil)), 0, nil
	}

	if item.Kind == sessions.ItemKindText {
		return io.NopCloser(bytes.NewReader([]byte(item.Text)[offset : offset+length])), length, nil
	}
	if item.StorageKey == "" {
		return nil, 0, storage.ErrNotFound
	}

	if offset == 0 && length == item.Size {
		reader, err := s.storage.Get(ctx, item.StorageKey)
		return reader, length, err
	}
	reader, err := s.storage.GetRange(ctx, item.StorageKey, offset, length)
	return reader, length, err
}

// Presign returns a direct storage URL for an item when the backend can sign
// one. The bool is false when the backend must stream the bytes itself, so the
// caller keeps the server relay. Inline text and direct-delivery items are
// never presigned.
func (s *Service) Presign(ctx context.Context, item sessions.Item, ttl time.Duration, disposition string) (string, bool, error) {
	presigner, ok := s.storage.(storage.Presigner)
	if !ok {
		return "", false, nil
	}
	if item.Delivery == sessions.DeliveryDirect || item.Kind == sessions.ItemKindText || item.StorageKey == "" {
		return "", false, nil
	}
	target, err := presigner.PresignGet(ctx, item.StorageKey, ttl, disposition)
	if err != nil {
		return "", false, err
	}
	return target, true, nil
}

// Complete commits the lease and counts the logical download against the
// share's limit in one transaction.
func (s *Service) Complete(ctx context.Context, leaseID, shareID string) (downloads.Lease, sessions.Share, error) {
	now := s.now().UTC()

	var lease downloads.Lease
	var share sessions.Share

	err := s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		current, err := tx.Downloads().GetByID(ctx, leaseID)
		if err != nil {
			return err
		}
		if current.ShareID != shareID {
			return downloads.ErrNotFound
		}
		if current.Status == downloads.StatusCompleted {
			lease = current
			share, err = tx.Shares().GetByID(ctx, shareID)
			return err
		}
		if !current.Active(now) {
			return downloads.ErrNotActive
		}

		share, err = tx.Shares().LockByID(ctx, shareID)
		if err != nil {
			return err
		}
		if !share.Accessible(now) {
			return shares.ErrContentUnavailable
		}

		expectedVersion := share.Version
		if err := share.RecordDownload(now); err != nil {
			if errors.Is(err, sessions.ErrDownloadLimit) {
				return downloads.ErrDownloadLimitReached
			}
			return err
		}
		if err := tx.Shares().Update(ctx, share, expectedVersion); err != nil {
			return err
		}
		if err := tx.Downloads().Complete(ctx, leaseID, now); err != nil {
			return err
		}
		if current.TransferID != "" && current.Route == downloads.RouteServer {
			transfer, err := tx.Transfers().LockSessionByID(ctx, current.TransferID)
			if err != nil {
				return err
			}
			if transfer.State == "fallback" && transfer.Route == "hybrid" &&
				transfer.FallbackUploadID != "" {
				transfer.State = "completed"
				transfer.UpdatedAt = now
				if err := tx.Transfers().UpdateSession(ctx, transfer); err != nil {
					return err
				}
			}
		}

		lease = current
		lease.Status = downloads.StatusCompleted
		lease.CompletedAt = &now
		return nil
	})
	if err != nil {
		// A deleted share is unavailable content, not a missing lease.
		if errors.Is(err, sessions.ErrNotFound) {
			return downloads.Lease{}, sessions.Share{}, shares.ErrContentUnavailable
		}
		return downloads.Lease{}, sessions.Share{}, err
	}
	return lease, share, nil
}

// Release gives a lease's slot back without counting a completed download, for
// example when the recipient cancels a transfer.
func (s *Service) Release(ctx context.Context, leaseID, shareID string) (downloads.Lease, error) {
	lease, err := s.repo.Downloads().GetByID(ctx, leaseID)
	if err != nil {
		return downloads.Lease{}, err
	}
	if lease.ShareID != shareID {
		return downloads.Lease{}, downloads.ErrNotFound
	}
	if lease.Status == downloads.StatusReleased || lease.Status == downloads.StatusExpired {
		return lease, nil
	}

	now := s.now().UTC()
	if err := s.repo.Downloads().Release(ctx, leaseID, now); err != nil {
		return downloads.Lease{}, err
	}
	lease.Status = downloads.StatusReleased
	lease.ReleasedAt = &now
	return lease, nil
}
