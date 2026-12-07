package db

import (
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "github.com/duckdb/duckdb-go/v2"
)

// errSentinelOrdinary stands for any failure that does not invalidate DuckDB.
var errSentinelOrdinary = errors.New("ordinary failure")

// The storage fault behind `tmoney db reindex`, pinned down.
//
// DuckDB can leave a secondary ART index out of sync with its table on disk: the
// row is in the table but its key is missing from the index. Because DuckDB
// rewrites an UPDATE that touches an indexed column as an internal
// DELETE+INSERT, the next such UPDATE cannot find the old key to erase and
// aborts with "Failed to delete all rows from index. Only deleted 0 out of 1
// rows". That is what blocked a scheduled-transaction post, and before it a
// reconcile-finish (see migration 030).
//
// The state IS reproducible, which reindex_test.go long assumed it was not:
// write an index-backed row, then shut down without the checkpoint that folds
// the WAL into the file. The next open replays the WAL, restoring the row to the
// table but not its key to the index. A tmoney process that dies without a clean
// Close — a crash, an OOM kill, a closed terminal — leaves exactly that behind.

const (
	desyncTable = "desync_probe" // carries the secondary index that goes stale
	healTable   = "heal_probe"   // no index; used to prove the session recovered
	desyncID    = "019ddc35-aba0-7c7b-a889-1c625f77d891"
	desyncOldND = "2026-09-07" // the key that goes missing from the index
	desyncNewND = "2026-10-07"
)

