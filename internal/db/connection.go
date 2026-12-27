package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// FileExtension is the standard extension for TMoney database files.
const FileExtension = ".tdb"

// AppIdentifier is used to verify that a database is a TMoney file.
const AppIdentifier = "tmoney"

// DB wraps a DuckDB connection with TMoney-specific functionality.
type DB struct {
	conn *sql.DB
	// connMu guards conn, which reconnect() swaps for a new pool. The swap used
	// to happen only at open time, before anything else could touch the field;
	// healAfterFatal (tx.go) now does it mid-session, concurrently with TUI read
	// goroutines, so the field needs a lock rather than a comment.
	connMu sync.RWMutex
	// healing single-flights the reconnect that healAfterFatal starts, so a
	// second failure cannot open a second pool while the first attempt is still
	// blocked on DuckDB's instance lock.
	healing atomic.Bool
	// closed records an intentional Close, guarded by connMu. reconnect refuses
	// to reopen while it is set, so healAfterFatal cannot resurrect a handle
	// that a backup or restore closed on purpose. WithFileClosed clears it.
	closed bool
	// closeGen counts intentional Closes, guarded by connMu. reconnect's open
	// can block for as long as a reader holds a cursor on the old instance, so
	// reconnect publishes its new pool only if no Close landed in the meantime.
	closeGen uint64
	// final records CloseAndSettle, CloseAndSettleWith, CloseForGood or a
	// ReplaceFile that replaced the file, guarded by connMu: the database is
	// closed for good, so WithFileClosed refuses to run and reopen.
	final bool
	// replaced records a ReplaceFile that replaced the file. WithTx then
	// refuses with ErrFileReplaced, so a write that waited for the replace
	// says why it did not run.
	replaced atomic.Bool
	// reopenMu serializes the opens of the file. reconnect holds it from the
	// close of the old pool to the publish of the new one, and WithFileClosed
	// holds it across its Close, fn and reopen, so a backup or restore waits
	// for a heal in flight. When WithFileClosed gives up on a held read, the
	// reopen it leaves in the background keeps it until that open ends.
	// DuckDB attaches a file only once, so two opens racing for it leave one
	// failed; and a heal that opens under fn would change the file while it
	// is copied. Take it after txMu, never before.
	//
	// Lock order: txMu, then reopenMu, then the gate of the file (gate.go),
	// then the mutex of package filegate, which is a leaf. reconnect,
	// WithFileClosed and CloseAndSettleWith take the gate after the mutexes
	// of the handle, so that other tmoney processes do not wait while this
	// one waits for a write or a heal. Open and Create take the gate before
	// the mutexes of their new handle, which no other goroutine can see yet.
	// The gate cannot deadlock, for two reasons. A hold in this process
	// never waits: a second hold counts up. And a holder never waits for
	// another process: a DuckDB open of a file that another process has open
	// fails at once.
	reopenMu sync.Mutex
	// fileBusy is set while that background reopen waits for the read, so a
	// WithFileClosed that times out on reopenMu meanwhile gives the same "try
	// again" answer (errFileBusy), not the blocked heal's.
	fileBusy atomic.Bool
	// stale is set while the closed pool is still published after a failed
	// reopen (openPool, reconnect), although nothing closed the handle on
	// purpose. Each use of the handle then starts a reconnect (see healStale).
	stale atomic.Bool
	// lastHeal is the time of the last reconnect that healStale started, as
	// nanoseconds on the monotonic clock (see monoNow), so that a burst of
	// reads tries at most once a second.
	lastHeal atomic.Int64
	path     string
	txMu     sync.Mutex // serializes WithTx: single-writer discipline
}

// ErrClosed is returned by operations on a DB after Close.
var ErrClosed = errors.New("database is closed")

// ErrClosedForGood is the error of WithFileClosed on a handle that
// CloseForGood or CloseAndSettle closed: fn did not run, and the handle did
// not reopen. It wraps ErrClosed. Only the checks of WithFileClosed before fn
// return it, and fn must not return it, so that the caller knows that fn did
// not run.
var ErrClosedForGood = fmt.Errorf("%w for good", ErrClosed)

// ErrFileReplaced is the error of a write in WithTx on a handle whose file
// ReplaceFile replaced: the write belongs to the rows before, and it did not
// run. The handle is closed for good (see ReplaceFile).
var ErrFileReplaced = errors.New("a restore replaced the file, so the change was not saved")

// live returns the current pool. Every read of db.conn goes through it.
//
// Take the pool fresh on each use and do not hold it across a statement that can
// fail: a reconnect closes the previous pool, so a retained handle can report
// "sql: database is closed" for one call afterwards. That is why Conn() is
// documented as per-call.
func (db *DB) live() *sql.DB {
	db.connMu.RLock()
	conn := db.conn
	db.connMu.RUnlock()
	if db.stale.Load() {
		db.healStale()
	}
	return conn
}

