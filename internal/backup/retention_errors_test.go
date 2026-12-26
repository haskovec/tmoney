package backup

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/quick"
	"time"
)

// failRemove makes, for one test, the retention pass fail to delete the files
// that stuck names (by base name).
func failRemove(t *testing.T, stuck map[string]error) {
	t.Helper()
	saved := removeFile
	removeFile = func(path string) error {
		if err := stuck[filepath.Base(path)]; err != nil {
			return &os.PathError{Op: "remove", Path: path, Err: err}
		}
		return os.Remove(path)
	}
	t.Cleanup(func() { removeFile = saved })
}

// exists reports whether there is a file at path.
func exists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

// TestRetentionGoesOnAfterAFailedDelete_Property: whichever of the old backups
// cannot be deleted, retention deletes all the others with their raw logs,
// keeps the newest MaxAutoBackups, keeps the log of a backup that stays, and
// names each backup that stays in its error.
func TestRetentionGoesOnAfterAFailedDelete_Property(t *testing.T) {
	const extra = 6
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	prop := func(mask uint8) bool {
		dir := t.TempDir()
		dbPath := createTestDB(t, dir)
		stuck := map[string]error{}
		var paths []string
		for i := range extra + MaxAutoBackups { // oldest first
			path := dbPath + AutoBackupInfix + at.Add(time.Duration(i)*time.Hour).Format(TimestampFormat)
			for _, p := range []string{path, path + ".wal"} {
				if err := os.WriteFile(p, []byte("fictional backup"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if i < extra && mask&(1<<i) != 0 {
				stuck[filepath.Base(path)] = os.ErrPermission
			}
			paths = append(paths, path)
		}
		failRemove(t, stuck)

		err := enforceRetention(dbPath)

		ok := errors.Is(err, os.ErrPermission) == (len(stuck) > 0)
		for i, path := range paths {
			isStuck := stuck[filepath.Base(path)] != nil
			want := i >= extra || isStuck
			if exists(path) != want || exists(path+".wal") != want {
				t.Logf("mask %06b: backup %d: file there = %v, log there = %v, want %v", mask, i, exists(path), exists(path+".wal"), want)
				ok = false
			}
			if named := err != nil && strings.Contains(err.Error(), path+":"); named != isStuck {
				t.Logf("mask %06b: backup %d: named in the error = %v, want %v (%v)", mask, i, named, isStuck, err)
				ok = false
			}
		}
		return ok
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 60}); err != nil {
		t.Error(err)
	}
}

// TestRetentionWithAFileThatIsGone: another process can delete an old backup
// between the listing and the delete. That is not an error, and the raw log of
// the backup still goes. A log that cannot be deleted is an error, and the
// other backups still go.
func TestRetentionWithAFileThatIsGone(t *testing.T) {
	dir := t.TempDir()
	dbPath := createTestDB(t, dir)
	var paths []string
	for i := range MaxAutoBackups + 2 {
		path := fmt.Sprintf("%s%s2026-01-%02dT09-00-00", dbPath, AutoBackupInfix, i+1)
		for _, p := range []string{path, path + ".wal"} {
			if err := os.WriteFile(p, []byte("fictional backup"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		paths = append(paths, path)
	}
	stuck := map[string]error{filepath.Base(paths[1]): os.ErrNotExist}
	failRemove(t, stuck)
	if err := enforceRetention(dbPath); err != nil {
		t.Errorf("enforceRetention() = %v, want nil for a file that is gone", err)
	}
	if exists(paths[1] + ".wal") {
		t.Error("the log of the backup that is gone is still there")
	}

	delete(stuck, filepath.Base(paths[1]))
	stuck[filepath.Base(paths[1])+".wal"] = os.ErrPermission
	if err := os.WriteFile(paths[0], []byte("fictional backup"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := enforceRetention(dbPath); !errors.Is(err, os.ErrPermission) {
		t.Errorf("enforceRetention() = %v, want the error of the log", err)
	}
	if exists(paths[0]) || exists(paths[1]) {
		t.Error("an old backup is still there after the delete of a log failed")
	}
}

// TestAutoBackupSucceedsWhenRetentionFails: the new backup is good, so an old
// backup that cannot be deleted does not make the call fail. The next backup
// tries the old one again.
func TestAutoBackupSucceedsWhenRetentionFails(t *testing.T) {
	dir := t.TempDir()
	dbPath := createTestDB(t, dir)
	at := time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC)
	stuck := map[string]error{}
	failRemove(t, stuck)
	var paths []string
	for i := range MaxAutoBackups + 3 {
		path, err := createAutoBackupAt(dbPath, at.Add(time.Duration(i)*time.Hour))
		if err != nil || !exists(path) {
			t.Fatalf("backup %d: path %q, error %v; want a backup and no error", i, path, err)
		}
		if i == 1 {
			stuck[filepath.Base(path)] = os.ErrPermission
		}
		paths = append(paths, path)
	}
	for i, path := range paths {
		if want := i == 1 || i >= 3; exists(path) != want {
			t.Errorf("backup %d there = %v, want %v", i, !want, want)
		}
	}

	clear(stuck)
	if _, err := createAutoBackupAt(dbPath, at.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if exists(paths[1]) {
		t.Error("the next backup did not delete the old backup that stayed")
	}
}