// desyncedIndexFixture returns a database whose index on desyncTable(nd) is
// missing the key for the single row in that table.
//
// It skips rather than fails when the recipe stops working. The setup leans on
// PRAGMA disable_checkpoint_on_shutdown and on WAL-replay behaviour, neither of
// which DuckDB promises to keep; a version bump that changes either would
// otherwise break the build over something these tests do not own. A skip here
// means the repair below is no longer covered — treat it as work to redo, not as
// a pass.
func desyncedIndexFixture(t *testing.T) *DB {
	t.Helper()

	dbPath := filepath.Join(t.TempDir(), "desync.tdb")
	database, err := Create(dbPath)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	setup := []string{
		`CREATE TABLE ` + desyncTable + ` (id UUID PRIMARY KEY, nd DATE NOT NULL, memo TEXT)`,
		`CREATE INDEX idx_` + desyncTable + `_nd ON ` + desyncTable + `(nd)`,
		`CREATE TABLE ` + healTable + ` (id INTEGER, v TEXT)`,
	}
	for _, stmt := range setup {
		if _, err := database.Conn().Exec(stmt); err != nil {
			t.Fatalf("fixture setup %q: %v", stmt, err)
		}
	}

	// Leave the row in the WAL rather than in the file.
	if _, err := database.Conn().Exec(`PRAGMA disable_checkpoint_on_shutdown`); err != nil {
		_ = database.Close()
		t.Skipf("DuckDB no longer supports PRAGMA disable_checkpoint_on_shutdown (%v); "+
			"the desynced-index repair is NOT covered until this fixture is rebuilt", err)
	}
	if _, err := database.Conn().Exec(
		`INSERT INTO `+desyncTable+` VALUES (CAST(? AS UUID), DATE '`+desyncOldND+`', 'x')`, desyncID,
	); err != nil {
		t.Fatalf("fixture insert: %v", err)
	}
	if err := database.Close(); err != nil {
		t.Fatalf("fixture close: %v", err)
	}

	// Reopening replays the WAL, which is what desyncs the index.
	database, err = Open(dbPath)
	if err != nil {
		t.Fatalf("fixture reopen: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

// advanceND runs the shape of UPDATE that scheduled.Repository.Update issues:
// it writes the indexed column, so DuckDB rewrites the row.
func advanceND(db *DB) error {
	return db.WithTx(func(tx Queryer) error {
		_, err := tx.Exec(
			`UPDATE `+desyncTable+` SET nd = DATE '`+desyncNewND+`' WHERE CAST(id AS VARCHAR) = ?`,
			desyncID,
		)
		return err
	})
}

// requireDesync skips when the fixture produced a healthy index, so the tests
// below never pass by accident on a DuckDB that stopped reproducing the fault.
func requireDesync(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Skip("this DuckDB build no longer desyncs the index on WAL replay; " +
			"the desynced-index repair is NOT covered until this fixture is rebuilt")
	}
	if !strings.Contains(err.Error(), "Failed to delete all rows from index") {
		t.Fatalf("fixture produced the wrong failure: %v", err)
	}
}

// TestDesyncedIndexAbortsAtCommitNotExec pins where the failure surfaces. The
// UPDATE itself reports success and even a correct RowsAffected; only the commit
// fails, because DuckDB defers the index erase of an already-stored row to commit
// time. That is why the user-visible text comes from WithTx's commit branch and
// reads "database error during commit transaction".
func TestDesyncedIndexAbortsAtCommitNotExec(t *testing.T) {
	database := desyncedIndexFixture(t)

	tx, err := database.Conn().Begin()
	if err != nil {
		t.Fatalf("Begin() error = %v", err)
	}
	res, execErr := tx.Exec(
		`UPDATE `+desyncTable+` SET nd = DATE '`+desyncNewND+`' WHERE CAST(id AS VARCHAR) = ?`,
		desyncID,
	)
	if execErr != nil {
		_ = tx.Rollback()
		t.Skipf("this DuckDB build rejects the UPDATE at Exec (%v); the commit-time "+
			"characterisation no longer holds and needs revisiting", execErr)
	}
	if n, _ := res.RowsAffected(); n != 1 {
		t.Errorf("RowsAffected() = %d, want 1 — the statement itself should look fine", n)
	}

	commitErr := tx.Commit()
	requireDesync(t, commitErr)
}

// TestReindexRepairsDesyncedIndex is the regression test for `tmoney db reindex`:
// the advance UPDATE fails, Reindex runs, and the identical UPDATE then commits.
// Reindex is the only repair — the bad index is written into the file and
// survives a clean close and an explicit CHECKPOINT.
func TestReindexRepairsDesyncedIndex(t *testing.T) {
	database := desyncedIndexFixture(t)

	requireDesync(t, advanceND(database))

	// Reindex needs a live handle, and the fatal above invalidated the instance.
	// WithTx's healAfterFatal already restored it — that is what makes this call
	// possible at all, and TestWithTxHealsConnectionAfterFatal covers it directly.
	n, err := database.Reindex()
	if err != nil {
		t.Fatalf("Reindex() error = %v", err)
	}
	if n == 0 {
		t.Fatal("Reindex() rebuilt 0 indexes, want at least the fixture's")
	}

	if err := advanceND(database); err != nil {
		t.Fatalf("advance UPDATE still fails after Reindex(): %v", err)
	}

	var got string
	if err := database.Conn().QueryRow(
		`SELECT CAST(nd AS VARCHAR) FROM `+desyncTable+` WHERE CAST(id AS VARCHAR) = ?`, desyncID,
	).Scan(&got); err != nil {
		t.Fatalf("reading the repaired row: %v", err)
	}
	if got != desyncNewND {
		t.Errorf("nd = %s after repair, want %s", got, desyncNewND)
	}
}

// TestWithTxHealsConnectionAfterFatal covers healAfterFatal. A DuckDB fatal
// error invalidates the whole instance, so before the heal every later statement
// in the process failed with "database has been invalidated" and the app had to
// be restarted. The next write must now succeed. It targets healTable, which
// carries no index: the desynced index is still in the file, so a write to
// desyncTable would legitimately keep failing.
func TestWithTxHealsConnectionAfterFatal(t *testing.T) {
	database := desyncedIndexFixture(t)

	requireDesync(t, advanceND(database))

	if err := database.WithTx(func(tx Queryer) error {
		_, err := tx.Exec(`INSERT INTO `+healTable+` (id, v) VALUES (?, ?)`, 1, "after-fatal")
		return err
	}); err != nil {
		t.Fatalf("WithTx() after a fatal commit error = %v, want the session to have recovered", err)
	}

	var n int
	if err := database.Conn().QueryRow(
		`SELECT COUNT(*) FROM ` + healTable + ` WHERE id = 1`,
	).Scan(&n); err != nil {
		t.Fatalf("reading after recovery: %v", err)
	}
	if n != 1 {
		t.Errorf("rows after recovery = %d, want 1", n)
	}
}

// TestHealAfterFatalIsRaceFreeWithConcurrentReaders covers the hazard the heal
// introduced: reconnect swaps db.conn, and it now does so mid-session rather than
// only at open time. Readers reach the pool through Conn() without holding txMu,
// so the field needs connMu. Run under -race, this fails if that lock is removed.
//
// A reader may legitimately see one "database is closed" or "invalidated" error
// as the swap lands, so the assertion is on the absence of a race and on reads
// working again once the heal is done — not on every read succeeding.
func TestHealAfterFatalIsRaceFreeWithConcurrentReaders(t *testing.T) {
	database := desyncedIndexFixture(t)

	stop := make(chan struct{})
	var wg sync.WaitGroup
	// Deferred, not inline after the assertion: requireDesync can Skip or Fatal,
	// and an abandoned reader goroutine would keep hammering a closed pool into
	// the next test — where the race detector would blame the wrong code.
	var stopOnce sync.Once
	shutdown := func() {
		stopOnce.Do(func() { close(stop) })
		wg.Wait()
	}
	defer shutdown()

	for range 4 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				var n int
				// Errors are expected around the swap; the point is the race
				// detector, so the result is deliberately discarded.
				_ = database.Conn().QueryRow(`SELECT COUNT(*) FROM ` + healTable).Scan(&n)
			}
		})
	}

	requireDesync(t, advanceND(database)) // trips the fatal, which heals

	shutdown()

	var n int
	if err := database.Conn().QueryRow(`SELECT COUNT(*) FROM ` + healTable).Scan(&n); err != nil {
		t.Fatalf("reads still broken after the heal settled: %v", err)
	}
}

