// Package shares implements share creation and lifecycle use cases on top of
// the persistence repositories. It is the place where cross-repository work is
// made atomic.
package shares

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"sync"
	"time"

	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/capabilities"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/storage"
	"clyp.app/backend/internal/uploads"
)

var (
	// ErrInvalidLifetime is returned when a requested lifetime is not allowed.
	ErrInvalidLifetime = errors.New("shares: invalid lifetime")
	// ErrInvalidExtension is returned when a requested extension is not allowed.
	ErrInvalidExtension = errors.New("shares: invalid extension")
	// ErrUnauthenticated is returned when a capability token is missing, unknown,
	// expired, revoked, or not a management capability.
	ErrUnauthenticated = errors.New("shares: invalid or expired management capability")
	// ErrContentUnavailable is returned when a share is not accessible and its
	// content must not be enumerated.
	ErrContentUnavailable = errors.New("shares: share content is not accessible")
	// ErrInvalidPIN is returned when a requested PIN is not acceptable.
	ErrInvalidPIN = errors.New("shares: invalid PIN")
)

// ObjectStorage is the subset of storage used to delete share content.
type ObjectStorage interface {
	Delete(ctx context.Context, key string) error
	AbortUpload(ctx context.Context, upload storage.UploadHandle) error
}

// Option configures a share service.
type Option func(*Service)

// WithObjectStorage enables physical content cleanup when a share is deleted.
// Without it, only database rows are removed; production wiring must provide
// object storage so deletion also removes stored objects.
func WithObjectStorage(objectStorage ObjectStorage) Option {
	return func(s *Service) {
		s.objectStorage = objectStorage
	}
}

// Repository is the persistence surface required by the service.
type Repository interface {
	dbpkg.Repository
	dbpkg.Transactioner
}

// Limits contains the share-related limits the service enforces.
type Limits struct {
	DefaultLifetime time.Duration
	MaxLifetime     time.Duration
	UploadWindow    time.Duration
	// PINParams are the Argon2id parameters used when a creator sets a PIN.
	PINParams access.PINParams
}

// IdleDetachLifetime is how long an active share stays alive after the creator
// ends their session without generating a recovery file, unless a recipient
// actively uses it.
const IdleDetachLifetime = 20 * time.Minute

// Service implements share use cases.
type Service struct {
	repo          Repository
	limits        Limits
	now           func() time.Time
	objectStorage ObjectStorage

	mu             sync.Mutex
	recoveryIssued map[string]struct{}
	detachedCaps   map[string]time.Time
}

// NewService constructs a share service. If now is nil, time.Now is used.
func NewService(repo Repository, limits Limits, now func() time.Time, options ...Option) *Service {
	if now == nil {
		now = time.Now
	}
	if limits.PINParams.Memory == 0 {
		limits.PINParams = access.DefaultPINParams()
	}
	service := &Service{
		repo:           repo,
		limits:         limits,
		now:            now,
		recoveryIssued: make(map[string]struct{}),
		detachedCaps:   make(map[string]time.Time),
	}
	for _, option := range options {
		option(service)
	}
	return service
}

// CreateInput describes a new share.
type CreateInput struct {
	// Lifetime is the requested active lifetime. Zero selects the default.
	Lifetime time.Duration
	// RequireApproval optionally overrides the default approval requirement.
	RequireApproval *bool
}

// CreateResult is returned once a share and its management capability have been
// persisted. ManagementToken is shown to the creator exactly once.
type CreateResult struct {
	Share                    sessions.Share
	ManagementToken          string
	ManagementTokenExpiresAt time.Time
	RecoveryHash             string
}

func managementRecoveryHash(shareID, token string, expiresAt time.Time) string {
	payload := fmt.Sprintf("clyp-management-recovery-v1\n%s\n%s\n%s", shareID, token, expiresAt.UTC().Format(time.RFC3339Nano))
	hash := sha256.Sum256([]byte(payload))
	return hex.EncodeToString(hash[:])
}

var managementPermissions = []capabilities.Permission{
	capabilities.PermissionView,
	capabilities.PermissionEdit,
	capabilities.PermissionManage,
	capabilities.PermissionClose,
	capabilities.PermissionDelete,
	capabilities.PermissionInvite,
}

