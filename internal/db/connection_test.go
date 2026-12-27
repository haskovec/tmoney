package db

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"testing"

	_ "github.com/duckdb/duckdb-go/v2"
)

func TestCreate(t *testing.T) {
	t.Parallel()
	t.Run("creates new database file", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		// Verify file was created
		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Error("database file was not created")
		}

		// Verify path is stored
		if db.Path() != path {
			t.Errorf("Path() = %v, want %v", db.Path(), path)
		}

		// Verify connection is valid
		if db.Conn() == nil {
			t.Error("Conn() returned nil")
		}
	})

	t.Run("adds .tdb extension if missing", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test")
		expectedPath := path + FileExtension

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		if db.Path() != expectedPath {
			t.Errorf("Path() = %v, want %v", db.Path(), expectedPath)
		}
	})

	t.Run("creates parent directories", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "subdir", "nested", "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		if _, err := os.Stat(path); os.IsNotExist(err) {
			t.Error("database file was not created in nested directory")
		}
	})

	t.Run("returns error if file already exists", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		// Create the file first
		db1, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		db1.Close()

		// Try to create again
		_, err = Create(t.Context(), path)
		if err == nil {
			t.Fatal("Create() expected error for existing file")
		}

		if _, ok := errors.AsType[*FileExistsError](err); !ok {
			t.Errorf("expected FileExistsError, got %T: %v", err, err)
		}
	})

	t.Run("initializes metadata table", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		// Check app_identifier
		identifier, err := db.GetMetadata(t.Context(), "app_identifier")
		if err != nil {
			t.Fatalf("GetMetadata(app_identifier) error = %v", err)
		}
		if identifier != AppIdentifier {
			t.Errorf("app_identifier = %v, want %v", identifier, AppIdentifier)
		}

		// Check schema_version
		version, err := db.SchemaVersion(t.Context())
		if err != nil {
			t.Fatalf("SchemaVersion() error = %v", err)
		}
		if version != CurrentSchemaVersion {
			t.Errorf("SchemaVersion() = %v, want %v", version, CurrentSchemaVersion)
		}

		// Check default_currency
		currency, err := db.GetMetadata(t.Context(), "default_currency")
		if err != nil {
			t.Fatalf("GetMetadata(default_currency) error = %v", err)
		}
		if currency != "USD" {
			t.Errorf("default_currency = %v, want USD", currency)
		}
	})
}

func TestOpen(t *testing.T) {
	t.Parallel()
	t.Run("opens existing database", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		// Create a valid database first
		db1, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		db1.Close()

		// Open it
		db2, err := Open(t.Context(), path)
		if err != nil {
			t.Fatalf("Open() error = %v", err)
		}
		defer db2.Close()

		// Verify connection works
		version, err := db2.SchemaVersion(t.Context())
		if err != nil {
			t.Fatalf("SchemaVersion() error = %v", err)
		}
		if version != CurrentSchemaVersion {
			t.Errorf("SchemaVersion() = %v, want %v", version, CurrentSchemaVersion)
		}
	})

	t.Run("returns error for non-existent file", func(t *testing.T) {
		_, err := Open(t.Context(), "/nonexistent/path/test.tdb")
		if err == nil {
			t.Fatal("Open() expected error for non-existent file")
		}

		if _, ok := errors.AsType[*FileNotFoundError](err); !ok {
			t.Errorf("expected FileNotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("returns error for non-tmoney database", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		// Create a raw DuckDB file without TMoney metadata
		rawDB, err := createRawDuckDB(path)
		if err != nil {
			t.Fatalf("failed to create raw DuckDB: %v", err)
		}
		rawDB.Close()

		// Try to open as TMoney file
		_, err = Open(t.Context(), path)
		if err == nil {
			t.Fatal("Open() expected error for non-TMoney file")
		}

		if _, ok := errors.AsType[*InvalidFileError](err); !ok {
			t.Errorf("expected InvalidFileError, got %T: %v", err, err)
		}
	})

	t.Run("returns error for wrong app_identifier", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		// Create a database with wrong identifier
		rawDB, err := createRawDuckDB(path)
		if err != nil {
			t.Fatalf("failed to create raw DuckDB: %v", err)
		}
		_, err = rawDB.Conn().ExecContext(t.Context(), `
			CREATE TABLE _metadata (key TEXT PRIMARY KEY, value TEXT NOT NULL);
			INSERT INTO _metadata VALUES ('app_identifier', 'not_tmoney');
		`)
		if err != nil {
			t.Fatalf("failed to insert wrong metadata: %v", err)
		}
		rawDB.Close()

		// Try to open
		_, err = Open(t.Context(), path)
		if err == nil {
			t.Fatal("Open() expected error for wrong app_identifier")
		}

		if _, ok := errors.AsType[*InvalidFileError](err); !ok {
			t.Errorf("expected InvalidFileError, got %T: %v", err, err)
		}
	})
}