// TestHealAfterFatalDoesNotBlockOnOpenRows is the regression test for a hang the
// heal originally caused. DuckDB will not release an invalidated instance until
// every connection to it is returned, so the reopen blocks for as long as a
// reader holds an open *sql.Rows — and the first version waited for it inline
// while holding connMu, freezing the writer AND every reader. An app that hangs
// is a worse failure than the one being repaired, so the wait is now bounded.
//
// It must return promptly with both the original cause and errHealBlocked.
func TestHealAfterFatalDoesNotBlockOnOpenRows(t *testing.T) {
	database := desyncedIndexFixture(t)

	for i := range 200 {
		if _, err := database.Conn().Exec(
			`INSERT INTO `+healTable+` (id, v) VALUES (?, ?)`, i, "row"); err != nil {
			t.Fatalf("seeding %s: %v", healTable, err)
		}
	}

	// One row read, so the connection stays checked out behind this cursor.
	rows, err := database.Conn().Query(`SELECT id, v FROM ` + healTable)
	if err != nil {
		t.Fatalf("Query() error = %v", err)
	}
	defer rows.Close()
	if !rows.Next() {
		t.Fatal("expected at least one row to hold the cursor open")
	}

	result := make(chan error, 1)
	go func() { result <- advanceND(database) }()

	select {
	case err := <-result:
		requireDesync(t, err) // the original cause must survive the join
		if !errors.Is(err, errHealBlocked) {
			t.Errorf("error = %v, want it to also report errHealBlocked", err)
		}
	case <-time.After(healReconnectTimeout + 15*time.Second):
		t.Fatal("healAfterFatal blocked on an open cursor instead of giving up")
	}

	// The reconnect goes on in the background until the cursor closes. Let it
	// finish, or it reopens the file while the test cleanup removes the folder.
	_ = rows.Close()
	waitForHeal(t, database)
}

