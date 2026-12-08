package postgresdb

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/db/repositorytest"
)

// TestConformance runs the shared repository suite against PostgreSQL.
//
// The suite requires CLYP_TEST_DATABASE_URL and is skipped when unset so the
// default `go test ./...` path stays dependency-free. Each subtest gets a
// dedicated schema so tests can run in parallel against a shared database.
func TestConformance(t *testing.T) {
	databaseURL := strings.TrimSpace(os.Getenv("CLYP_TEST_DATABASE_URL"))
	if databaseURL == "" {
		t.Skip("CLYP_TEST_DATABASE_URL is not set")
	}

	repositorytest.Run(t, func(t *testing.T) dbpkg.Store {
		t.Helper()

		schema := fmt.Sprintf("clyp_test_%d", time.Now().UnixNano())
		admin, err := pgxpool.New(context.Background(), databaseURL)
		if err != nil {
			t.Fatalf("admin pool error = %v", err)
		}
		if _, err := admin.Exec(context.Background(), "CREATE SCHEMA "+schema); err != nil {
			admin.Close()
			t.Fatalf("create schema error = %v", err)
		}
		t.Cleanup(func() {
			_, _ = admin.Exec(context.Background(), "DROP SCHEMA "+schema+" CASCADE")
			admin.Close()
		})

		scopedURL, err := withSearchPath(databaseURL, schema)
		if err != nil {
			t.Fatalf("withSearchPath() error = %v", err)
		}

		store, err := Open(context.Background(), scopedURL)
		if err != nil {
			t.Fatalf("Open() error = %v", err)
		}
		t.Cleanup(func() {
			if err := store.Close(); err != nil {
				t.Errorf("Close() error = %v", err)
			}
		})
		return store
	})
}

func TestRedactDatabaseURL(t *testing.T) {
	got := RedactDatabaseURL("postgres://user:secret@example.com:5432/clyp?sslmode=require")
	if strings.Contains(got, "secret") {
		t.Errorf("RedactDatabaseURL() leaked password: %s", got)
	}
	if !strings.Contains(got, "user") {
		t.Errorf("RedactDatabaseURL() dropped username: %s", got)
	}
}

func withSearchPath(databaseURL, schema string) (string, error) {
	parsed, err := url.Parse(databaseURL)
	if err != nil {
		return "", err
	}
	query := parsed.Query()
	query.Set("search_path", schema)
	parsed.RawQuery = query.Encode()
	return parsed.String(), nil
}