// healStale starts a reconnect in the background, at most once a second, while
// the handle is stale. The call that starts it still gets "sql: database is
// closed"; a later call gets the new pool. Before, only the heal of a failed
// write (healAfterFatal) tried the open again, so the reads of every view
// failed until the user wrote something, and nobody had seen the error of the
// failed reopen.
//
// The reconnect can wait for reopenMu behind a file operation (WithFileClosed),
// whose reopen clears stale. So it checks stale again once it holds reopenMu,
// or it would close the pool that the file operation just opened.
func (db *DB) healStale() {
	now, last := monoNow(), db.lastHeal.Load()
	if (last != 0 && now-last < int64(time.Second)) || !db.lastHeal.CompareAndSwap(last, now) {
		return
	}
	if !db.healing.CompareAndSwap(false, true) {
		return // a heal is in flight already
	}
	go func() {
		defer db.healing.Store(false)
		db.reopenMu.Lock()
		defer db.reopenMu.Unlock()
		if db.stale.Load() {
			_ = db.reconnectLocked()
		}
	}()
}

// monoStart anchors monoNow.
var monoStart = time.Now()

// monoNow returns nanoseconds since monoStart on the monotonic clock, which a
// change of the wall clock does not move. A wall-clock time would stop the
// heals for as long as the clock stepped back.
func monoNow() int64 {
	return int64(time.Since(monoStart))
}

// Open opens an existing TMoney database file.
// Returns an error if the file doesn't exist, isn't a valid DuckDB file,
// or isn't a TMoney database.
//
// It waits up to GateWait for the gate of the file (see OpenWaiting).
func Open(ctx context.Context, path string) (*DB, error) {
	return OpenWaiting(ctx, path, GateWait, nil)
}

// OpenWaiting is Open with a wait of up to wait for the gate of the file
// (gate.go). It calls waiting, when not nil, once, when the wait starts.
//
// It holds the gate for the whole open: the open, the checks, the
// migrations and the reconnect after them. So it does not open the file
// while another tmoney has it closed to copy or reopen it, and no other
// tmoney opens the file during the reconnect. When the wait runs out, the
// error is a *filegate.BusyError, which wraps ErrGateBusy. A tmoney that
// only has the file open does not hold the gate, so DuckDB's lock error
// still comes at once.
//
// A cancel of ctx ends the wait for the gate. Once the wait is over, the open
// runs to its end: a cancel does not stop a migration halfway.
func OpenWaiting(ctx context.Context, path string, wait time.Duration, waiting func()) (*DB, error) {
	path, err := ExpandHome(path)
	if err != nil {
		return nil, err
	}

	// Check if file exists
	info, err := os.Stat(path)
	if os.IsNotExist(err) {
		return nil, &FileNotFoundError{Path: path}
	}

	// A path that cannot be a database, such as a folder or a CSV file, gets
	// no gate (see canBeDatabase): DuckDB refuses it, and no tmoney can have
	// it open, so no tmoney can be closing or copying it.
	if err != nil || canBeDatabase(path, info) {
		release, err := holdGate(ctx, path, time.Now().Add(wait), waiting)
		if err != nil {
			return nil, err
		}
		defer release()

		// The wait for the gate can be long, and the file can go in that
		// time: the user moved it, or a Create of another tmoney failed and
		// deleted it. DuckDB makes a new, empty database at a path with no
		// file, so check again under the gate.
		if _, err := os.Stat(path); os.IsNotExist(err) {
			return nil, &FileNotFoundError{Path: path}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)

	// Open DuckDB connection
	conn, err := openPoolAt(path)
	if err != nil {
		return nil, &DatabaseError{Op: "open", Err: err}
	}

	// Verify connection works
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		return nil, &CorruptedFileError{Path: path, Err: err}
	}

	db := &DB{
		conn: conn,
		path: path,
	}

	// Validate this is a TMoney file
	if err := db.validateTMoneyFile(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}

	// Run any pending migrations
	if err := db.Migrate(ctx); err != nil {
		_ = conn.Close()
		return nil, err
	}

	if err := db.finishOpen(); err != nil {
		return nil, err
	}

	return db, nil
}