// TestReconnectYieldsToCloseDuringBlockedOpen covers the window the bounded
// heal leaves: the background reconnect checks closed before its open, but the
// open blocks until the last cursor of the old instance closes. An intentional
// Close (quit, backup, restore) in that window must win, so the reconnect must
// not publish its new pool and clear closed underneath a file copy.
func TestReconnectYieldsToCloseDuringBlockedOpen(t *testing.T) {
	shortHealTimeout(t)
	database := desyncedIndexFixture(t)
	rows := seedAndHoldCursor(t, database)
	defer rows.Close()
	tripBlockedHeal(t, database)

	// The reconnect now waits for the cursor. Close on purpose, then free it.
	if err := database.Close(); err != nil {
		_ = rows.Close()
		waitForHeal(t, database)
		t.Fatalf("Close() error = %v", err)
	}
	_ = rows.Close()
	waitForHeal(t, database)

	if !database.isClosed() {
		t.Error("the background reconnect reopened the database after an intentional Close")
	}
}

// TestWithFileClosedWaitsForBlockedHeal covers a backup or restore that starts
// while a heal is blocked behind a reader. It must wait for the heal: then the
// heal publishes a healthy instance, Close checkpoints it, only one open of the
// file runs at a time, and nothing opens the file under fn. Before, both opens
// raced for the file when the reader let go, and DuckDB attaches only one: when
// the heal won, the session was left with no working pool.
func TestWithFileClosedWaitsForBlockedHeal(t *testing.T) {
	for _, freeCursor := range []string{"before", "while waiting", "after a short fn"} {
		t.Run("cursor freed "+freeCursor, func(t *testing.T) {
			shortHealTimeout(t)
			database := desyncedIndexFixture(t)
			rows := seedAndHoldCursor(t, database)
			defer rows.Close()
			tripBlockedHeal(t, database)

			// "after a short fn": without the wait, fn ends at once and the
			// reopen blocks behind the cursor next to the heal's open; when the
			// cursor goes, both opens race for the file.
			fnTime := 400 * time.Millisecond // the window a copy takes
			switch freeCursor {
			case "before":
				_ = rows.Close()
			case "while waiting":
				go func() { time.Sleep(100 * time.Millisecond); _ = rows.Close() }()
			case "after a short fn":
				fnTime = 0
				go func() { time.Sleep(200 * time.Millisecond); _ = rows.Close() }()
			}

			var before, after string
			done := make(chan error, 1)
			go func() {
				done <- database.WithFileClosed(func(path string) error {
					before = fileSnapshot(path)
					time.Sleep(fnTime)
					after = fileSnapshot(path)
					return nil
				})
			}()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("WithFileClosed() error = %v", err)
				}
			case <-time.After(30 * time.Second):
				t.Fatal("WithFileClosed hung")
			}
			if before != after {
				t.Errorf("the file changed under fn: before %s, after %s", before, after)
			}
			waitForHeal(t, database)
			requireHealthy(t, database)

			// A later fatal still heals.
			err := advanceND(database)
			requireDesync(t, err)
			if errors.Is(err, errHealBlocked) {
				t.Fatalf("the second heal was blocked: %v", err)
			}
			waitForHeal(t, database)
			requireHealthy(t, database)
		})
	}
}

