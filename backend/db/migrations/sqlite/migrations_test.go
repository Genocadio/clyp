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

func TestDeliveryReservationMigrationPreservesLegacyLeases(t *testing.T) {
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
	if err := goose.UpTo(db, ".", 8); err != nil {
		t.Fatalf("UpTo(8) error = %v", err)
	}

	_, err = db.Exec(`
		INSERT INTO shares (
			id, status, version, created_at, updated_at, upload_deadline,
			activated_at, expires_at, max_expires_at
		) VALUES ('shr_migrate', 'ACTIVE', 1, 1, 1, 2, 1, 100000, 100000)
	`)
	if err != nil {
		t.Fatalf("insert legacy share: %v", err)
	}
	_, err = db.Exec(`
		INSERT INTO items (
			id, share_id, kind, name, content_type, size, storage_key, created_at
		) VALUES ('itm_migrate', 'shr_migrate', 'file', 'file.bin',
			'application/octet-stream', 1, 'objects/file.bin', 2)
	`)
	if err != nil {
		t.Fatalf("insert legacy item: %v", err)
	}
	_, err = db.Exec(`
		INSERT INTO download_leases (
			id, share_id, item_id, capability_id, status, created_at, expires_at
		) VALUES ('dll_migrate', 'shr_migrate', 'itm_migrate', 'cap_migrate',
			'ACTIVE', 2, 500)
	`)
	if err != nil {
		t.Fatalf("insert legacy lease: %v", err)
	}

	if err := goose.Up(db, "."); err != nil {
		t.Fatalf("Up() after legacy lease insert: %v", err)
	}
	var shareID, itemID, transferID, route, capabilityID, status string
	if err := db.QueryRow(`
		SELECT share_id, item_id, COALESCE(transfer_id, ''), route,
			capability_id, status
		FROM delivery_reservations
		WHERE id = 'dll_migrate'
	`).Scan(&shareID, &itemID, &transferID, &route, &capabilityID, &status); err != nil {
		t.Fatalf("read migrated reservation: %v", err)
	}
	if shareID != "shr_migrate" || itemID != "itm_migrate" || transferID != "" ||
		route != "server" || capabilityID != "cap_migrate" || status != "ACTIVE" {
		t.Fatalf("migrated reservation = %q/%q/%q/%q/%q/%q", shareID, itemID, transferID, route, capabilityID, status)
	}
	var oldTableCount int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'download_leases'`).Scan(&oldTableCount); err != nil {
		t.Fatalf("check old table: %v", err)
	}
	if oldTableCount != 0 {
		t.Fatalf("download_leases table count = %d, want 0", oldTableCount)
	}
}