// Create creates a new TMoney database file at the specified path.
// Returns an error if the file already exists. A cancel of ctx has the effect
// that it has in OpenWaiting.
func Create(ctx context.Context, path string) (*DB, error) {
	path, err := ExpandHome(path)
	if err != nil {
		return nil, err
	}

	// Ensure path has correct extension
	if !strings.HasSuffix(path, FileExtension) {
		path = path + FileExtension
	}

	// Check if file already exists
	if _, err := os.Stat(path); err == nil {
		return nil, &FileExistsError{Path: path}
	}

	// Create parent directory if needed
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return nil, &DatabaseError{Op: "create directory", Err: err}
	}

	// The gate (gate.go) keeps another tmoney out of the new file until this
	// one has it open: through the reconnect below, and through the delete
	// of the file after a failure.
	release, err := holdGate(ctx, path, time.Now().Add(GateWait), createWaiting)
	if err != nil {
		return nil, err
	}
	defer release()

	// Each tmoney that creates a file holds its gate until its Create
	// returns, so this check under the gate is final. Without it, a Create
	// that waited for the gate would open the file that another Create made
	// in the wait, fail on its _metadata table, and delete it below.
	if _, err := os.Stat(path); err == nil {
		return nil, &FileExistsError{Path: path}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}
	ctx = context.WithoutCancel(ctx)

	// Create DuckDB connection (creates file)
	conn, err := openPoolAt(path)
	if err != nil {
		return nil, &DatabaseError{Op: "create", Err: err}
	}

	// Verify connection works
	if err := conn.PingContext(ctx); err != nil {
		_ = conn.Close()
		_ = os.Remove(path)
		return nil, &DatabaseError{Op: "initialize", Err: err}
	}

	db := &DB{
		conn: conn,
		path: path,
	}

	// Initialize metadata table
	if err := db.initializeMetadata(ctx); err != nil {
		_ = conn.Close()
		_ = os.Remove(path)
		return nil, err
	}

	// Run migrations to create schema
	if err := db.Migrate(ctx); err != nil {
		_ = conn.Close()
		_ = os.Remove(path)
		return nil, err
	}

	if err := db.finishOpen(); err != nil {
		_ = os.Remove(path)
		return nil, err
	}

	return db, nil
}

// finishOpen is the last step of Open and Create: it reconnects after the
// migrations, because DuckDB has issues with an UPDATE on a table with indexes
// on the connection that created them.
//
// When the reconnect fails, it closes the handle for good. The caller drops the
// handle, and reconnect can fail before it closes the old pool: that pool would
// keep the file open and locked until the process ends.
func (db *DB) finishOpen() error {
	if err := db.reconnect(); err != nil {
		_ = db.CloseForGood()
		return err
	}
	return nil
}

// ExpandHome replaces a leading "~" (alone, or before a path separator) with
// the home folder. It is the one rule for each path that a user types: the
// --file flag and the file arguments of the CLI, a file in the config, and
// each path field of the TUI. A shell expands an unquoted "~" before tmoney
// sees it, but not a quoted one, one after "--file=", one in the config or
// one typed in a dialog. DuckDB expands a "~" itself when it opens a path,
// but the os calls on the path do not: the checks of Open, Create and the
// reopen, every backup, the folder that a new file gets, and the open of an
// import file. So each path is expanded where it comes in, and the handle
// keeps the expanded path, so that DuckDB and the os see one file.
//
// When the home folder is not known, a "~" or "~/..." path is refused with a
// *HomeUnknownError: read as it is, it names a folder "~" in the working
// folder, which a new file would then make.
//
// DuckDB expands any leading "~", also in "~user/x", which the os reads as a
// folder "~user" in the working folder, as a program that is not a shell
// does. Such a path gets "./" in front, so DuckDB opens that folder too. A
// path that does not start with "~" is returned as it is. The rule is
// idempotent: an expanded path does not start with "~" (for a home folder
// that does not start with "~" itself).
func ExpandHome(path string) (string, error) {
	if !strings.HasPrefix(path, "~") {
		return path, nil
	}
	if path == "~" || strings.HasPrefix(path, "~/") || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", &HomeUnknownError{Path: path, Err: err}
		}
		return filepath.Join(home, path[1:]), nil
	}
	return "." + string(filepath.Separator) + path, nil
}

// Close closes the database connection.
//
// Close is the only thing that makes a file copy of this database valid: DuckDB
// keeps committed writes in <path>.wal until close or a size-triggered
// checkpoint, and on Windows its open handle makes os.Open on the file fail.
// Backups therefore close first (see WithFileClosed, and CloseAndSettle for a
// copy after a Close for good). Close alone is not enough: it closes only the
// idle connections, and the instance lives on until the last checked-out one
// is returned (see drained).
//
// The closed pool stays published so a late caller gets "sql: database is
// closed" rather than a nil-pointer panic. Close is idempotent.
func (db *DB) Close() error {
	_, _, err := db.close()
	return err
}

// close is Close. It also returns the pool it closed and closeGen after this
// close, read under the same lock, so a later Close always shows as a change
// of closeGen.
func (db *DB) close() (*sql.DB, uint64, error) {
	db.connMu.Lock()
	defer db.connMu.Unlock()

	db.closed = true
	db.closeGen++
	db.stale.Store(false) // closed on purpose: nothing to heal
	if db.conn == nil {
		return nil, db.closeGen, nil
	}
	return db.conn, db.closeGen, db.conn.Close()
}

// reopenWaitTimeout bounds WithFileClosed's waits: for a heal in flight, for
// the gate of the file, and then for the reads that still hold the closed
// pool. It also bounds the wait of reconnect for the gate. A var so tests
// can shorten it.
var reopenWaitTimeout = SettleTimeout

