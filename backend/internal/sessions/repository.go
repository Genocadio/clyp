package sessions

import (
	"context"
	"time"
)

// ShareRepository persists share aggregates. Implementations must compare
// expectedVersion and return ErrConflict when the stored version differs.
type ShareRepository interface {
	Create(ctx context.Context, share Share) error
	GetByID(ctx context.Context, id string) (Share, error)
	// LockByID loads a share and, where supported, locks it until the enclosing
	// transaction ends. SQLite serializes writers at the database level instead.
	LockByID(ctx context.Context, id string) (Share, error)
	Update(ctx context.Context, share Share, expectedVersion int64) error
	ListExpired(ctx context.Context, now time.Time, limit int) ([]Share, error)
	ListPendingPastDeadline(ctx context.Context, now time.Time, limit int) ([]Share, error)
	// ListDeletionPending returns expired or deleted shares that still hold rows
	// from an incomplete purge, so the cleanup worker can retry the deletion.
	ListDeletionPending(ctx context.Context, limit int) ([]Share, error)
}

// ItemRepository persists items belonging to shares.
type ItemRepository interface {
	Create(ctx context.Context, item Item) error
	GetByID(ctx context.Context, id string) (Item, error)
	GetByTransferID(ctx context.Context, transferID string) (Item, error)
	FindServerFileByHash(ctx context.Context, shareID, sha256 string, size int64) (Item, error)
	ListByShare(ctx context.Context, shareID string) ([]Item, error)
	DeleteByID(ctx context.Context, id string) error
	DeleteByShare(ctx context.Context, shareID string) error
}

// Repository groups the persistence interfaces used by the sharing domain.
type Repository interface {
	Shares() ShareRepository
	Items() ItemRepository
}
