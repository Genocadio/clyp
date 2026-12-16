package abuse_test

import (
	"context"
	"os"
	"testing"
	"time"

	"clyp.app/backend/internal/abuse"
	postgresdb "clyp.app/backend/internal/db/postgres"
)

func TestPostgresLimiterSharesBudgetsAcrossInstances(t *testing.T) {
	databaseURL := os.Getenv("CLYP_TEST_DATABASE_URL")
	if databaseURL == "" {
		t.Skip("CLYP_TEST_DATABASE_URL is not set")
	}
	ctx := context.Background()
	store, err := postgresdb.Open(ctx, databaseURL)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	defer func() { _ = store.Close() }()

	now := time.Date(2026, 12, 16, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	first, err := abuse.NewPostgresLimiter(ctx, databaseURL, clock)
	if err != nil {
		t.Fatalf("NewPostgresLimiter(first) error = %v", err)
	}
	defer first.Close()
	second, err := abuse.NewPostgresLimiter(ctx, databaseURL, clock)
	if err != nil {
		t.Fatalf("NewPostgresLimiter(second) error = %v", err)
	}
	defer second.Close()

	policy := abuse.Policy{Limit: 2, Window: time.Minute}
	key := "postgres-limiter-test:" + t.Name() + ":" + time.Now().Format("150405.000000000")
	for attempt := 1; attempt <= 2; attempt++ {
		if wait, ok := first.Allow(key, policy); !ok {
			t.Fatalf("first.Allow() attempt %d blocked for %s", attempt, wait)
		}
	}
	wait, ok := second.Allow(key, policy)
	if ok {
		t.Fatal("second.Allow() passed after the shared budget was spent")
	}
	if wait <= 0 || wait > time.Minute {
		t.Errorf("second.Allow() wait = %s, want a value in (0, 1m]", wait)
	}

	// PIN-style failure delays are shared too.
	delay := abuse.Delay{After: 0, Base: time.Second, Max: 4 * time.Second}
	first.Fail(key+":pin", delay)
	if wait, blocked := second.Blocked(key + ":pin"); !blocked || wait != time.Second {
		t.Errorf("second.Blocked() = (%s, %v), want (1s, true)", wait, blocked)
	}
	second.Reset(key + ":pin")
	if wait, blocked := first.Blocked(key + ":pin"); blocked {
		t.Errorf("first.Blocked() after reset = %s, want false", wait)
	}

	now = now.Add(2 * time.Minute)
	if wait, ok := second.Allow(key, policy); !ok {
		t.Errorf("second.Allow() after window blocked for %s", wait)
	}
}
