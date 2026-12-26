package backup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
)

// writeAged writes a file that was last written age ago.
func writeAged(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.WriteFile(path, []byte("fictional file"), 0o600); err != nil {
		t.Fatal(err)
	}
	at := time.Now().Add(-age)
	if err := os.Chtimes(path, at, at); err != nil {
		t.Fatal(err)
	}
}

// TestALaterPassDeletesTheLogThatStayed: retention deletes an old backup, but
// not its raw log. A later pass deletes the log, also when there are not more
// than MaxAutoBackups backups any more. While the delete fails, each pass
// reports it.
func TestALaterPassDeletesTheLogThatStayed(t *testing.T) {
	for _, suffix := range db.WALSuffixes {
		t.Run(suffix, func(t *testing.T) {
			dir := t.TempDir()
			dbPath := createTestDB(t, dir)
			at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
			var paths []string
			for i := range MaxAutoBackups + 1 {
				path := dbPath + AutoBackupInfix + at.Add(time.Duration(i)*time.Hour).Format(TimestampFormat)
				writeAged(t, path, 2*stalePartialAge)
				paths = append(paths, path)
			}
			log := paths[0] + suffix
			writeAged(t, log, 2*stalePartialAge)
			stuck := map[string]error{filepath.Base(log): os.ErrPermission}
			failRemove(t, stuck)

			for pass := range 2 {
				if err := enforceRetention(dbPath); !errors.Is(err, os.ErrPermission) {
					t.Errorf("pass %d: enforceRetention() = %v, want the error of the log", pass, err)
				}
				if exists(paths[0]) || !exists(log) {
					t.Fatalf("pass %d: backup there = %v, log there = %v; want only the log", pass, exists(paths[0]), exists(log))
				}
			}

			clear(stuck)
			if err := enforceRetention(dbPath); err != nil {
				t.Errorf("enforceRetention() = %v", err)
			}
			if exists(log) {
				t.Error("the log of the deleted backup is still there")
			}
		})
	}
}

// TestTheSweepKeepsEveryOtherLog: only an old log of an auto-backup of this
// database that is gone is an orphan.
func TestTheSweepKeepsEveryOtherLog(t *testing.T) {
	const (
		old   = 2 * stalePartialAge
		stamp = "2026-01-01T09-00-00"
		kept  = "test.tdb.backup.2026-01-04T09-00-00"
	)
	dir := t.TempDir()
	dbPath := createTestDB(t, dir)
	files := map[string]struct {
		age  time.Duration
		gone bool
	}{
		"test.tdb.backup." + stamp + ".wal":            {old, true},                  // an orphan
		"test.tdb.backup." + stamp + ".wal.checkpoint": {old, true},                  // an orphan
		"test.tdb.backup." + stamp + ".wal.recovery":   {stalePartialAge / 2, false}, // too young
		"test.tdb.backup.2026-01-02T09-00-00":          {old, false},                 // a backup
		"test.tdb.backup.2026-01-02T09-00-00.wal":      {old, false},                 // its log
		kept + ".wal": {old, false}, // the log of a kept path
		"test.tdb.manual-backup." + stamp + ".wal": {old, false}, // the log of a manual backup
		"test.tdb.wal":                          {old, false}, // the log of the database
		"other.tdb.backup." + stamp + ".wal":    {old, false}, // another database's log
		"test.tdb.backup." + stamp + ".wal-old": {old, false}, // not a log
		"test.tdb.backup.notes.wal":             {old, false}, // not a backup name
	}
	for name, f := range files {
		writeAged(t, filepath.Join(dir, name), f.age)
	}

	if err := enforceRetention(dbPath, filepath.Join(dir, kept)); err != nil {
		t.Fatalf("enforceRetention() = %v", err)
	}

	for name, f := range files {
		if gone := !exists(filepath.Join(dir, name)); gone != f.gone {
			t.Errorf("%s: deleted = %v, want %v", name, gone, f.gone)
		}
	}
}

// TestTheSweepKeepsALogWhenItCannotCheckTheBackup: a failed check does not
// mean that the backup is gone, and a backup without its log misses rows.
func TestTheSweepKeepsALogWhenItCannotCheckTheBackup(t *testing.T) {
	dir := t.TempDir()
	dbPath := createTestDB(t, dir)
	log := dbPath + AutoBackupInfix + "2026-01-01T09-00-00.wal"
	writeAged(t, log, 2*stalePartialAge)
	saved := lstat
	lstat = func(path string) (os.FileInfo, error) {
		return nil, &os.PathError{Op: "lstat", Path: path, Err: os.ErrPermission}
	}
	t.Cleanup(func() { lstat = saved })

	if err := enforceRetention(dbPath); err != nil {
		t.Errorf("enforceRetention() = %v", err)
	}
	if !exists(log) {
		t.Error("the sweep deleted a log whose backup it could not check")
	}
}
