// Package pglock coordinates work across API instances with PostgreSQL
// session advisory locks.
package pglock

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"clyp.app/backend/internal/storage"
)

// Locker holds one pooled connection for the life of a lock. A lock only
// serializes callers that use the same key; a hash collision between two keys
// only makes them wait for each other.
type Locker struct {
	pool *pgxpool.Pool
}

var _ storage.KeyLocker = (*Locker)(nil)

// New connects to PostgreSQL for advisory locking.
func New(ctx context.Context, databaseURL string) (*Locker, error) {
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("pglock: parse PostgreSQL URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("pglock: create pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("pglock: ping PostgreSQL: %w", err)
	}
	return &Locker{pool: pool}, nil
}

// Close releases the pool.
func (l *Locker) Close() {
	l.pool.Close()
}

// Lock blocks until the advisory lock for key is held. The returned function
// releases it. If the lock connection is broken, the connection is closed so
// PostgreSQL releases the lock with the session.
func (l *Locker) Lock(ctx context.Context, key string) (func(), error) {
	conn, err := l.pool.Acquire(ctx)
	if err != nil {
		return nil, fmt.Errorf("pglock: acquire connection: %w", err)
	}
	if _, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, key); err != nil {
		conn.Release()
		return nil, fmt.Errorf("pglock: acquire lock: %w", err)
	}
	return func() {
		releaseCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := conn.Exec(releaseCtx, `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
			// Closing the connection ends the session and drops the lock.
			_ = conn.Conn().Close(releaseCtx)
		}
		conn.Release()
	}, nil
}
