// Package expiration implements idempotent lifecycle sweeps: expiring active
// shares, cancelling shares that never finished uploading, retiring expired
// approval requests and delivery reservations, aborting abandoned uploads, deleting
// expired access codes, retrying incomplete deletions, and removing finalized
// objects that no upload session references.
//
// Every task is safe to repeat after a crash or to run alongside another worker.
// A sweep that loses an optimistic race skips that row instead of failing the
// batch.
package expiration

import (
	"context"
	"errors"
	"fmt"
	"time"

	"clyp.app/backend/internal/access"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/uploads"
)

// Repository is the persistence surface the sweeps need.
type Repository interface {
	Shares() sessions.ShareRepository
	Access() access.Repository
	Downloads() downloads.Repository
	Uploads() uploads.Repository
	Transfers() dbpkg.TransferRepository
}

// Purger removes everything a deleted share still holds. The shares service
// implements it, so a retry uses the same code path as a creator delete.
type Purger interface {
	Delete(ctx context.Context, id string) (sessions.Share, error)
}

const (
	// batchSize bounds how many rows one task handles per sweep.
	batchSize = 100

	// defaultAbandonedAfter is how long an in-progress upload may sit untouched
	// before it is treated as abandoned. Uploads hold quota from creation, so
	// this also bounds how long a crashed client can block a share.
	defaultAbandonedAfter = time.Hour

	// defaultOrphanGrace is how long an unreferenced object must have existed
	// before it is deleted, so objects from uploads that are still starting up
	// are left alone.
	defaultOrphanGrace = time.Hour
)

// Stats reports what a sweep changed.
type Stats struct {
	ExpiredShares          int
	CancelledPendingShares int
	ExpiredRequests        int
	ExpiredLeases          int
	AbortedUploads         int
	DeletedCodes           int
	PurgedExpiredShares    int
	RetriedDeletions       int
	DeletedObjects         int
	DeletedTransferTickets int
}

// Runner performs lifecycle sweeps.
type Runner struct {
	repo Repository
	now  func() time.Time

	objects storage.ObjectStorage
	lister  storage.ObjectLister
	purger  Purger

	abandonedAfter time.Duration
	orphanGrace    time.Duration
}

// Option configures optional sweep capabilities.
type Option func(*Runner)

// WithObjectStorage lets the sweeps abort abandoned uploads and delete orphaned
// objects. A backend that also implements storage.ObjectLister enables object
// reconciliation; otherwise that sweep is skipped.
func WithObjectStorage(objectStorage storage.ObjectStorage) Option {
	return func(r *Runner) {
		r.objects = objectStorage
		if lister, ok := objectStorage.(storage.ObjectLister); ok {
			r.lister = lister
		}
	}
}

// WithPurger enables retries of deletions that did not finish.
func WithPurger(purger Purger) Option {
	return func(r *Runner) {
		r.purger = purger
	}
}

// WithAbandonedAfter overrides how long an untouched in-progress upload
// survives.
func WithAbandonedAfter(after time.Duration) Option {
	return func(r *Runner) {
		if after > 0 {
			r.abandonedAfter = after
		}
	}
}

// WithOrphanGrace overrides how old an unreferenced object must be before it is
// deleted.
func WithOrphanGrace(grace time.Duration) Option {
	return func(r *Runner) {
		if grace > 0 {
			r.orphanGrace = grace
		}
	}
}

// NewRunner constructs a runner. If now is nil, time.Now is used.
func NewRunner(repo Repository, now func() time.Time, options ...Option) *Runner {
	if now == nil {
		now = time.Now
	}
	runner := &Runner{
		repo:           repo,
		now:            now,
		abandonedAfter: defaultAbandonedAfter,
		orphanGrace:    defaultOrphanGrace,
	}
	for _, option := range options {
		option(runner)
	}
	return runner
}