// errFileBusy reports that a read still held the closed pool, and with it the
// DuckDB instance, when WithFileClosed stopped waiting. fn did not run; the
// handle reopens by itself when the read lets go.
var errFileBusy = errors.New(
	"a read is still holding the database open, so the backup or restore did not run. Try again in a moment")

// errReopenDropped reports that openPool did not reopen the handle, because a
// close on purpose (Close, CloseForGood, CloseAndSettle) came after the close
// that its gen counts. It wraps ErrClosed: the handle is closed. It is not
// ErrClosedForGood: fn ran, and WithFileClosed does not return it.
var errReopenDropped = fmt.Errorf("the reopen was dropped: %w", ErrClosed)

// SettleTimeout is how long CloseAndSettle and CloseAndSettleWith wait
// before the last backup: on quit in the TUI, and after each CLI command that
// changes data.
const SettleTimeout = 5 * time.Second

// CloseAndSettle closes the database for good before a last copy of the file:
// the backup on quit, and the one after a CLI command. It first waits up to
// timeout for the work that can still touch the file: a write or a file
// operation in flight (WithFileClosed, which a backup or restore runs), and a
// reconnect that a heal left blocked in the background. Then it closes, and
// from then on reconnect refuses to reopen and WithFileClosed refuses with
// ErrClosedForGood, so the copy sees a still file. Last, it waits for the reads that still hold the closed pool
// (see drained). It returns false when a wait ran out: the database is
// closed, but something may still touch the file, so do not copy it then.
//
// It does not take the gate of the file (gate.go), so another tmoney can
// open the file as soon as it is closed. For a copy of the file, use
// CloseAndSettleWith.
func (db *DB) CloseAndSettle(timeout time.Duration) (bool, error) {
	return db.closeAndSettle(timeout, nil)
}

// CloseAndSettleWith is CloseAndSettle for the last copy of the file: when
// the database settles, it runs fn on the path. It holds the gate of the file
// (gate.go) from before the close to the end of fn. So another tmoney does
// not open the file between the close and the end of the copy: that open
// waits for the gate. What this package says of CloseAndSettle holds for
// CloseAndSettleWith too.
//
// It reports whether fn ran. When fn ran, the error is the error of fn. One
// deadline, timeout from now, bounds the waits for txMu, reopenMu and the
// gate, and for the reads that hold the closed pool. When one of these waits
// runs out, the database closes for good all the same, fn does not run, and
// the result is (false, nil). When the close fails, the result is (false,
// err).
func (db *DB) CloseAndSettleWith(timeout time.Duration, fn func(path string) error) (ran bool, err error) {
	return db.closeAndSettle(timeout, fn)
}

// closeAndSettle is CloseAndSettle, and with fn CloseAndSettleWith.
func (db *DB) closeAndSettle(timeout time.Duration, fn func(path string) error) (bool, error) {
	deadline := time.Now().Add(timeout)
	// The same order as WithFileClosed: txMu, then reopenMu, which reconnect
	// holds for as long as a heal is in flight.
	settled := lockBy(&db.txMu, deadline)
	if settled {
		defer db.txMu.Unlock()
		settled = lockBy(&db.reopenMu, deadline)
		if settled {
			defer db.reopenMu.Unlock()
		}
	}
	// Then the gate (see reopenMu), before the close: DuckDB's lock on the
	// file goes down when the last connection closes.
	if settled && fn != nil {
		release, err := holdGate(detached(), db.path, deadline, nil)
		if err != nil {
			settled = false
		} else {
			defer release()
		}
	}

	if err := db.CloseForGood(); err != nil {
		return false, err
	}
	if !settled || !drained(db.live(), deadline) {
		return false, nil
	}
	if fn == nil {
		return true, nil
	}
	return true, fn(db.path)
}

// CloseForGood closes the database for good at once, without the waits of
// CloseAndSettle: from then on WithFileClosed, reconnect and the heals refuse
// to open the file again. A plain Close is not enough for a handle that the
// caller drops: a WithFileClosed that waits for txMu, or one that starts
// later, reopens it, and nothing closes it again. After CloseForGood, such a
// WithFileClosed does not run fn and returns ErrClosedForGood. A file
// operation that is already past its check of final runs fn to its end and
// does not reopen; CloseAndSettle waits for it.
func (db *DB) CloseForGood() error {
	db.connMu.Lock()
	db.final = true
	db.connMu.Unlock()
	return db.Close()
}

// lockBy locks mu if it can before deadline, and reports whether it did.
func lockBy(mu *sync.Mutex, deadline time.Time) bool {
	return waitUntil(deadline, mu.TryLock)
}

