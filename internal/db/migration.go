package db

import (
	"context"
	"embed"
	"fmt"
	"path"
	"sort"
	"strconv"
	"strings"
)

//go:embed migrations/*.sql
var migrationsFS embed.FS

// CurrentSchemaVersion is the latest schema version supported by this app.
const CurrentSchemaVersion = 49

// Migrate runs all pending migrations on the database.
// It reads the current schema_version and applies any migrations with a higher version.
// It holds the writer lock (txMu), so do not call it inside WithTx. A cancel of
// ctx does not stop migrations that have started.
func (db *DB) Migrate(ctx context.Context) error {
	db.txMu.Lock()
	defer db.txMu.Unlock()

	// As in WithTx: a restore replaced the file while this call waited.
	if db.replaced.Load() {
		return ErrFileReplaced
	}

	if err := ctx.Err(); err != nil {
		return err
	}
	ctx = context.WithoutCancel(ctx)

	currentVersion, err := db.SchemaVersion(ctx)
	if err != nil {
		return err
	}

	if currentVersion > CurrentSchemaVersion {
		return &VersionMismatchError{
			FileVersion: currentVersion,
			AppVersion:  CurrentSchemaVersion,
		}
	}

	// The constant and the embedded files must agree, or Open would report a
	// version the schema does not have (or run a migration the constant does not
	// admit). This runs BEFORE the up-to-date early return so every Open and
	// Create fails closed on a mismatch, not only the ones that have work to do.
	// TestCurrentSchemaVersion catches the same thing in CI.
	migrations, err := loadMigrations()
	if err != nil {
		return err
	}
	if n := len(migrations); n == 0 || migrations[n-1].Version != CurrentSchemaVersion {
		highest := 0
		if n > 0 {
			highest = migrations[n-1].Version
		}
		return &DatabaseError{
			Op:  "verify migrations",
			Err: fmt.Errorf("CurrentSchemaVersion is %d but the highest embedded migration is %d", CurrentSchemaVersion, highest),
		}
	}

	if currentVersion == CurrentSchemaVersion {
		return nil // Already up to date
	}

	for _, m := range migrations {
		if m.Version <= currentVersion {
			continue
		}

		if err := db.runMigration(ctx, m); err != nil {
			return fmt.Errorf("migration %03d failed: %w", m.Version, err)
		}
	}

	return nil
}

// Migration represents a single database migration.
type Migration struct {
	Version int
	Name    string
	SQL     string
}

// loadMigrations reads all migration files from the embedded filesystem.
func loadMigrations() ([]Migration, error) {
	entries, err := migrationsFS.ReadDir("migrations")
	if err != nil {
		return nil, &DatabaseError{Op: "read migrations dir", Err: err}
	}

	var migrations []Migration

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}

		name := entry.Name()
		if !strings.HasSuffix(name, ".sql") {
			continue
		}

		version, migrationName, err := parseMigrationFilename(name)
		if err != nil {
			continue // Skip files that don't match pattern
		}

		content, err := migrationsFS.ReadFile(path.Join("migrations", name))
		if err != nil {
			return nil, &DatabaseError{Op: "read migration file", Err: err}
		}

		migrations = append(migrations, Migration{
			Version: version,
			Name:    migrationName,
			SQL:     string(content),
		})
	}

	// Sort by version
	sort.Slice(migrations, func(i, j int) bool {
		return migrations[i].Version < migrations[j].Version
	})

	return migrations, nil
}

// parseMigrationFilename extracts version and name from a migration filename.
// Expected format: NNN_name.sql (e.g., 001_initial.sql)
func parseMigrationFilename(filename string) (int, string, error) {
	// Remove .sql extension
	base := strings.TrimSuffix(filename, ".sql")

	// Split on first underscore
	parts := strings.SplitN(base, "_", 2)
	if len(parts) != 2 {
		return 0, "", fmt.Errorf("invalid migration filename format: %s", filename)
	}

	version, err := strconv.Atoi(parts[0])
	if err != nil {
		return 0, "", fmt.Errorf("invalid version number in filename: %s", filename)
	}

	return version, parts[1], nil
}

// runMigration executes a single migration within a transaction.
func (db *DB) runMigration(ctx context.Context, m Migration) error {
	tx, err := db.live().BeginTx(ctx, nil)
	if err != nil {
		return &DatabaseError{Op: "begin migration transaction", Err: err}
	}
	defer tx.Rollback()

	// Execute migration SQL
	_, err = tx.ExecContext(ctx, m.SQL)
	if err != nil {
		return &DatabaseError{Op: fmt.Sprintf("execute migration %s", m.Name), Err: err}
	}

	// Update schema version
	_, err = tx.ExecContext(ctx, `UPDATE _metadata SET value = ? WHERE key = 'schema_version'`, strconv.Itoa(m.Version))
	if err != nil {
		return &DatabaseError{Op: "update schema_version", Err: err}
	}

	if err := tx.Commit(); err != nil {
		return &DatabaseError{Op: "commit migration", Err: err}
	}

	return nil
}

// NeedsMigration checks if the database needs migration.
func (db *DB) NeedsMigration(ctx context.Context) (bool, error) {
	currentVersion, err := db.SchemaVersion(ctx)
	if err != nil {
		return false, err
	}

	if currentVersion > CurrentSchemaVersion {
		return false, &VersionMismatchError{
			FileVersion: currentVersion,
			AppVersion:  CurrentSchemaVersion,
		}
	}

	return currentVersion < CurrentSchemaVersion, nil
}
