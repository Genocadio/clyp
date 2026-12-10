package sqlitedb

import (
	"path/filepath"
	"testing"

	dbpkg "clyp.app/backend/internal/db"
	"clyp.app/backend/internal/db/repositorytest"
)

func TestConformance(t *testing.T) {
	repositorytest.Run(t, func(t *testing.T) dbpkg.Store {
		t.Helper()

		store, err := Open(filepath.Join(t.TempDir(), "clyp.db"))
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