// drained waits until pool, which is closed, has no open connection, or until
// deadline, and reports whether it got there.
//
// sql.DB.Close closes only the idle connections. A connection that a read
// holds (an open *sql.Rows, a sql.Conn, a Tx) stays open until it is returned,
// and keeps the DuckDB instance alive: the instance has not yet checkpointed
// <path>.wal into the file, it checkpoints into the file when the read lets go,
// and an open of the file blocks until then. database/sql counts a connection
// out only after the driver closed it, so at zero the instance is gone and the
// file is still.
//
// Two limits. The count is of this pool only: a second *DB on the same path
// shares the cached instance, which then lives on, so the app keeps one handle
// per file (see the TUI's submitOpenFile). And an instance that a fatal error
// invalidated cannot checkpoint, so its WAL stays beside the file.
func drained(pool *sql.DB, deadline time.Time) bool {
	return pool == nil || waitUntil(deadline, func() bool { return pool.Stats().OpenConnections == 0 })
}

// waitUntil polls ok until it reports true or deadline passes.
func waitUntil(deadline time.Time, ok func() bool) bool {
	for !ok() {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
	return true
}

// closedForGood reports whether CloseForGood or CloseAndSettle closed the
// handle. It stays so.
func (db *DB) closedForGood() bool {
	db.connMu.RLock()
	defer db.connMu.RUnlock()
	return db.final
}

// Replaced reports whether ReplaceFile replaced the file of the handle: the
// handle is closed for good, and the file has the rows of the restore.
func (db *DB) Replaced() bool { return db.replaced.Load() }

// ClosedForGood reports whether the handle is closed for good (CloseForGood,
// CloseAndSettle, or a ReplaceFile that replaced its file). It does not open
// its file again, so a new handle can open that file.
func (db *DB) ClosedForGood() bool { return db.closedForGood() }

// isClosed reports whether Close was called and no reopen has followed.
func (db *DB) isClosed() bool {
	db.connMu.RLock()
	defer db.connMu.RUnlock()
	return db.closed
}

// WithFileClosed closes the database, runs fn against the file path, and
// reopens the same handle. It is the way to copy or replace the database file
// while the app keeps running: services, undo commands and views keep their
// *DB, because repositories take the pool fresh from Conn() on every call.
//
// It holds the writer mutex for the whole span, so no WithTx can run — and so
// trigger a reconnect through healAfterFatal — while the file is closed. A read
// that races the window gets "sql: database is closed" and can be retried.
// After the Close it waits for the reads that still hold a connection (see
// drained), so fn sees a still file that holds every committed row. If a read
// holds on past the wait, fn does not run and the error wraps errFileBusy; the
// handle reopens in the background when the read lets go.
//
// fn's error is returned after the reopen. A failed reopen is joined onto it.
// The handle then stays on the closed pool, and its next use tries the open
// again (see healStale). A reopen that a close on purpose dropped during fn
// is no failure: the caller of that close knows that the handle stays closed,
// and fn's own result stands, so a backup that was written reports success.
//
// When CloseForGood or CloseAndSettle closed the handle before this call, or
// while it waits for txMu or for a heal, fn does not run, nothing reopens, and
// the error is ErrClosedForGood, also when an earlier reopen or a heal is
// still busy. A close for good that comes while it waits for the reads to let
// go gives errFileBusy instead; fn does not run then either.
//
// It holds the gate of the file (gate.go) from before the close to the end
// of the reopen, so another tmoney does not open the file in between: that
// open waits for the gate. A reopen left in the background keeps the gate
// until it ends. When another tmoney holds the gate until the deadline,
// nothing changes, fn does not run, and the error wraps a
// *filegate.BusyError (ErrGateBusy).
func (db *DB) WithFileClosed(fn func(path string) error) error {
	return db.fileOp(fn, false)
}

// ReplaceFile is WithFileClosed for a file operation that replaces the file,
// a restore. When fn returns nil, the handle does not reopen: it stays closed
// for good, so no work that started on it reaches the new file. A write that
// waited for the replace on txMu gets ErrFileReplaced, and every other use
// gets "database is closed". The caller opens the file again on a new handle
// for the work that comes after (the TUI switches to it as for File > Open).
// When fn fails, nothing was replaced, and the handle reopens as after
// WithFileClosed.
//
// The work on the old handle cannot know that the rows it read are gone: a
// write of a row of the file before, with its IDs and values, would land in
// the restored rows. On the same handle, a write that waited for the restore,
// and a write that was in flight before it, did so (HIGH-39).
//
// The gate of the file is released at the end, as after WithFileClosed; the
// open of the new handle takes it again.
func (db *DB) ReplaceFile(fn func(path string) error) error {
	return db.fileOp(fn, true)
}

// fileOp is WithFileClosed, and with replace ReplaceFile.
func (db *DB) fileOp(fn func(path string) error, replace bool) error {
	// Closed for good comes first: the waits below cannot end in a run of
	// fn, and their errors would say "try again" or "restart tmoney".
	if db.closedForGood() {
		return ErrClosedForGood
	}
	// The reopen of an earlier call still waits for a held read: say so at
	// once, rather than hold the writer lock for the whole wait below.
	if db.fileBusy.Load() {
		return &DatabaseError{Op: "close for file operation", Err: errFileBusy}
	}
	db.txMu.Lock()
	defer db.txMu.Unlock()
	// Wait for a heal in flight: it publishes a healthy instance, so the Close
	// below can checkpoint it, and nothing else opens the file until the
	// reopen below. The wait is bounded: a heal blocked behind a reader that
	// never lets go must not hang the backup, with every write queued behind
	// txMu. errHealBlocked tells the caller to retry; nothing has changed yet.
	deadline := time.Now().Add(reopenWaitTimeout)
	if !lockBy(&db.reopenMu, deadline) {
		if db.closedForGood() { // during the wait
			return ErrClosedForGood
		}
		if db.fileBusy.Load() {
			return &DatabaseError{Op: "close for file operation", Err: errFileBusy}
		}
		return &DatabaseError{Op: "close for file operation", Err: errHealBlocked}
	}
	unlock := true // false when a background reopen takes reopenMu and the gate over
	defer func() {
		if unlock {
			db.reopenMu.Unlock()
		}
	}()

	if db.closedForGood() {
		return ErrClosedForGood // fn does not run, and nothing reopens
	}

	// Then the gate (see reopenMu), with the same deadline. While this
	// tmoney has the file open, another one holds the gate only for a
	// moment: for an open that DuckDB refuses, or for a backup or restore
	// that it refuses. So a wait to the deadline means "try again".
	releaseGate, err := holdGate(detached(), db.path, deadline, nil)
	if err != nil {
		return &DatabaseError{Op: "close for file operation", Err: err}
	}
	defer func() { // runs before the unlock of reopenMu above
		if unlock {
			releaseGate()
		}
	}()

	pool, gen, err := db.close()
	if err != nil {
		return &DatabaseError{Op: "close for file operation", Err: err}
	}
	if !drained(pool, deadline) {
		// fn does not run. The reopen blocks until the read lets go, so it
		// runs in the background and keeps reopenMu and the gate, as a
		// blocked heal does; until it publishes, calls get "sql: database is
		// closed", and other tmoney processes wait for the gate. No one
		// waits for its error: a failure leaves the handle to the next heal
		// (see openPool).
		unlock = false
		db.fileBusy.Store(true)
		go func() {
			defer db.fileBusy.Store(false) // after the unlock: a call that timed out sees it
			defer db.reopenMu.Unlock()
			defer releaseGate() // runs first: the reverse of the lock order
			if db.awaitDrain(pool, gen) {
				_ = db.openPool(gen)
			}
		}()
		return &DatabaseError{Op: "close for file operation", Err: errFileBusy}
	}
	fnErr := fn(db.path)
	if replace && fnErr == nil {
		// The file is new: this handle stays closed for good. txMu is still
		// held, so a write that waits for it sees replaced.
		db.replaced.Store(true)
		db.connMu.Lock()
		db.final = true
		db.connMu.Unlock()
		return nil
	}
	if err := db.openPool(gen); err != nil && !errors.Is(err, errReopenDropped) {
		return errors.Join(fnErr, err)
	}
	return fnErr
}

// reconnect closes and reopens the database connection.
//
// Two callers need it. Reindex uses it because DuckDB mishandles an UPDATE on a
// table whose indexes were created in the same connection session. healAfterFatal
// (tx.go) uses it because a DuckDB fatal error invalidates the whole instance,
// and DuckDB caches instances by path — so the poisoned one has to be CLOSED
// before a reopen can hand back a fresh instance. Hence close-then-open, in that
// order.
//
// It does NOT hold connMu across the reopen, and that is load-bearing. The
// open cannot start until every connection of the OLD instance has been
// released — which lasts as long as some reader holds an open *sql.Rows — so
// reconnect waits for that first (awaitDrain) and then opens. Holding connMu
// across that wait would park every reader on the same lock and freeze the
// whole app. database/sql's Close, by contrast, is prompt: it marks the pool
// closed and closes idle connections, leaving a checked-out one to close when
// its caller returns it.
//
// On a failed reopen the previous pool stays published, closed. Callers then get
// "sql: database is closed" — an error they can surface — instead of the nil
// *sql.DB that every call site would dereference into a panic. It also means the
// next attempt can retry the reopen.
//
// It refuses after an intentional Close: a backup or restore that closed the
// handle must not have it reopened underneath the file copy by a concurrent
// failure's heal. reconnect holds reopenMu throughout, so WithFileClosed waits
// for it rather than racing it. A plain Close can still land while reconnect
// waits; it then does not open at all, or drops the new pool rather than
// publish it, and CloseAndSettle waits for it to finish before a copy.
// WithFileClosed reopens through openPool directly.
func (db *DB) reconnect() error {
	db.reopenMu.Lock()
	defer db.reopenMu.Unlock()
	return db.reconnectLocked()
}

// reconnectLocked is reconnect for a caller that holds reopenMu.
func (db *DB) reconnectLocked() error {
	db.connMu.Lock()
	old, closed, gen := db.conn, db.closed, db.closeGen
	db.connMu.Unlock()

	if closed {
		return ErrClosed
	}
	// The gate of the file (see reopenMu), from before the close to the
	// publish of the new pool or the failure, so that no other tmoney opens
	// the file in between. Open and Create hold the gate already, so their
	// hold counts up at once. When another tmoney holds the gate until the
	// deadline, nothing changes: the old pool stays as it was.
	release, err := holdGate(detached(), db.path, time.Now().Add(reopenWaitTimeout), nil)
	if err != nil {
		return &DatabaseError{Op: "reconnect", Err: err}
	}
	defer release()
	if old != nil {
		if err := old.Close(); err != nil {
			return &DatabaseError{Op: "close for reconnect", Err: err}
		}
	}
	if !db.awaitDrain(old, gen) {
		return ErrClosed // a Close won the race; keep the handle closed
	}

	conn, err := db.openConn()
	if err != nil {
		db.stale.Store(true) // the closed pool stays published; see healStale
		return err
	}
	db.connMu.Lock()
	defer db.connMu.Unlock()
	if db.closeGen != gen {
		_ = conn.Close() // a Close won the race; keep the handle closed
		return ErrClosed
	}
	db.conn = conn
	db.closed = false
	db.stale.Store(false)
	return nil
}

// awaitDrain waits until pool, which is closed, has no open connection (see
// drained), with no time limit, and reports whether the handle is still to be
// reopened: false when a Close or CloseAndSettle came after the close that gen
// counts. An open of the file blocks until the old instance is gone, so the
// opens wait here, not inside DuckDB: an open that waited inside DuckDB would
// find the file as it was when the open began, and if the file was gone by
// then, DuckDB would create a new, empty database (see openConn).
func (db *DB) awaitDrain(pool *sql.DB, gen uint64) bool {
	for {
		db.connMu.RLock()
		current := !db.final && db.closeGen == gen
		db.connMu.RUnlock()
		if !current {
			return false
		}
		if pool == nil || pool.Stats().OpenConnections == 0 {
			return true
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// openPool opens a fresh pool on db.path and publishes it, clearing closed.
// The previous pool must already be closed. See reconnect for why connMu is not
// held across the open. gen is closeGen after the caller's own Close. On a
// final database (CloseAndSettle gave up waiting while a WithFileClosed ran its
// fn), or after a later Close, it does not open, or drops the new pool, and
// returns errReopenDropped: that close wins.
//
// If the open fails (the file is gone, or a network share dropped), the closed
// pool stays published, as after a failed reconnect, but the handle no longer
// counts as closed on purpose: the close was only for the file operation. The
// handle is stale, and its next use tries the open again (see healStale),
// instead of a session that stays closed for good.
func (db *DB) openPool(gen uint64) error {
	// Check first too, so that a dropped handle does not open its file even
	// for a moment: an open shares the DuckDB instance of a new handle on the
	// same file, or blocks behind it.
	db.connMu.RLock()
	dropped := db.final || db.closeGen != gen
	db.connMu.RUnlock()
	if dropped {
		return errReopenDropped
	}
	conn, err := db.openConn()
	db.connMu.Lock()
	defer db.connMu.Unlock()
	if db.final || db.closeGen != gen {
		if conn != nil {
			_ = conn.Close()
		}
		return errReopenDropped
	}
	db.closed = false
	if err != nil {
		db.stale.Store(true)
		return err
	}
	db.conn = conn
	db.stale.Store(false)
	return nil
}

// reopened, when set, runs at the start of each openConn. A test hook; the db
// tests do not run in parallel.
var reopened func(path string)

// openConn opens and pings a fresh pool on db.path, without publishing it.
//
// It fails when the file is gone. DuckDB creates a new, empty database at a
// path with no file, and a reopen must never do that: the file was moved or
// deleted, or a share dropped, and an empty database in its place would show
// no data, and the quit backup would copy it.
func (db *DB) openConn() (*sql.DB, error) {
	if reopened != nil {
		reopened(db.path)
	}
	if _, err := os.Stat(db.path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, &FileNotFoundError{Path: db.path}
		}
		return nil, &DatabaseError{Op: "reconnect", Err: err}
	}
	conn, err := openPoolAt(db.path)
	if err != nil {
		return nil, &DatabaseError{Op: "reconnect", Err: err}
	}
	if err := conn.PingContext(detached()); err != nil {
		_ = conn.Close()
		return nil, &DatabaseError{Op: "reconnect ping", Err: err}
	}
	return conn, nil
}

// Conn returns the underlying sql.DB connection for direct queries.
//
// Call it per statement rather than caching the result: a reconnect (see
// reconnect) replaces the pool, and a cached handle from before the swap points
// at a closed one. Repositories already follow this — their q() calls Conn()
// on every statement.
func (db *DB) Conn() *sql.DB {
	return db.live()
}

// Path returns the file path of the database.
func (db *DB) Path() string {
	return db.path
}

// DefaultDirectory returns the default TMoney directory for the current OS.
func DefaultDirectory() string {
	var home string
	if runtime.GOOS == "windows" {
		home = os.Getenv("USERPROFILE")
	} else {
		home = os.Getenv("HOME")
	}
	return filepath.Join(home, "Documents", "TMoney")
}

// validateTMoneyFile checks that the database is a valid TMoney file.
func (db *DB) validateTMoneyFile(ctx context.Context) error {
	// Check if _metadata table exists
	var tableName string
	err := db.live().QueryRowContext(ctx, `
		SELECT table_name FROM information_schema.tables
		WHERE table_name = '_metadata'
	`).Scan(&tableName)
	if errors.Is(err, sql.ErrNoRows) {
		return &InvalidFileError{Path: db.path, Reason: "missing _metadata table"}
	}
	if err != nil {
		return &CorruptedFileError{Path: db.path, Err: err}
	}

	// Check app_identifier
	var identifier string
	err = db.live().QueryRowContext(ctx, `
		SELECT value FROM _metadata WHERE key = 'app_identifier'
	`).Scan(&identifier)
	if errors.Is(err, sql.ErrNoRows) {
		return &InvalidFileError{Path: db.path, Reason: "missing app_identifier"}
	}
	if err != nil {
		return &CorruptedFileError{Path: db.path, Err: err}
	}
	if identifier != AppIdentifier {
		return &InvalidFileError{Path: db.path, Reason: fmt.Sprintf("wrong app_identifier: %s", identifier)}
	}

	return nil
}

// initializeMetadata creates the _metadata table and populates it with required entries.
func (db *DB) initializeMetadata(ctx context.Context) error {
	tx, err := db.live().BeginTx(ctx, nil)
	if err != nil {
		return &DatabaseError{Op: "begin transaction", Err: err}
	}
	defer tx.Rollback()

	// Create _metadata table
	_, err = tx.ExecContext(ctx, `
		CREATE TABLE _metadata (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		)
	`)
	if err != nil {
		return &DatabaseError{Op: "create _metadata table", Err: err}
	}

	// Insert required metadata entries
	// Note: schema_version starts at 0, migrations will update it
	_, err = tx.ExecContext(ctx, `
		INSERT INTO _metadata (key, value) VALUES
			('app_identifier', ?),
			('schema_version', '0'),
			('created_at', CURRENT_TIMESTAMP),
			('default_currency', 'USD')
	`, AppIdentifier)
	if err != nil {
		return &DatabaseError{Op: "insert metadata", Err: err}
	}

	if err := tx.Commit(); err != nil {
		return &DatabaseError{Op: "commit transaction", Err: err}
	}

	return nil
}

// GetMetadata retrieves a metadata value by key.
func (db *DB) GetMetadata(ctx context.Context, key string) (string, error) {
	var value string
	err := db.live().QueryRowContext(ctx, `SELECT value FROM _metadata WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", &MetadataNotFoundError{Key: key}
	}
	if err != nil {
		return "", &DatabaseError{Op: "get metadata", Err: err}
	}
	return value, nil
}

// SetMetadata sets a metadata value. It runs in WithTx, so do not call it
// inside WithTx.
func (db *DB) SetMetadata(ctx context.Context, key, value string) error {
	return db.WithTx(ctx, func(tx Queryer) error {
		result, err := tx.ExecContext(ctx, `
			UPDATE _metadata SET value = ? WHERE key = ?
		`, value, key)
		if err != nil {
			return &DatabaseError{Op: "set metadata", Err: err}
		}

		rowsAffected, err := result.RowsAffected()
		if err != nil {
			return &DatabaseError{Op: "check rows affected", Err: err}
		}

		if rowsAffected == 0 {
			// Key doesn't exist, insert it
			if _, err := tx.ExecContext(ctx, `INSERT INTO _metadata (key, value) VALUES (?, ?)`, key, value); err != nil {
				return &DatabaseError{Op: "insert metadata", Err: err}
			}
		}
		return nil
	})
}

// SchemaVersion returns the current schema version of the database.
func (db *DB) SchemaVersion(ctx context.Context) (int, error) {
	versionStr, err := db.GetMetadata(ctx, "schema_version")
	if err != nil {
		return 0, err
	}

	var version int
	_, err = fmt.Sscanf(versionStr, "%d", &version)
	if err != nil {
		return 0, &CorruptedFileError{Path: db.path, Err: fmt.Errorf("invalid schema_version: %s", versionStr)}
	}

	return version, nil
}