// TestCloseAndSettle covers the backup on quit: Close, then a copy of the file.
// A reconnect that a heal left blocked must finish before the copy, or its open
// changes the file under it; CloseAndSettle waits for it, and gives up when the
// reader never lets go, so a quit cannot hang.
func TestCloseAndSettle(t *testing.T) {
	t.Run("reader lets go", func(t *testing.T) {
		shortHealTimeout(t)
		database := desyncedIndexFixture(t)
		rows := seedAndHoldCursor(t, database)
		defer rows.Close()
		tripBlockedHeal(t, database)

		go func() { time.Sleep(100 * time.Millisecond); _ = rows.Close() }()
		settled, err := database.CloseAndSettle(10 * time.Second)
		if err != nil || !settled {
			t.Fatalf("CloseAndSettle() = %v, %v; want true, nil", settled, err)
		}
		before := fileSnapshot(database.Path())
		time.Sleep(300 * time.Millisecond)
		if after := fileSnapshot(database.Path()); before != after {
			t.Errorf("the file changed after CloseAndSettle: before %s, after %s", before, after)
		}
		if !database.isClosed() {
			t.Error("the database reopened after CloseAndSettle")
		}
	})

	t.Run("reader holds on", func(t *testing.T) {
		shortHealTimeout(t)
		database := desyncedIndexFixture(t)
		rows := seedAndHoldCursor(t, database)
		defer rows.Close()
		tripBlockedHeal(t, database)

		start := time.Now()
		settled, err := database.CloseAndSettle(200 * time.Millisecond)
		if err != nil || settled {
			t.Errorf("CloseAndSettle() = %v, %v; want false, nil while the reader holds on", settled, err)
		}
		if waited := time.Since(start); waited > 5*time.Second {
			t.Errorf("CloseAndSettle waited %v, want about its 200ms limit", waited)
		}
		_ = rows.Close()
		waitForHeal(t, database)
	})

	t.Run("no heal in flight", func(t *testing.T) {
		database := desyncedIndexFixture(t)
		if settled, err := database.CloseAndSettle(time.Second); err != nil || !settled {
			t.Errorf("CloseAndSettle() = %v, %v; want true, nil", settled, err)
		}
	})

	// A backup or restore that waits behind the heal must finish, fn and
	// reopen both, before CloseAndSettle closes for good: otherwise its fn
	// overlaps the copy on quit and its reopen undoes the Close.
	t.Run("file operation in flight", func(t *testing.T) {
		shortHealTimeout(t)
		database := desyncedIndexFixture(t)
		rows := seedAndHoldCursor(t, database)
		defer rows.Close()
		tripBlockedHeal(t, database)

		wfcDone := make(chan struct{})
		go func() {
			defer close(wfcDone)
			_ = database.WithFileClosed(func(string) error { return nil })
		}()
		waitForTxMuHeld(t, database) // it parks behind the heal with txMu held
		go func() { time.Sleep(100 * time.Millisecond); _ = rows.Close() }()

		settled, err := database.CloseAndSettle(10 * time.Second)
		if err != nil || !settled {
			t.Fatalf("CloseAndSettle() = %v, %v; want true, nil", settled, err)
		}
		select {
		case <-wfcDone:
		default:
			t.Error("CloseAndSettle returned before the file operation in flight finished")
		}
		before := fileSnapshot(database.Path())
		time.Sleep(300 * time.Millisecond)
		if after := fileSnapshot(database.Path()); before != after {
			t.Errorf("the file changed after CloseAndSettle: before %s, after %s", before, after)
		}
		if !database.isClosed() {
			t.Error("the database reopened after CloseAndSettle")
		}
	})

	// Closed for good: a file operation that comes later must not run fn or
	// reopen the file.
	t.Run("later file operation refused", func(t *testing.T) {
		database := desyncedIndexFixture(t)
		if settled, err := database.CloseAndSettle(time.Second); err != nil || !settled {
			t.Fatalf("CloseAndSettle() = %v, %v; want true, nil", settled, err)
		}
		ran := false
		err := database.WithFileClosed(func(string) error { ran = true; return nil })
		if !errors.Is(err, ErrClosedForGood) || ran {
			t.Errorf("WithFileClosed after CloseAndSettle: err %v, fn ran %v; want ErrClosedForGood and no fn", err, ran)
		}
		if !database.isClosed() {
			t.Error("WithFileClosed reopened the database after CloseAndSettle")
		}
	})
}

// TestWithFileClosedGivesUpOnALongBlockedHeal covers a reader that keeps the
// old instance busy: a backup or restore waits for the heal only so long,
// then fails with errHealBlocked, which the user can retry, rather than hang
// with txMu held and every write queued behind it. It changes nothing.
func TestWithFileClosedGivesUpOnALongBlockedHeal(t *testing.T) {
	shortHealTimeout(t)
	shortReopenWait(t)
	database := desyncedIndexFixture(t)
	rows := seedAndHoldCursor(t, database)
	defer rows.Close()
	tripBlockedHeal(t, database)

	ran := false
	err := database.WithFileClosed(func(string) error { ran = true; return nil })
	if !errors.Is(err, errHealBlocked) || ran {
		t.Errorf("WithFileClosed() = %v, fn ran %v; want errHealBlocked and no fn", err, ran)
	}
	if database.isClosed() {
		t.Error("WithFileClosed closed the database although it gave up")
	}

	_ = rows.Close()
	waitForHeal(t, database)
	requireHealthy(t, database)
}