// Run executes every sweep once and reports what was changed. Tasks are
// independent, so their errors are joined rather than stopping the sweep early.
func (r *Runner) Run(ctx context.Context) (Stats, error) {
	now := r.now().UTC()

	expiredShares, errExpire := r.expireShares(ctx, now)
	cancelledShares, errPending := r.cancelPendingShares(ctx, now)
	expiredRequests, errRequests := r.expireRequests(ctx, now)
	expiredLeases, errLeases := r.expireLeases(ctx, now)
	abortedUploads, errUploads := r.abortAbandonedUploads(ctx, now)
	deletedCodes, errCodes := r.deleteExpiredCodes(ctx, now)
	deletedTickets, errTickets := r.deleteExpiredTransferTickets(ctx, now)
	purgedExpiredShares, retriedDeletions, errDeletions := r.retryDeletions(ctx)
	// Objects run last so anything freed by the sweeps above is reclaimed in the
	// same pass.
	deletedObjects, errObjects := r.deleteOrphanedObjects(ctx, now)

	return Stats{
		ExpiredShares:          expiredShares,
		CancelledPendingShares: cancelledShares,
		ExpiredRequests:        expiredRequests,
		ExpiredLeases:          expiredLeases,
		AbortedUploads:         abortedUploads,
		DeletedCodes:           deletedCodes,
		PurgedExpiredShares:    purgedExpiredShares,
		RetriedDeletions:       retriedDeletions,
		DeletedObjects:         deletedObjects,
		DeletedTransferTickets: deletedTickets,
	}, errors.Join(
		errExpire,
		errPending,
		errRequests,
		errLeases,
		errUploads,
		errCodes,
		errDeletions,
		errObjects,
		errTickets,
	)
}

func (r *Runner) deleteExpiredTransferTickets(ctx context.Context, now time.Time) (int, error) {
	if r.repo.Transfers() == nil {
		return 0, nil
	}
	if err := r.repo.Transfers().DeleteExpiredTickets(ctx, now); err != nil {
		return 0, fmt.Errorf("expiration: delete expired transfer tickets: %w", err)
	}
	return 0, nil
}

func (r *Runner) expireShares(ctx context.Context, now time.Time) (int, error) {
	expired, err := r.repo.Shares().ListExpired(ctx, now, batchSize)
	if err != nil {
		return 0, fmt.Errorf("expiration: list expired shares: %w", err)
	}

	changed := 0
	var errs []error
	for _, share := range expired {
		if share.Status != sessions.StatusActive {
			continue
		}
		expectedVersion := share.Version
		if err := share.Expire(now); err != nil {
			errs = append(errs, fmt.Errorf("expiration: expire share %q: %w", share.ID, err))
			continue
		}
		persisted, err := r.persistShare(ctx, share, expectedVersion, "expire")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if persisted {
			changed++
		}
	}
	return changed, errors.Join(errs...)
}

func (r *Runner) cancelPendingShares(ctx context.Context, now time.Time) (int, error) {
	pending, err := r.repo.Shares().ListPendingPastDeadline(ctx, now, batchSize)
	if err != nil {
		return 0, fmt.Errorf("expiration: list pending shares: %w", err)
	}

	changed := 0
	var errs []error
	for _, share := range pending {
		if share.Status != sessions.StatusCreated && share.Status != sessions.StatusUploading {
			continue
		}
		expectedVersion := share.Version
		if err := share.Cancel(now); err != nil {
			errs = append(errs, fmt.Errorf("expiration: cancel share %q: %w", share.ID, err))
			continue
		}
		persisted, err := r.persistShare(ctx, share, expectedVersion, "cancel")
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if persisted {
			changed++
		}
	}
	return changed, errors.Join(errs...)
}

