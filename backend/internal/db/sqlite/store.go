// Package sqlitedb implements Clyp Local persistence on SQLite.
package sqlitedb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	sqlitemigrations "clyp.app/backend/db/migrations/sqlite"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/sessions"
)

// Store owns a SQLite connection and the generated query set.
type Store struct {
	db      *sql.DB
	tx      *sql.Tx
	queries *Queries
}

var _ sessions.Repository = (*Store)(nil)
var _ dbpkg.Store = (*Store)(nil)

// Open opens (and creates if needed) a SQLite database and applies migrations.
//
// SQLite remains a single-writer database. The connection pool is limited to one
// connection so local writers serialize predictably instead of failing with
// lock contention. This is a deployment choice, not a claim that SQLite has
// PostgreSQL's concurrency model.
func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, fmt.Errorf("sqlitedb: database path is required")
	}

	if !strings.HasPrefix(path, "file:") && path != ":memory:" {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return nil, fmt.Errorf("sqlitedb: create database directory: %w", err)
		}
	}

	dsn := path
	separator := "?"
	if strings.Contains(dsn, "?") {
		separator = "&"
	}
	// synchronous=NORMAL is safe with WAL: a power loss can drop the last
	// transactions but cannot corrupt the file, and it removes an fsync per
	// commit. The cache and memory map keep hot pages out of the read path.
	dsn += separator + "_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" +
		"&_pragma=synchronous(NORMAL)&_pragma=cache_size(-16000)&_pragma=mmap_size(268435456)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("sqlitedb: open database: %w", err)
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("sqlitedb: ping database: %w", err)
	}
	if err := migrate(db); err != nil {
		_ = db.Close()
		return nil, err
	}

	return &Store{
		db:      db,
		queries: New(db),
	}, nil
}

// Close closes the underlying database.
func (s *Store) Close() error {
	if s.tx != nil {
		return errors.New("sqlitedb: cannot close a transaction-bound store")
	}
	return s.db.Close()
}

// Shares returns the share repository.
func (s *Store) Shares() sessions.ShareRepository {
	return shareRepository{store: s}
}

// Items returns the item repository.
func (s *Store) Items() sessions.ItemRepository {
	return itemRepository{store: s}
}

// WithinTx runs fn with repositories bound to one SQLite transaction.
func (s *Store) WithinTx(ctx context.Context, fn func(dbpkg.Repository) error) error {
	if s.tx != nil {
		return errors.New("sqlitedb: nested transactions are not supported")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("sqlitedb: begin transaction: %w", err)
	}

	txStore := &Store{
		db:      s.db,
		tx:      tx,
		queries: New(tx),
	}
	if err := fn(txStore); err != nil {
		_ = tx.Rollback()
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("sqlitedb: commit transaction: %w", err)
	}
	return nil
}

func migrate(db *sql.DB) error {
	goose.SetBaseFS(sqlitemigrations.FS)
	goose.SetVerbose(false)
	if err := goose.SetDialect("sqlite3"); err != nil {
		return fmt.Errorf("sqlitedb: set migration dialect: %w", err)
	}
	if err := goose.Up(db, "."); err != nil {
		return fmt.Errorf("sqlitedb: apply migrations: %w", err)
	}
	return nil
}

// Ping verifies SQLite still answers, so readiness can fail when the database
// file is gone or the volume is unavailable.
func (s *Store) Ping(ctx context.Context) error {
	return s.db.PingContext(ctx)
}