// TestWithFileClosedDropsItsReopenAfterCloseAndSettle covers CloseAndSettle
// giving up on txMu because a WithFileClosed is already in fn: the database is
// final then, so that call's reopen must drop its pool, not undo the close.
func TestWithFileClosedDropsItsReopenAfterCloseAndSettle(t *testing.T) {
	database := desyncedIndexFixture(t)

	inFn, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- database.WithFileClosed(func(string) error {
			close(inFn)
			<-release
			return nil
		})
	}()
	<-inFn

	if settled, err := database.CloseAndSettle(200 * time.Millisecond); err != nil || settled {
		t.Errorf("CloseAndSettle() = %v, %v; want false, nil while fn runs", settled, err)
	}
	close(release)
	// The close on purpose wins: no reopen. That is no failure of fn, so
	// fn's own result (nil) stands.
	if err := <-done; err != nil {
		t.Errorf("WithFileClosed() = %v, want fn's nil: a dropped reopen is no failure", err)
	}
	if !database.isClosed() {
		t.Error("WithFileClosed reopened the database after CloseAndSettle")
	}
}

// waitForTxMuHeld waits until something holds txMu, so a test knows a
// WithFileClosed started in a goroutine is parked inside it.
func waitForTxMuHeld(t *testing.T, db *DB) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for db.txMu.TryLock() {
		db.txMu.Unlock()
		if time.Now().After(deadline) {
			t.Fatal("nothing took txMu")
		}
		time.Sleep(time.Millisecond)
	}
}

// shortReopenWait shortens WithFileClosed's wait for a heal in flight for one
// test. The db tests do not run in parallel, so changing the package value is
// safe.
func shortReopenWait(t *testing.T) {
	t.Helper()
	old := reopenWaitTimeout
	reopenWaitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { reopenWaitTimeout = old })
}

// seedAndHoldCursor fills the heal table and returns a cursor that has read one
// row, so its connection stays checked out of the pool.
func seedAndHoldCursor(t *testing.T, database *DB) *sql.Rows {
	t.Helper()
	for i := range 200 {
		if _, err := database.Conn().Exec(
			`INSERT INTO `+healTable+` (id, v) VALUES (?, ?)`, i, "row"); err != nil {
			t.Fatalf("seeding %s: %v", healTable, err)
		}
	}
	rows, err := database.Conn().Query(`SELECT id, v FROM ` + healTable)
	if err != nil {
		t.Fatalf("Query() error = %v", err)
	}
	if !rows.Next() {
		_ = rows.Close()
		t.Fatal("expected at least one row to hold the cursor open")
	}
	return rows
}

// tripBlockedHeal trips the fatal through WithTx while a cursor is held, so the
// heal's reconnect is left blocked in the background. It fails, rather than
// hangs, if the heal waits for the reconnect inline again.
func tripBlockedHeal(t *testing.T, database *DB) {
	t.Helper()
	result := make(chan error, 1)
	go func() { result <- advanceND(database) }()
	select {
	case err := <-result:
		requireDesync(t, err)
		if !errors.Is(err, errHealBlocked) {
			t.Fatalf("advanceND() = %v, want errHealBlocked while the cursor is open", err)
		}
	case <-time.After(healReconnectTimeout + 15*time.Second):
		t.Fatal("healAfterFatal blocked on an open cursor instead of giving up")
	}
}

// requireHealthy fails unless the handle is open, settled, and can read and
// write.
func requireHealthy(t *testing.T, database *DB) {
	t.Helper()
	if database.isClosed() {
		t.Fatal("the handle is closed, want it open")
	}
	var n int
	if err := database.Conn().QueryRow(`SELECT COUNT(*) FROM ` + healTable).Scan(&n); err != nil {
		t.Fatalf("read after the heal settled: %v", err)
	}
	if err := database.WithTx(func(tx Queryer) error {
		_, err := tx.Exec(`INSERT INTO `+healTable+` (id, v) VALUES (?, ?)`, 9999, "after")
		return err
	}); err != nil {
		t.Fatalf("write after the heal settled: %v", err)
	}
}

