// Package postgresdb implements Clyp Cloud persistence on PostgreSQL using
// pgx. Generated queries live alongside this file; the repository adapters map
// between domain types and the generated row types.
package postgresdb

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/pressly/goose/v3"

	postgresmigrations "clyp.app/backend/db/migrations/postgres"
	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/sessions"
)

// Store owns a PostgreSQL connection pool and the generated query set.
type Store struct {
	pool    *pgxpool.Pool
	tx      pgx.Tx
	queries *Queries
}

var _ sessions.Repository = (*Store)(nil)
var _ dbpkg.Store = (*Store)(nil)

// Open connects to PostgreSQL and applies embedded migrations.
func Open(ctx context.Context, databaseURL string) (*Store, error) {
	if strings.TrimSpace(databaseURL) == "" {
		return nil, errors.New("postgresdb: database URL is required")
	}

	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("postgresdb: parse database URL: %w", err)
	}

	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("postgresdb: create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("postgresdb: ping database: %w", err)
	}
	if err := migrate(ctx, databaseURL); err != nil {
		pool.Close()
		return nil, err
	}

	return &Store{
		pool:    pool,
		queries: New(pool),
	}, nil
}

// Ping verifies the pool can still reach PostgreSQL, so readiness fails as soon
// as the database is gone instead of surfacing on the next request.
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

// Close releases the connection pool.
func (s *Store) Close() error {
	if s.tx != nil {
		return errors.New("postgresdb: cannot close a transaction-bound store")
	}
	s.pool.Close()
	return nil
}

// Shares returns the share repository.
func (s *Store) Shares() sessions.ShareRepository {
	return shareRepository{store: s}
}

// Items returns the item repository.
func (s *Store) Items() sessions.ItemRepository {
	return itemRepository{store: s}
}

// WithinTx runs fn with repositories bound to a single PostgreSQL transaction.
func (s *Store) WithinTx(ctx context.Context, fn func(dbpkg.Repository) error) error {
	if s.tx != nil {
		return errors.New("postgresdb: nested transactions are not supported")
	}

	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		return fmt.Errorf("postgresdb: begin transaction: %w", err)
	}

	txStore := &Store{
		pool:    s.pool,
		tx:      tx,
		queries: New(tx),
	}
	if err := fn(txStore); err != nil {
		_ = tx.Rollback(ctx)
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("postgresdb: commit transaction: %w", err)
	}
	return nil
}

func migrate(ctx context.Context, databaseURL string) error {
	// goose needs a database/sql handle; pgx's stdlib driver provides one while
	// the runtime queries use the native pgx pool.
	sqlDB, err := sql.Open("pgx", databaseURL)
	if err != nil {
		return fmt.Errorf("postgresdb: open migration handle: %w", err)
	}
	defer sqlDB.Close()

	goose.SetBaseFS(postgresmigrations.FS)
	goose.SetVerbose(false)
	if err := goose.SetDialect("postgres"); err != nil {
		return fmt.Errorf("postgresdb: set migration dialect: %w", err)
	}
	if err := goose.UpContext(ctx, sqlDB, "."); err != nil {
		return fmt.Errorf("postgresdb: apply migrations: %w", err)
	}
	return nil
}

// RedactDatabaseURL removes credentials before a URL is logged or reported.
func RedactDatabaseURL(databaseURL string) string {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "<invalid database URL>"
	}
	if parsed.User != nil {
		parsed.User = url.UserPassword(parsed.User.Username(), "redacted")
	}
	return parsed.String()
}

func timestamp(value time.Time) pgtype.Timestamptz {
	return pgtype.Timestamptz{Time: value.UTC(), Valid: true}
}

func nullTimestamp(value *time.Time) pgtype.Timestamptz {
	if value == nil {
		return pgtype.Timestamptz{}
	}
	return timestamp(*value)
}

func timeFromTimestamp(value pgtype.Timestamptz) time.Time {
	if !value.Valid {
		return time.Time{}
	}
	return value.Time.UTC()
}

func timePtrFromTimestamp(value pgtype.Timestamptz) *time.Time {
	if !value.Valid {
		return nil
	}
	t := value.Time.UTC()
	return &t
}