// Create persists a new share and issues its management capability in one
// transaction. If either write fails, neither is committed.
func (s *Service) Create(ctx context.Context, input CreateInput) (CreateResult, error) {
	now := s.now().UTC()

	lifetime := input.Lifetime
	if lifetime == 0 {
		lifetime = s.limits.DefaultLifetime
	}
	if lifetime <= 0 {
		return CreateResult{}, fmt.Errorf("%w: lifetime must be positive", ErrInvalidLifetime)
	}
	if lifetime > s.limits.MaxLifetime {
		return CreateResult{}, fmt.Errorf("%w: lifetime exceeds maximum of %s", ErrInvalidLifetime, s.limits.MaxLifetime)
	}
	if s.limits.UploadWindow <= 0 {
		return CreateResult{}, errors.New("shares: upload window must be positive")
	}

	share, err := sessions.NewShare(now, now.Add(s.limits.UploadWindow))
	if err != nil {
		return CreateResult{}, err
	}
	share.RequestedLifetime = lifetime
	if input.RequireApproval != nil {
		share.RequireApproval = *input.RequireApproval
	}

	issued, err := capabilities.Issue(
		share.ID,
		capabilities.KindManagement,
		managementPermissions,
		now,
		now.Add(s.limits.UploadWindow+s.limits.MaxLifetime),
		nil,
	)
	if err != nil {
		return CreateResult{}, err
	}

	err = s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		if err := tx.Shares().Create(ctx, share); err != nil {
			return err
		}
		return tx.Capabilities().Create(ctx, issued.Capability)
	})
	if err != nil {
		return CreateResult{}, err
	}

	return CreateResult{
		Share:                    share,
		ManagementToken:          issued.Token,
		ManagementTokenExpiresAt: issued.Capability.ExpiresAt,
		RecoveryHash:             managementRecoveryHash(share.ID, issued.Token, issued.Capability.ExpiresAt),
	}, nil
}

// Get returns a share by id.
func (s *Service) Get(ctx context.Context, id string) (sessions.Share, error) {
	return s.repo.Shares().GetByID(ctx, id)
}

// Authenticate resolves a management bearer token into its share and
// capability. Unknown, expired, revoked, or non-management tokens all return
// ErrUnauthenticated so callers cannot distinguish failure reasons.
func (s *Service) Authenticate(ctx context.Context, token string) (sessions.Share, capabilities.Capability, error) {
	if token == "" {
		return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
	}

	capability, err := s.repo.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(token))
	if err != nil {
		if errors.Is(err, capabilities.ErrNotFound) {
			return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
		}
		return sessions.Share{}, capabilities.Capability{}, err
	}
	if capability.Kind != capabilities.KindManagement || !capability.Active(s.now().UTC()) {
		return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
	}

	share, err := s.repo.Shares().GetByID(ctx, capability.ShareID)
	if err != nil {
		if errors.Is(err, sessions.ErrNotFound) {
			return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
		}
		return sessions.Share{}, capabilities.Capability{}, err
	}
	return share, capability, nil
}

// AuthenticateRecipient resolves a recipient bearer token into its share and
// capability. Only recipient capabilities are accepted here, so a management
// token can never be used to read content through recipient routes.
func (s *Service) AuthenticateRecipient(ctx context.Context, token string) (sessions.Share, capabilities.Capability, error) {
	if token == "" {
		return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
	}

	capability, err := s.repo.Capabilities().GetByTokenHash(ctx, capabilities.HashToken(token))
	if err != nil {
		if errors.Is(err, capabilities.ErrNotFound) {
			return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
		}
		return sessions.Share{}, capabilities.Capability{}, err
	}
	if capability.Kind != capabilities.KindRecipient || !capability.Active(s.now().UTC()) {
		return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
	}

	share, err := s.repo.Shares().GetByID(ctx, capability.ShareID)
	if err != nil {
		if errors.Is(err, sessions.ErrNotFound) {
			return sessions.Share{}, capabilities.Capability{}, ErrUnauthenticated
		}
		return sessions.Share{}, capabilities.Capability{}, err
	}
	return share, capability, nil
}