// fileSnapshot returns the size and hash of the database file and its WAL, to
// show whether anything wrote to them.
func fileSnapshot(path string) string {
	state := func(p string) string {
		data, err := os.ReadFile(p)
		if err != nil {
			return "absent"
		}
		return fmt.Sprintf("%d:%x", len(data), sha256.Sum256(data))
	}
	return "db=" + state(path) + " wal=" + state(path+".wal")
}

// shortHealTimeout shortens the heal's bounded wait for one test. The db tests
// do not run in parallel, so changing the package value is safe.
func shortHealTimeout(t *testing.T) {
	t.Helper()
	old := healReconnectTimeout
	healReconnectTimeout = 300 * time.Millisecond
	t.Cleanup(func() { healReconnectTimeout = old })
}

// waitForHeal waits until the reconnect that healAfterFatal started in the
// background has finished, so it cannot touch the database files after the
// test returns.
func waitForHeal(t *testing.T, db *DB) {
	t.Helper()
	deadline := time.Now().Add(healReconnectTimeout + 30*time.Second)
	for db.healing.Load() {
		if time.Now().After(deadline) {
			t.Fatal("the background reconnect did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestReconnectKeepsPoolPublishedWhenReopenFails covers the other way the heal
// could be worse than the disease. reconnect closes the old pool before
// reopening, so a failed reopen must not publish a nil *sql.DB: every call site
// dereferences Conn() immediately, so nil turns an error into a panic — and
// healAfterFatal's own probe would panic too, disabling the heal for good.
// Leaving the closed pool published yields "sql: database is closed" instead,
// and lets the next attempt retry.
func TestReconnectKeepsPoolPublishedWhenReopenFails(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "reopen.tdb")
	database, err := Create(dbPath)
	if err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	t.Cleanup(func() {
		_ = os.Chmod(dir, 0o755)
		_ = os.Chmod(dbPath, 0o644)
		// The reads below find the handle stale, and each starts a reconnect
		// in the background (healStale). Close does not wait for one, so with
		// the permissions back it can open the file, or take its gate, while
		// TempDir removes the folder: "directory not empty". CloseAndSettle
		// waits for it (reopenMu).
		_, _ = database.CloseAndSettle(SettleTimeout)
	})

	// Make the reopen fail without corrupting anything.
	if err := os.Chmod(dbPath, 0o000); err != nil {
		t.Skipf("cannot revoke read permission on this filesystem: %v", err)
	}
	if err := os.Chmod(dir, 0o000); err != nil {
		t.Skipf("cannot revoke directory permission on this filesystem: %v", err)
	}

	if err := database.reconnect(); err == nil {
		t.Skip("the reopen succeeded despite revoked permissions; running as root?")
	}

	if got := database.Conn(); got == nil {
		t.Fatal("Conn() returned nil after a failed reopen; every call site would panic")
	}

	// The published pool is closed, so calls must ERROR rather than panic.
	var n int
	if err := database.Conn().QueryRow(`SELECT 1`).Scan(&n); err == nil {
		t.Error("expected an error from the closed pool, got nil")
	}
	if err := database.WithTx(func(tx Queryer) error { return nil }); err == nil {
		t.Error("expected WithTx to error after a failed reopen, got nil")
	}
}

// TestHealAfterFatalKeepsHandleOnOrdinaryError guards the probe from
// over-reacting. An ordinary failure leaves the instance perfectly usable, and
// swapping the connection then would throw away a working pool for nothing.
func TestHealAfterFatalKeepsHandleOnOrdinaryError(t *testing.T) {
	database := desyncedIndexFixture(t)

	before := database.Conn()
	if got := database.healAfterFatal(errSentinelOrdinary); got != errSentinelOrdinary {
		t.Errorf("healAfterFatal() returned %v, want the cause unchanged", got)
	}
	if database.Conn() != before {
		t.Error("healAfterFatal() reconnected on a healthy handle; it must not")
	}
}
