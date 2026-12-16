package abuse

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

// AttemptLimiter is the throttling surface shared by the access service and
// the HTTP middleware. Limiter keeps state in one process; PostgresLimiter
// keeps it in the database so several API instances share the same budgets.
type AttemptLimiter interface {
	Allow(key string, policy Policy) (time.Duration, bool)
	Blocked(key string) (time.Duration, bool)
	Fail(key string, delay Delay)
	Reset(key string)
}

var (
	_ AttemptLimiter = (*Limiter)(nil)
	_ AttemptLimiter = (*PostgresLimiter)(nil)
)

// PostgresLimiter stores attempt counters in the attempt_counters table. Every
// operation runs in one transaction and locks the key row, so concurrent
// requests on different instances see one budget. If the database is
// unavailable, calls fall back to an in-process limiter so throttling still
// works locally during a database outage.
type PostgresLimiter struct {
	pool     *pgxpool.Pool
	now      func() time.Time
	ops      atomic.Int64
	fallback *Limiter
}

// NewPostgresLimiter connects to PostgreSQL and prepares the limiter. The
// attempt_counters table is created by the backend migrations.
func NewPostgresLimiter(ctx context.Context, databaseURL string, now func() time.Time) (*PostgresLimiter, error) {
	if now == nil {
		now = time.Now
	}
	config, err := pgxpool.ParseConfig(databaseURL)
	if err != nil {
		return nil, fmt.Errorf("abuse: parse PostgreSQL limiter URL: %w", err)
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("abuse: create PostgreSQL limiter pool: %w", err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		return nil, fmt.Errorf("abuse: ping PostgreSQL limiter: %w", err)
	}
	return &PostgresLimiter{pool: pool, now: now, fallback: NewLimiter(now)}, nil
}

// Close releases the database pool.
func (l *PostgresLimiter) Close() {
	l.pool.Close()
}

// Allow consumes one attempt for key. When the attempt is refused it reports
// how long the caller must wait and consumes nothing.
func (l *PostgresLimiter) Allow(key string, policy Policy) (time.Duration, bool) {
	if !policy.Enabled() {
		return 0, true
	}
	now := l.now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	l.prune(ctx, now)

	wait, allowed, err := l.allow(ctx, key, now, policy)
	if err != nil {
		return l.fallback.Allow(key, policy)
	}
	return wait, allowed
}

func (l *PostgresLimiter) allow(ctx context.Context, key string, now time.Time, policy Policy) (time.Duration, bool, error) {
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO attempt_counters (key, window_start, retain_until) VALUES ($1, $2, $2)
		 ON CONFLICT (key) DO NOTHING`, key, now); err != nil {
		return 0, false, err
	}

	var (
		windowStart time.Time
		attempts    int
		delayUntil  pgtype.Timestamptz
		retainUntil time.Time
	)
	if err := tx.QueryRow(ctx,
		`SELECT window_start, attempts, delay_until, retain_until FROM attempt_counters WHERE key = $1 FOR UPDATE`, key,
	).Scan(&windowStart, &attempts, &delayUntil, &retainUntil); err != nil {
		return 0, false, err
	}

	if wait := delayWait(now, delayUntil); wait > 0 {
		return wait, false, tx.Commit(ctx)
	}
	if now.Sub(windowStart) >= policy.Window {
		windowStart = now
		attempts = 0
	}
	if attempts >= policy.Limit {
		wait := policy.Window - now.Sub(windowStart)
		if wait < 0 {
			wait = 0
		}
		if err := l.update(ctx, tx, key, windowStart, attempts, delayUntil, retainUntil, now.Add(policy.Window)); err != nil {
			return 0, false, err
		}
		return wait, false, tx.Commit(ctx)
	}
	attempts++
	if err := l.update(ctx, tx, key, windowStart, attempts, delayUntil, retainUntil, now.Add(policy.Window)); err != nil {
		return 0, false, err
	}
	return 0, true, tx.Commit(ctx)
}

// Blocked reports a pending progressive delay for key without consuming an
// attempt.
func (l *PostgresLimiter) Blocked(key string) (time.Duration, bool) {
	now := l.now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var delayUntil pgtype.Timestamptz
	err := l.pool.QueryRow(ctx, `SELECT delay_until FROM attempt_counters WHERE key = $1`, key).Scan(&delayUntil)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false
	}
	if err != nil {
		return l.fallback.Blocked(key)
	}
	wait := delayWait(now, delayUntil)
	return wait, wait > 0
}

// Fail records a failed attempt and applies the progressive delay for key.
func (l *PostgresLimiter) Fail(key string, delay Delay) {
	if !delay.Enabled() {
		return
	}
	now := l.now().UTC()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := l.fail(ctx, key, now, delay); err != nil {
		l.fallback.Fail(key, delay)
	}
}

func (l *PostgresLimiter) fail(ctx context.Context, key string, now time.Time, delay Delay) error {
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`INSERT INTO attempt_counters (key, window_start, retain_until) VALUES ($1, $2, $2)
		 ON CONFLICT (key) DO NOTHING`, key, now); err != nil {
		return err
	}
	var (
		windowStart time.Time
		attempts    int
		failures    int
		delayUntil  pgtype.Timestamptz
		retainUntil time.Time
	)
	if err := tx.QueryRow(ctx,
		`SELECT window_start, attempts, failures, delay_until, retain_until FROM attempt_counters WHERE key = $1 FOR UPDATE`, key,
	).Scan(&windowStart, &attempts, &failures, &delayUntil, &retainUntil); err != nil {
		return err
	}
	failures++
	retain := now.Add(failureRetention)
	if penalty := delay.duration(failures); penalty > 0 {
		delayUntil = pgtype.Timestamptz{Time: now.Add(penalty), Valid: true}
		retain = delayUntil.Time
	}
	if _, err := tx.Exec(ctx,
		`UPDATE attempt_counters SET failures = $2, delay_until = $3, retain_until = GREATEST(retain_until, $4) WHERE key = $1`,
		key, failures, delayUntil, retain); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// Reset clears the failure streak for key after a successful attempt. The
// attempt window is preserved so a success cannot refill a spent budget.
func (l *PostgresLimiter) Reset(key string) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := l.pool.Exec(ctx,
		`UPDATE attempt_counters SET failures = 0, delay_until = NULL WHERE key = $1`, key); err != nil {
		l.fallback.Reset(key)
	}
}

func (l *PostgresLimiter) update(ctx context.Context, tx pgx.Tx, key string, windowStart time.Time, attempts int, delayUntil pgtype.Timestamptz, retainUntil, deadline time.Time) error {
	if deadline.After(retainUntil) {
		retainUntil = deadline
	}
	_, err := tx.Exec(ctx,
		`UPDATE attempt_counters SET window_start = $2, attempts = $3, delay_until = $4, retain_until = $5 WHERE key = $1`,
		key, windowStart, attempts, delayUntil, retainUntil)
	return err
}

// prune drops expired counters so an unbounded key space cannot grow without
// limit. It runs occasionally rather than on every call.
func (l *PostgresLimiter) prune(ctx context.Context, now time.Time) {
	if l.ops.Add(1)%1024 != 0 {
		return
	}
	_, _ = l.pool.Exec(ctx,
		`DELETE FROM attempt_counters WHERE retain_until < $1 AND (delay_until IS NULL OR delay_until < $1)`, now)
}

func delayWait(now time.Time, delayUntil pgtype.Timestamptz) time.Duration {
	if !delayUntil.Valid || !now.Before(delayUntil.Time) {
		return 0
	}
	return delayUntil.Time.Sub(now)
}