// ValidateCapabilityHash revalidates a capability during a long-lived
// signaling connection without retaining its bearer token.
func (s *Service) ValidateCapabilityHash(ctx context.Context, capabilityID, shareID string, tokenHash [32]byte, kind capabilities.Kind, permission capabilities.Permission) error {
	capability, err := s.repo.Capabilities().GetByTokenHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, capabilities.ErrNotFound) {
			return ErrUnauthenticated
		}
		return err
	}
	now := s.now().UTC()
	if capability.ID != capabilityID || capability.ShareID != shareID ||
		capability.Kind != kind || !capability.Has(permission) || !capability.Active(now) {
		return ErrUnauthenticated
	}

	share, err := s.repo.Shares().GetByID(ctx, shareID)
	if err != nil {
		if errors.Is(err, sessions.ErrNotFound) {
			return ErrContentUnavailable
		}
		return err
	}
	if share.Status != sessions.StatusActive || share.ExpiresAt == nil || !now.Before(*share.ExpiresAt) {
		return ErrContentUnavailable
	}
	return nil
}

// Close ends an active share by creator action.
func (s *Service) Close(ctx context.Context, id string) (sessions.Share, error) {
	return s.mutate(ctx, id, func(share *sessions.Share, now time.Time) error {
		return share.Close(now)
	})
}

// RecoveryBundle contains the integrity metadata needed to build a management
// recovery file on demand.
type RecoveryBundle struct {
	ShareID                  string
	ManagementTokenExpiresAt time.Time
	RecoveryHash             string
}

// IssueRecovery generates recovery file metadata on demand for an active or
// pending share and marks the share as having a recovery file so detaching the
// creator session preserves its configured lifetime.
func (s *Service) IssueRecovery(ctx context.Context, id, token string, expiresAt time.Time) (RecoveryBundle, error) {
	share, err := s.repo.Shares().GetByID(ctx, id)
	if err != nil {
		return RecoveryBundle{}, err
	}
	if share.Status.Terminal() {
		return RecoveryBundle{}, ErrContentUnavailable
	}

	s.mu.Lock()
	s.recoveryIssued[id] = struct{}{}
	delete(s.detachedCaps, id)
	s.mu.Unlock()

	return RecoveryBundle{
		ShareID:                  id,
		ManagementTokenExpiresAt: expiresAt.UTC(),
		RecoveryHash:             managementRecoveryHash(id, token, expiresAt),
	}, nil
}

// Detach records that the creator ended their local session while leaving the
// link active. If no recovery file was generated for this share, an active
// share's expiry is capped to IdleDetachLifetime (20 minutes) unless a
// recipient actively uses it.
func (s *Service) Detach(ctx context.Context, id string, hasRecovery bool) (sessions.Share, error) {
	s.mu.Lock()
	_, issued := s.recoveryIssued[id]
	if hasRecovery {
		s.recoveryIssued[id] = struct{}{}
		delete(s.detachedCaps, id)
		issued = true
	}
	s.mu.Unlock()

	if issued {
		return s.repo.Shares().GetByID(ctx, id)
	}

	share, err := s.repo.Shares().GetByID(ctx, id)
	if err != nil {
		return sessions.Share{}, err
	}
	if share.Status != sessions.StatusActive || share.ExpiresAt == nil {
		return share, nil
	}

	originalExpires := *share.ExpiresAt
	s.mu.Lock()
	if _, exists := s.detachedCaps[id]; !exists {
		s.detachedCaps[id] = originalExpires
	}
	s.mu.Unlock()

	target := s.now().UTC().Add(IdleDetachLifetime)
	if !target.Before(originalExpires) {
		return share, nil
	}

	return s.mutate(ctx, id, func(sh *sessions.Share, now time.Time) error {
		return sh.ShortenExpiry(now, now.Add(IdleDetachLifetime))
	})
}

// TouchActivity extends a detached no-recovery share's 20-minute idle window
// when a recipient actively accesses it, bounded by its original configured
// expiry.
func (s *Service) TouchActivity(ctx context.Context, id string) {
	s.mu.Lock()
	originalCap, ok := s.detachedCaps[id]
	s.mu.Unlock()
	if !ok {
		return
	}

	now := s.now().UTC()
	target := now.Add(IdleDetachLifetime)
	if target.After(originalCap) {
		target = originalCap
	}

	_, _ = s.mutate(ctx, id, func(sh *sessions.Share, current time.Time) error {
		if sh.Status != sessions.StatusActive || sh.ExpiresAt == nil {
			return sessions.ErrInvalidTransition
		}
		if !target.After(sh.ExpiresAt.Add(time.Minute)) {
			return sessions.ErrInvalidTransition
		}
		return sh.Extend(current, target)
	})
}

// Revoke ends an active share immediately.
func (s *Service) Revoke(ctx context.Context, id string) (sessions.Share, error) {
	return s.mutate(ctx, id, func(share *sessions.Share, now time.Time) error {
		return share.Revoke(now)
	})
}