func (r *Runner) expireRequests(ctx context.Context, now time.Time) (int, error) {
	expired, err := r.repo.Access().ListExpiredRequests(ctx, now, batchSize)
	if err != nil {
		return 0, fmt.Errorf("expiration: list expired access requests: %w", err)
	}

	changed := 0
	var errs []error
	for _, request := range expired {
		if err := r.repo.Access().ExpireRequest(ctx, request.ID, now); err != nil {
			if errors.Is(err, access.ErrInvalidTransition) || errors.Is(err, access.ErrNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("expiration: expire access request %q: %w", request.ID, err))
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

func (r *Runner) expireLeases(ctx context.Context, now time.Time) (int, error) {
	expired, err := r.repo.Downloads().ListExpired(ctx, now, batchSize)
	if err != nil {
		return 0, fmt.Errorf("expiration: list expired download leases: %w", err)
	}

	changed := 0
	var errs []error
	for _, lease := range expired {
		if err := r.repo.Downloads().Expire(ctx, lease.ID, now); err != nil {
			if errors.Is(err, downloads.ErrNotActive) || errors.Is(err, downloads.ErrNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("expiration: expire download lease %q: %w", lease.ID, err))
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

// abortAbandonedUploads releases the quota held by uploads a client started and
// never finished. Storage is aborted before the row is marked so a failed
// cleanup leaves the upload in progress for the next sweep to retry.
func (r *Runner) abortAbandonedUploads(ctx context.Context, now time.Time) (int, error) {
	abandoned, err := r.repo.Uploads().ListAbandoned(ctx, now.Add(-r.abandonedAfter), batchSize)
	if err != nil {
		return 0, fmt.Errorf("expiration: list abandoned uploads: %w", err)
	}

	changed := 0
	var errs []error
	for _, upload := range abandoned {
		if r.objects != nil {
			handle := storage.UploadHandle{ID: upload.ID, Key: upload.StorageKey}
			if err := r.objects.AbortUpload(ctx, handle); err != nil && !errors.Is(err, storage.ErrUploadNotFound) {
				errs = append(errs, fmt.Errorf("expiration: abort upload storage %q: %w", upload.ID, err))
				continue
			}
		}
		if err := r.repo.Uploads().Abort(ctx, upload.ID, now); err != nil {
			if errors.Is(err, uploads.ErrInvalidTransition) || errors.Is(err, uploads.ErrNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("expiration: abort upload %q: %w", upload.ID, err))
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

// deleteExpiredCodes removes codes that can no longer resolve. Their approval
// requests cascade with them.
func (r *Runner) deleteExpiredCodes(ctx context.Context, now time.Time) (int, error) {
	expired, err := r.repo.Access().ListExpiredCodes(ctx, now, batchSize)
	if err != nil {
		return 0, fmt.Errorf("expiration: list expired access codes: %w", err)
	}

	changed := 0
	var errs []error
	for _, code := range expired {
		if err := r.repo.Access().DeleteCode(ctx, code.ID); err != nil {
			if errors.Is(err, access.ErrNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("expiration: delete access code %q: %w", code.ID, err))
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

// retryDeletions purges expired shares and finishes deletions whose metadata
// purge did not complete, for example after a process stopped mid-cleanup.
func (r *Runner) retryDeletions(ctx context.Context) (int, int, error) {
	if r.purger == nil {
		return 0, 0, nil
	}

	pending, err := r.repo.Shares().ListDeletionPending(ctx, batchSize)
	if err != nil {
		return 0, 0, fmt.Errorf("expiration: list deletion pending shares: %w", err)
	}

	purgedExpired := 0
	retriedDeletions := 0
	var errs []error
	for _, share := range pending {
		if _, err := r.purger.Delete(ctx, share.ID); err != nil {
			if errors.Is(err, sessions.ErrNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("expiration: retry deletion %q: %w", share.ID, err))
			continue
		}
		if share.Status == sessions.StatusExpired {
			purgedExpired++
		} else {
			retriedDeletions++
		}
	}
	return purgedExpired, retriedDeletions, errors.Join(errs...)
}

// deleteOrphanedObjects removes finalized objects that no live upload session
// references. Objects younger than the grace window are skipped so an upload
// that finalized just before the sweep keeps its data.
func (r *Runner) deleteOrphanedObjects(ctx context.Context, now time.Time) (int, error) {
	if r.lister == nil || r.objects == nil {
		return 0, nil
	}

	objects, err := r.lister.ListObjects(ctx)
	if err != nil {
		return 0, fmt.Errorf("expiration: list objects: %w", err)
	}
	keys, err := r.repo.Uploads().ListStorageKeys(ctx)
	if err != nil {
		return 0, fmt.Errorf("expiration: list referenced storage keys: %w", err)
	}

	referenced := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		referenced[key] = struct{}{}
	}

	cutoff := now.Add(-r.orphanGrace)
	changed := 0
	var errs []error
	for _, object := range objects {
		if _, ok := referenced[object.Key]; ok {
			continue
		}
		if object.ModTime.After(cutoff) {
			continue
		}
		if err := r.objects.Delete(ctx, object.Key); err != nil {
			if errors.Is(err, storage.ErrNotFound) {
				continue
			}
			errs = append(errs, fmt.Errorf("expiration: delete object %q: %w", object.Key, err))
			continue
		}
		changed++
	}
	return changed, errors.Join(errs...)
}

// persistShare stores an already-mutated share. A lost optimistic race means
// another worker handled the row, which is not a failure.
func (r *Runner) persistShare(ctx context.Context, share sessions.Share, expectedVersion int64, action string) (bool, error) {
	if err := r.repo.Shares().Update(ctx, share, expectedVersion); err != nil {
		if errors.Is(err, sessions.ErrConflict) {
			return false, nil
		}
		return false, fmt.Errorf("expiration: %s share %q: %w", action, share.ID, err)
	}
	return true, nil
}
