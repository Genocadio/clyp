package sqlitemigrations_test

import (
	"database/sql"
	"path/filepath"
	"testing"

	"github.com/pressly/goose/v3"
	_ "modernc.org/sqlite"

	sqlitemigrations "clyp.app/backend/db/migrations/sqlite"
)

func TestMigrationsApplyIdempotently(t *testing.T) {
	db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "clyp.db")+"?_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatalf("sql.Open() error = %v", err)
	}
	defer db.Close()

	goose.SetBaseFS(sqlitemigrations.FS)
	goose.SetVerbose(false)
	if err := goose.SetDialect("sqlite3"); err != nil {
		t.Fatalf("SetDialect() error = %v", err)
	}
	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("first Up() error = %v", err)
	}
	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("second Up() error = %v", err)
	}

	var count int
	if err := db.QueryRow(`
		SELECT COUNT(*)
		FROM sqlite_master
		WHERE type = 'table' AND name IN ('shares', 'items')
	`).Scan(&count); err != nil {
		t.Fatalf("query tables error = %v", err)
	}
	if count != 2 {
		t.Errorf("table count = %d, want 2", count)
	}
}
