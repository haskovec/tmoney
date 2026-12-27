package db

import (
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/quick"
	"time"
)

// SetMetadata and Reindex write to the file, so they obey the single-writer
// rule of WithTx: they wait for a transaction in flight, and a transaction
// waits for them.

// TestWritesOutsideWithTxWaitForTheWriter: SetMetadata, Reindex and Migrate
// wait while a transaction is open, and then succeed.
func TestWritesOutsideWithTxWaitForTheWriter(t *testing.T) {
	for name, write := range map[string]func(*DB) error{
		"SetMetadata": func(db *DB) error { return db.SetMetadata(t.Context(), "fictional_key", "present") },
		"Reindex":     func(db *DB) error { _, err := db.Reindex(t.Context()); return err },
		"Migrate":     func(db *DB) error { return db.Migrate(t.Context()) },
	} {
		t.Run(name, func(t *testing.T) {
			database := newMigratedDB(t)
			done := make(chan error, 1)
			if err := database.WithTx(t.Context(), func(tx Queryer) error {
				go func() { done <- write(database) }()
				select {
				case err := <-done:
					return fmt.Errorf("%s ended (%v) while a transaction was open", name, err) //nolint:errorlint // err can be nil
				case <-time.After(300 * time.Millisecond):
				}
				if err := database.Conn().PingContext(t.Context()); err != nil {
					return fmt.Errorf("%s closed the pool (%w) while a transaction was open", name, err)
				}
				_, err := tx.ExecContext(t.Context(), `INSERT INTO _metadata (key, value) VALUES ('in_tx', 'present')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatalf("%s after the transaction = %v", name, err)
			}
			if _, err := database.GetMetadata(t.Context(), "in_tx"); err != nil {
				t.Errorf("the transaction lost its row: %v", err)
			}
		})
	}
}

// TestReindexKeepsWritersOutUntilItReconnected: an UPDATE must not run on the
// connection that built the indexes, so Reindex holds the writer lock until
// the new pool is open.
func TestReindexKeepsWritersOutUntilItReconnected(t *testing.T) {
	database := newMigratedDB(t)
	opens := 0
	reopened = func(string) {
		opens++
		if database.txMu.TryLock() {
			database.txMu.Unlock()
			t.Error("a write can run before the reconnect of Reindex ended")
		}
	}
	t.Cleanup(func() { reopened = nil })
	if _, err := database.Reindex(t.Context()); err != nil {
		t.Fatalf("Reindex() error = %v", err)
	}
	if opens != 1 {
		t.Errorf("Reindex opened the file %d times, want 1", opens)
	}
}

// TestWritesRefuseAReplacedFile: after a restore, a write on the old handle
// gives ErrFileReplaced, as WithTx does.
func TestWritesRefuseAReplacedFile(t *testing.T) {
	database, _, saved := replaceFixture(t)
	if err := database.ReplaceFile(func(p string) error { copyFileTo(t, saved, p); return nil }); err != nil {
		t.Fatalf("ReplaceFile() error = %v", err)
	}
	if err := database.SetMetadata(t.Context(), "late", "present"); !errors.Is(err, ErrFileReplaced) {
		t.Errorf("SetMetadata() = %v, want ErrFileReplaced", err)
	}
	if _, err := database.Reindex(t.Context()); !errors.Is(err, ErrFileReplaced) {
		t.Errorf("Reindex() = %v, want ErrFileReplaced", err)
	}
	if err := database.Migrate(t.Context()); !errors.Is(err, ErrFileReplaced) {
		t.Errorf("Migrate() = %v, want ErrFileReplaced", err)
	}
}

// TestSetMetadataConcurrentProperty: for any values, concurrent SetMetadata
// calls on one key, new or not, all succeed, and one of the values stays.
// Outside a transaction, two calls could both see no row and both insert it.
func TestSetMetadataConcurrentProperty(t *testing.T) {
	database := newMigratedDB(t)
	run := 0
	property := func(values [6]uint16, exists bool) bool {
		run++
		key := fmt.Sprintf("fictional_%d", run)
		if exists {
			if err := database.SetMetadata(t.Context(), key, "first"); err != nil {
				t.Errorf("SetMetadata(%q) = %v", key, err)
				return false
			}
		}
		want := map[string]bool{}
		start := make(chan struct{})
		errs := make([]error, len(values))
		var wg sync.WaitGroup
		for i, v := range values {
			value := fmt.Sprint(v)
			want[value] = true
			wg.Go(func() {
				<-start
				errs[i] = database.SetMetadata(t.Context(), key, value)
			})
		}
		close(start)
		wg.Wait()
		if err := errors.Join(errs...); err != nil {
			t.Errorf("concurrent SetMetadata = %v", err)
			return false
		}
		got, err := database.GetMetadata(t.Context(), key)
		return err == nil && want[got]
	}
	if err := quick.Check(property, &quick.Config{MaxCount: 40}); err != nil {
		t.Error(err)
	}
}

// TestRebuildThatFailsKeepsEveryIndex: Reindex rebuilds in one transaction, so
// an index that cannot be made again is not lost, nor are the others.
func TestRebuildThatFailsKeepsEveryIndex(t *testing.T) {
	database := newMigratedDB(t)
	before, err := listIndexes(t.Context(), database.Conn())
	if err != nil || len(before) < 2 {
		t.Fatalf("listIndexes() = %d indexes, %v; want 2 or more", len(before), err)
	}
	broken := slices.Clone(before)
	last := &broken[len(broken)-1]
	last.sql = "CREATE INDEX " + last.name + " ON fictional_table(id)"

	err = database.WithTx(t.Context(), func(tx Queryer) error { return rebuildIndexes(t.Context(), tx, broken) })
	var dbErr *DatabaseError
	if !errors.As(err, &dbErr) || dbErr.Op != "create index "+last.name {
		t.Fatalf("rebuildIndexes() = %v, want the failed CREATE INDEX", err)
	}
	after, err := listIndexes(t.Context(), database.Conn())
	if err != nil || !slices.Equal(after, before) {
		t.Errorf("indexes after the failure = %v, %v; want %v", after, err, before)
	}
}

// TestFinishOpenClosesTheHandleWhenTheReconnectFails: Open and Create drop the
// handle after a failed reconnect. The reconnect here fails before it closes the
// old pool, which must not keep the file open.
func TestFinishOpenClosesTheHandleWhenTheReconnectFails(t *testing.T) {
	shortReopenWait(t)
	database, path := newGateDB(t, 1)
	pool := database.live()
	holdGateElsewhere(t, path)
	if err := database.finishOpen(); !errors.Is(err, ErrGateBusy) {
		t.Fatalf("finishOpen() = %v, want ErrGateBusy", err)
	}
	if err := pool.PingContext(t.Context()); err == nil {
		t.Error("the pool is still open after the failed reconnect")
	}
	if !database.ClosedForGood() {
		t.Error("the handle can open the file again")
	}
}
