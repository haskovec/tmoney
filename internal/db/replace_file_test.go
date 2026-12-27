package db

import (
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// replaceFixture makes a database file with the probe "before", and a copy of
// it, taken before the probe "after" goes into the file: the backup that a
// restore puts back. It returns the open handle, its path and the copy.
func replaceFixture(t *testing.T) (*DB, string, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "fictional.tdb")
	database, err := Create(t.Context(), path)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	insertProbe(t, database, "before")
	saved := filepath.Join(dir, "fictional-copy.tdb")
	if err := database.WithFileClosed(func(p string) error { copyFileTo(t, p, saved); return nil }); err != nil {
		t.Fatal(err)
	}
	insertProbe(t, database, "after")
	return database, path, saved
}

// TestReplaceFileClosesTheHandleForGood: after a replace, the handle does not
// open the new file: a write on it fails, and a new handle shows the new
// file. A write on the old handle would put the rows before into the new
// file.
func TestReplaceFileClosesTheHandleForGood(t *testing.T) {
	database, path, saved := replaceFixture(t)

	if err := database.ReplaceFile(func(p string) error { copyFileTo(t, saved, p); return nil }); err != nil {
		t.Fatalf("ReplaceFile() error = %v", err)
	}
	if !database.ClosedForGood() {
		t.Error("the handle is not closed for good after its file was replaced")
	}
	err := database.WithTx(t.Context(), func(tx Queryer) error {
		_, err := tx.ExecContext(t.Context(), `INSERT INTO _metadata (key, value) VALUES ('late', 'present')`)
		return err
	})
	if !errors.Is(err, ErrFileReplaced) || !database.Replaced() {
		t.Errorf("WithTx() after the replace = %v, want ErrFileReplaced", err)
	}
	if _, err := database.Conn().ExecContext(t.Context(), `INSERT INTO _metadata (key, value) VALUES ('direct', 'present')`); err == nil {
		t.Error("a write outside WithTx on the replaced handle succeeded")
	}
	if err := database.WithFileClosed(func(string) error { return nil }); !errors.Is(err, ErrClosedForGood) {
		t.Errorf("WithFileClosed() after the replace = %v, want ErrClosedForGood", err)
	}

	fresh, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("Open() of the new file = %v", err)
	}
	defer fresh.Close()
	for key, want := range map[string]bool{"before": true, "after": false, "late": false, "direct": false} {
		_, err := fresh.GetMetadata(t.Context(), key)
		if got := err == nil; got != want {
			t.Errorf("the new file has %q = %v, want %v", key, got, want)
		}
	}
}

// TestReplaceFileRefusesTheWriteThatWaited: a write that waits for txMu while
// the file is replaced belongs to the rows before. It gets ErrFileReplaced
// and does not reach the new file.
func TestReplaceFileRefusesTheWriteThatWaited(t *testing.T) {
	database, path, saved := replaceFixture(t)

	inFn, proceed := make(chan struct{}), make(chan struct{})
	replaced := make(chan error, 1)
	go func() {
		replaced <- database.ReplaceFile(func(p string) error {
			close(inFn)
			<-proceed
			copyFileTo(t, saved, p)
			return nil
		})
	}()
	<-inFn
	wrote := make(chan error, 1)
	go func() {
		wrote <- database.WithTx(t.Context(), func(tx Queryer) error {
			_, err := tx.ExecContext(t.Context(), `INSERT INTO _metadata (key, value) VALUES ('waited', 'present')`)
			return err
		})
	}()
	time.Sleep(50 * time.Millisecond) // the write waits for txMu
	close(proceed)
	if err := <-replaced; err != nil {
		t.Fatalf("ReplaceFile() error = %v", err)
	}
	if err := <-wrote; !errors.Is(err, ErrFileReplaced) {
		t.Errorf("the write that waited = %v, want ErrFileReplaced", err)
	}

	fresh, err := Open(t.Context(), path)
	if err != nil {
		t.Fatalf("Open() of the new file = %v", err)
	}
	defer fresh.Close()
	if _, err := fresh.GetMetadata(t.Context(), "waited"); err == nil {
		t.Error("the write that waited for the replace is in the new file")
	}
}

// TestReplaceFileThatFailsReopens: fn did not replace the file, so the same
// handle reopens on the file as it was, as after WithFileClosed.
func TestReplaceFileThatFailsReopens(t *testing.T) {
	database, _, _ := replaceFixture(t)
	sentinel := errors.New("fictional refusal")

	if err := database.ReplaceFile(func(string) error { return sentinel }); !errors.Is(err, sentinel) {
		t.Fatalf("ReplaceFile() = %v, want %v", err, sentinel)
	}
	if database.ClosedForGood() || database.Replaced() {
		t.Error("a replace that failed closed the handle for good")
	}
	insertProbe(t, database, "after_failure")
	if _, err := database.GetMetadata(t.Context(), "after"); err != nil {
		t.Errorf("the handle lost the rows of its file after a failed replace: %v", err)
	}
}
