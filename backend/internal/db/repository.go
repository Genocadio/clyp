// Package db defines the combined repository surface shared by the SQLite and
// PostgreSQL implementations. Domain packages own their individual repository
// interfaces; this package composes them so services can run multi-repository
// work in one transaction.
package db

import (
	"context"

	"clyp.app/backend/internal/access"
	"clyp.app/backend/internal/capabilities"
	"clyp.app/backend/internal/downloads"
	"clyp.app/backend/internal/sessions"
	"clyp.app/backend/internal/uploads"
)

// Repository exposes every persistence repository used by the backend.
type Repository interface {
	Shares() sessions.ShareRepository
	Items() sessions.ItemRepository
	Capabilities() capabilities.Repository
	Uploads() uploads.Repository
	Access() access.Repository
	Downloads() downloads.Repository
	Transfers() TransferRepository
}

// Transactioner runs work inside a single database transaction. Implementations
// must pass repositories bound to that transaction to fn.
type Transactioner interface {
	WithinTx(ctx context.Context, fn func(Repository) error) error
}

// Store is the full persistence handle owned by the application.
type Store interface {
	Repository
	Transactioner
	// Ping verifies the database is reachable. Readiness probes use it.
	Ping(ctx context.Context) error
	Close() error
}
