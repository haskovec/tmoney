package db

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// The tests of the final schema need a database that has every migration.
// Create runs all of them, which takes most of a second, and the package has
// dozens of such tests. So newMigratedDB copies one database that Create made
// once for the test binary. The tests of Create, Open, Migrate and of one
// migration step still make their own file.
//
// The package cannot use internal/dbtest for this: dbtest imports db.
//
// Parallel tests: the tests that set a package hook (reopened,
// reopenWaitTimeout, healReconnectTimeout, createWaiting), change the
// environment or the working folder, check how long a call took, look for
// a goroutine in the stacks of all goroutines, or stress the pool for a
// fixed time do not call t.Parallel. Go runs each parallel test only after
// all of those finished, so a parallel test never sees a changed hook and
// never slows such a test down.
var (
	migratedOnce sync.Once
	migratedDir  string
	migratedPath string
	migratedErr  error
)

// buildMigratedTemplate creates the database that newMigratedDB copies.
func buildMigratedTemplate() {
	dir, err := os.MkdirTemp("", "tmoney-db-test-template-*")
	if err != nil {
		migratedErr = err
		return
	}
	migratedDir = dir
	path := filepath.Join(dir, "template.tdb")
	database, err := Create(context.Background(), path)
	if err != nil {
		migratedErr = err
		return
	}
	if err := database.Close(); err != nil {
		migratedErr = err
		return
	}
	migratedPath = path
}

// removeMigratedTemplate deletes the template, if a test made it. TestMain
// calls it after the tests.
func removeMigratedTemplate() {
	if migratedDir != "" {
		_ = os.RemoveAll(migratedDir)
	}
}

// newMigratedDB returns an open database with every migration, in a file of
// its own, closed at the end of the test.
func newMigratedDB(t *testing.T) *DB {
	t.Helper()
	migratedOnce.Do(buildMigratedTemplate)
	if migratedErr != nil {
		t.Fatalf("build the migrated template: %v", migratedErr)
	}
	data, err := os.ReadFile(migratedPath)
	if err != nil {
		t.Fatalf("read the migrated template: %v", err)
	}
	path := filepath.Join(t.TempDir(), "test.tdb")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatalf("write the test database: %v", err)
	}
	database, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("Open() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}