func TestClose(t *testing.T) {
	t.Parallel()
	t.Run("closes connection", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		err = db.Close()
		if err != nil {
			t.Errorf("Close() error = %v", err)
		}

		// The closed pool stays published so a late caller gets an error, not
		// a nil-pointer panic.
		conn := db.Conn()
		if conn == nil {
			t.Fatal("Conn() should stay non-nil after Close()")
		}
		var probe int
		if err := conn.QueryRowContext(t.Context(), `SELECT 1`).Scan(&probe); err == nil {
			t.Error("a query on a closed DB should fail")
		}
	})

	t.Run("close is idempotent", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}

		// Close multiple times should not error
		if err := db.Close(); err != nil {
			t.Errorf("first Close() error = %v", err)
		}
		if err := db.Close(); err != nil {
			t.Errorf("second Close() error = %v", err)
		}
	})
}

func TestMetadata(t *testing.T) {
	t.Parallel()
	t.Run("GetMetadata returns stored value", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		value, err := db.GetMetadata(t.Context(), "default_currency")
		if err != nil {
			t.Fatalf("GetMetadata() error = %v", err)
		}
		if value != "USD" {
			t.Errorf("GetMetadata() = %v, want USD", value)
		}
	})

	t.Run("GetMetadata returns error for missing key", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		_, err = db.GetMetadata(t.Context(), "nonexistent_key")
		if err == nil {
			t.Fatal("GetMetadata() expected error for missing key")
		}

		if _, ok := errors.AsType[*MetadataNotFoundError](err); !ok {
			t.Errorf("expected MetadataNotFoundError, got %T: %v", err, err)
		}
	})

	t.Run("SetMetadata updates existing value", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		err = db.SetMetadata(t.Context(), "default_currency", "EUR")
		if err != nil {
			t.Fatalf("SetMetadata() error = %v", err)
		}

		value, err := db.GetMetadata(t.Context(), "default_currency")
		if err != nil {
			t.Fatalf("GetMetadata() error = %v", err)
		}
		if value != "EUR" {
			t.Errorf("GetMetadata() = %v, want EUR", value)
		}
	})

	t.Run("SetMetadata creates new value", func(t *testing.T) {
		tempDir := t.TempDir()
		path := filepath.Join(tempDir, "test.tdb")

		db, err := Create(t.Context(), path)
		if err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		defer db.Close()

		err = db.SetMetadata(t.Context(), "custom_key", "custom_value")
		if err != nil {
			t.Fatalf("SetMetadata() error = %v", err)
		}

		value, err := db.GetMetadata(t.Context(), "custom_key")
		if err != nil {
			t.Fatalf("GetMetadata() error = %v", err)
		}
		if value != "custom_value" {
			t.Errorf("GetMetadata() = %v, want custom_value", value)
		}
	})
}

func TestDefaultDirectory(t *testing.T) {
	t.Parallel()
	t.Run("returns path with TMoney directory", func(t *testing.T) {
		dir := DefaultDirectory()

		// Should end with Documents/TMoney
		if filepath.Base(dir) != "TMoney" {
			t.Errorf("DefaultDirectory() = %v, want directory named TMoney", dir)
		}
		if filepath.Base(filepath.Dir(dir)) != "Documents" {
			t.Errorf("DefaultDirectory() = %v, want parent named Documents", dir)
		}
	})
}

// createRawDuckDB creates a plain DuckDB file without TMoney metadata
func createRawDuckDB(path string) (*DB, error) {
	conn, err := sql.Open("duckdb", path)
	if err != nil {
		return nil, err
	}

	if err := conn.PingContext(context.Background()); err != nil {
		conn.Close()
		return nil, err
	}

	return &DB{conn: conn, path: path}, nil
}

// TestMigration023_DropsBlockingPositionAndLotIndexes pins migration 023: the
// secondary indexes on investment_positions and investment_lots are dropped,
// because DuckDB's index delete (used internally for UPDATE and for the
// position upsert's DELETE+INSERT) trips a "Failed to delete all rows from
// index" fatal error when those ART indexes drift out of sync — which
// invalidated the database on open once per-security healing began running on
// corporate-action files.
func TestMigration023_DropsBlockingPositionAndLotIndexes(t *testing.T) {
	t.Parallel()
	tempDir := t.TempDir()
	dbPath := filepath.Join(tempDir, "test.tdb")

	db, err := Create(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	defer db.Close()

	version, err := db.SchemaVersion(t.Context())
	if err != nil {
		t.Fatalf("SchemaVersion() error = %v", err)
	}
	if version < 23 {
		t.Fatalf("schema version = %d, want >= 23 so migration 023 has run", version)
	}

	dropped := []string{
		"idx_positions_account",
		"idx_positions_security",
		"idx_lots_account",
		"idx_lots_security",
		"idx_lots_closed",
	}
	for _, name := range dropped {
		var count int
		if err := db.conn.QueryRowContext(t.Context(),
			`SELECT COUNT(*) FROM duckdb_indexes() WHERE index_name = ?`, name,
		).Scan(&count); err != nil {
			t.Fatalf("querying duckdb_indexes() for %s: %v", name, err)
		}
		if count != 0 {
			t.Errorf("index %q should have been dropped by migration 023, but still exists", name)
		}
	}
}