// Extend moves an active share's expiry later by additional time, bounded by
// the share's hard maximum lifetime.
func (s *Service) Extend(ctx context.Context, id string, additional time.Duration) (sessions.Share, error) {
	if additional <= 0 {
		return sessions.Share{}, fmt.Errorf("%w: extension must be positive", ErrInvalidExtension)
	}

	return s.mutate(ctx, id, func(share *sessions.Share, now time.Time) error {
		if share.ExpiresAt == nil {
			return fmt.Errorf("%w: share has no expiry", sessions.ErrInvalidShare)
		}
		return share.Extend(now, share.ExpiresAt.Add(additional))
	})
}

// UpdateInput describes mutable share metadata. Only fields that are set are
// changed. Lifetime applies before activation; active shares use Extend instead.
// PIN may be set or cleared at any non-terminal point, and is hashed by the
// service so a plaintext PIN is never persisted or logged.
type UpdateInput struct {
	Lifetime *time.Duration
	// PIN sets or clears PIN protection. An empty string removes it.
	PIN *string
}

// Update changes share metadata. The maximum lifetime limit and PIN hashing are
// enforced by the service, not the HTTP layer.
func (s *Service) Update(ctx context.Context, id string, input UpdateInput) (sessions.Share, error) {
	if input.Lifetime == nil && input.PIN == nil {
		return sessions.Share{}, fmt.Errorf("%w: no supported fields were provided", ErrInvalidLifetime)
	}

	var lifetime time.Duration
	if input.Lifetime != nil {
		lifetime = *input.Lifetime
		if lifetime <= 0 {
			return sessions.Share{}, fmt.Errorf("%w: lifetime must be positive", ErrInvalidLifetime)
		}
		if lifetime > s.limits.MaxLifetime {
			return sessions.Share{}, fmt.Errorf("%w: lifetime exceeds maximum of %s", ErrInvalidLifetime, s.limits.MaxLifetime)
		}
	}

	var pinHash *string
	if input.PIN != nil {
		hash := ""
		if *input.PIN != "" {
			hashed, err := access.HashPIN(*input.PIN, s.limits.PINParams)
			if err != nil {
				return sessions.Share{}, fmt.Errorf("%w: %v", ErrInvalidPIN, err)
			}
			hash = hashed
		}
		pinHash = &hash
	}

	return s.mutate(ctx, id, func(share *sessions.Share, now time.Time) error {
		if input.Lifetime != nil {
			if err := share.UpdateLifetime(now, lifetime); err != nil {
				return err
			}
		}
		if pinHash != nil {
			if err := share.SetPIN(now, *pinHash); err != nil {
				return err
			}
		}
		return nil
	})
}

// ListItems returns a share's items to an authorized management caller. Content
// is only enumerable while the share is accessible, so terminal or expired
// shares cannot leak retained metadata.
func (s *Service) ListItems(ctx context.Context, id string) ([]sessions.Item, error) {
	share, err := s.repo.Shares().GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if !share.Accessible(s.now().UTC()) {
		return nil, ErrContentUnavailable
	}
	items, err := s.repo.Items().ListByShare(ctx, id)
	if err != nil {
		return nil, err
	}
	visible := make([]sessions.Item, 0, len(items))
	for _, item := range items {
		if item.Delivery != sessions.DeliveryDirect {
			visible = append(visible, item)
		}
	}
	return visible, nil
}

// DeleteItem removes one item from an accessible share and deletes its stored
// object before removing the metadata that identifies that object.
func (s *Service) DeleteItem(ctx context.Context, shareID, itemID string) error {
	return s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		share, err := tx.Shares().LockByID(ctx, shareID)
		if err != nil {
			return err
		}
		if !share.Accessible(s.now().UTC()) {
			return ErrContentUnavailable
		}

		item, err := tx.Items().GetByID(ctx, itemID)
		if err != nil {
			return err
		}
		if item.ShareID != shareID {
			return sessions.ErrItemNotFound
		}
		if item.StorageKey != "" {
			if s.objectStorage == nil {
				return errors.New("shares: object storage is required to delete this item")
			}
			items, err := tx.Items().ListByShare(ctx, shareID)
			if err != nil {
				return err
			}
			shared := false
			for _, other := range items {
				if other.ID != item.ID && other.StorageKey == item.StorageKey {
					shared = true
					break
				}
			}
			if !shared {
				if err := s.objectStorage.Delete(ctx, item.StorageKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
					return fmt.Errorf("shares: delete item object: %w", err)
				}
			}
		}
		if err := tx.Items().DeleteByID(ctx, itemID); err != nil {
			return err
		}
		return tx.Uploads().DeleteByItemID(ctx, itemID)
	})
}

// Delete permanently removes a share's content. Access is denied immediately by
// moving the share to DELETED before any storage work. Object deletion runs
// before metadata deletion so a failed cleanup can be retried while the storage
// keys are still recorded. The metadata transaction then removes every row that
// belongs to the share: download leases, uploads, items, approval requests,
// access codes, and capabilities. Only the DELETED share row remains, which
// keeps the terminal state observable; deleting again is therefore a no-op at
// the service level, while any token minted for the share stops authenticating.
func (s *Service) Delete(ctx context.Context, id string) (sessions.Share, error) {
	share, err := s.repo.Shares().GetByID(ctx, id)
	if err != nil {
		return sessions.Share{}, err
	}

	now := s.now().UTC()
	if share.Status != sessions.StatusDeleted {
		expectedVersion := share.Version
		if err := share.Delete(now); err != nil {
			return sessions.Share{}, err
		}
		if err := s.repo.Shares().Update(ctx, share, expectedVersion); err != nil {
			return sessions.Share{}, err
		}
	}

	if err := s.purgeContent(ctx, id); err != nil {
		return sessions.Share{}, err
	}
	return share, nil
}

func (s *Service) purgeContent(ctx context.Context, shareID string) error {
	items, err := s.repo.Items().ListByShare(ctx, shareID)
	if err != nil {
		return err
	}
	uploadSessions, err := s.repo.Uploads().ListByShare(ctx, shareID)
	if err != nil {
		return err
	}

	if s.objectStorage != nil {
		deleted := make(map[string]struct{}, len(items))
		for _, item := range items {
			if item.StorageKey == "" {
				continue
			}
			if _, ok := deleted[item.StorageKey]; ok {
				continue
			}
			if err := s.objectStorage.Delete(ctx, item.StorageKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
				return fmt.Errorf("shares: delete item object: %w", err)
			}
			deleted[item.StorageKey] = struct{}{}
		}

		for _, upload := range uploadSessions {
			switch upload.Status {
			case uploads.StatusInProgress, uploads.StatusAborted:
				if err := s.objectStorage.AbortUpload(ctx, storage.UploadHandle{ID: upload.ID, Key: upload.StorageKey}); err != nil && !errors.Is(err, storage.ErrUploadNotFound) {
					return fmt.Errorf("shares: abort upload storage: %w", err)
				}
			case uploads.StatusCompleted:
				if _, ok := deleted[upload.StorageKey]; ok {
					continue
				}
				if err := s.objectStorage.Delete(ctx, upload.StorageKey); err != nil && !errors.Is(err, storage.ErrNotFound) {
					return fmt.Errorf("shares: delete upload object: %w", err)
				}
			}
		}
	}

	return s.repo.WithinTx(ctx, func(tx dbpkg.Repository) error {
		// Content first, then the access artifacts that reference it.
		if err := tx.Downloads().DeleteByShare(ctx, shareID); err != nil {
			return err
		}
		if err := tx.Uploads().DeleteByShare(ctx, shareID); err != nil {
			return err
		}
		if err := tx.Items().DeleteByShare(ctx, shareID); err != nil {
			return err
		}
		// Requests reference their code, so they are removed first.
		if err := tx.Access().DeleteRequestsByShare(ctx, shareID); err != nil {
			return err
		}
		if err := tx.Access().DeleteCodesByShare(ctx, shareID); err != nil {
			return err
		}
		return tx.Capabilities().DeleteByShare(ctx, shareID)
	})
}

func (s *Service) mutate(ctx context.Context, id string, apply func(*sessions.Share, time.Time) error) (sessions.Share, error) {
	share, err := s.repo.Shares().GetByID(ctx, id)
	if err != nil {
		return sessions.Share{}, err
	}

	now := s.now().UTC()
	expectedVersion := share.Version
	if err := apply(&share, now); err != nil {
		return sessions.Share{}, err
	}
	if err := s.repo.Shares().Update(ctx, share, expectedVersion); err != nil {
		return sessions.Share{}, err
	}
	return share, nil
}
