package tui

import (
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/db"
)

// leftFile is a file that the App left with File > New or Open. The App lets
// it go as a quit does: it closes the handle for good and makes the
// auto-backup (see release). So another tmoney can open the file, and the
// last changes of the session are in a backup.
//
// The close waits for the writes of the file that still run (see
// letGoOfFile): a price refresh reads the network first and writes after it.
// It does not wait for the loads. Update drops the result of a load of a file
// that is no longer open (see fileOf), and a load that finds the closed pool
// gets an error, not a panic.
type leftFile struct {
	db *db.DB
	// taken is set while a File > Open or New makes a new handle on the file
	// (see takeFile), and stays set when it did. A backup would then copy the
	// file while DuckDB has it open. The next leave, or the quit, backs it up.
	taken atomic.Bool
	// saved is set when the auto-backup of the file ran, so that the quit
	// does not make a second one. Only release uses it, in the function of
	// CloseAndSettleWith, which holds the writer lock of the handle.
	saved bool
}

// release closes the file for good and makes its auto-backup, as the quit
// does (see createAutoBackupOnQuit). It reports done when nothing more is to
// do. It is not done when some work holds the file past timeout, or when a
// File > Open takes the file: call it again later. err is the failure of the
// backup, which it does not try again.
//
// A restore that replaced the file made a safety backup before, and the file
// is now a copy of a backup. So there is nothing to back up, and one more
// auto-backup would only push an old one out.
func (l *leftFile) release(timeout time.Duration) (done bool, err error) {
	_, err = l.db.CloseAndSettleWith(timeout, func(path string) error {
		if l.taken.Load() && !l.saved {
			return nil
		}
		done = true
		if l.saved || l.db.Replaced() {
			return nil
		}
		l.saved = true
		_, err := createAutoBackup(path)
		return err
	})
	return done, err
}

// fileReleasedMsg reports what release did for a file that the App left.
type fileReleasedMsg struct {
	file *leftFile
	done bool
	err  error
}

// writesQuiet is how long no write of a file that the App left may run before
// the file closes. A write that Update started just before the switch can
// start to run just after it, and so can the next command of a write that
// gives a batch. A var so tests can shorten it.
var writesQuiet = 500 * time.Millisecond

// letGoOfFile returns a command that waits until no write of l runs any more,
// and then releases it. The wait has no time limit: a close under a write
// would lose the write. Quit does not wait for it (see App.shutdown).
func letGoOfFile(l *leftFile) tea.Cmd {
	return func() tea.Msg {
		for quietSince := time.Now(); time.Since(quietSince) < writesQuiet; {
			if runningWrites.on(l.db) {
				quietSince = time.Now()
			}
			time.Sleep(min(writesQuiet/10, 50*time.Millisecond))
		}
		done, err := l.release(db.SettleTimeout)
		return fileReleasedMsg{file: l, done: done, err: err}
	}
}

// leaveFile puts the file of h, which the App leaves for newDB, in a.left, and
// returns the command that lets it go. When newDB is a new handle on the same
// file (after a restore), there is nothing to let go: h is closed, and a
// backup would copy the open file.
func (a *App) leaveFile(h, newDB *db.DB) tea.Cmd {
	// The open of newDB settled each earlier handle on its file (takeFile).
	a.left = slices.DeleteFunc(a.left, func(l *leftFile) bool {
		return sameTarget(l.db.Path(), newDB.Path())
	})
	if h == nil {
		return nil
	}
	if sameTarget(h.Path(), newDB.Path()) {
		_ = h.CloseForGood()
		return nil
	}
	l := &leftFile{db: h}
	a.left = append(a.left, l)
	return letGoOfFile(l)
}

// releaseRetryDelay is the pause before a file that did not let go is asked
// again. A var so tests can shorten it.
var releaseRetryDelay = db.SettleTimeout

// fileReleased drops a file that the App let go from a.left, and shows the
// failure of its backup: nothing else tells the user that the last changes
// have no backup. A file that is not done stays in the list, and the command
// that fileReleased returns asks again after a pause. It asks nothing about a
// file that is not in the list: that file is open again.
func (a *App) fileReleased(msg fileReleasedMsg) tea.Cmd {
	if msg.err != nil {
		path := msg.file.db.Path()
		name := filepath.Base(path)
		if a.db == nil || !sameFile(path, a.db.Path()) { // or a File > Open opened it again
			name += ", which is no longer open,"
		}
		what := "the auto-backup of %s failed: %w"
		if !msg.done { // no backup ran, and the next try makes it
			what = "the close of %s failed: %w"
		}
		a.err = fmt.Errorf(what, name, msg.err)
	}
	i := slices.Index(a.left, msg.file)
	if i < 0 {
		return nil
	}
	if msg.done {
		a.left = slices.Delete(a.left, i, i+1)
		return nil
	}
	again := letGoOfFile(msg.file)
	return tea.Tick(releaseRetryDelay, func(time.Time) tea.Msg { return again() })
}

// leftFiles returns a copy of a.left, for a command.
func (a *App) leftFiles() []*leftFile { return slices.Clone(a.left) }

// releaseAll releases each file at the same time, and closes the channel when
// all of them returned. The quit uses it, and a quit has no place to show an
// error.
func releaseAll(files []*leftFile, timeout time.Duration) <-chan struct{} {
	done := make(chan struct{})
	var wg sync.WaitGroup
	for _, l := range files {
		wg.Go(func() { _, _ = l.release(timeout) })
	}
	go func() {
		wg.Wait()
		close(done)
	}()
	return done
}

// takeFile makes the file that path names free for a new handle. It closes for
// good each handle in left on that file, and waits for the work that still
// runs on it: a write, a backup or restore (db.DB.WithFileClosed), a load of
// the earlier session (see db.DB.CloseAndSettle), or its last auto-backup. A
// new handle must not open the file before: it would open the file that a
// restore replaces, or share the DuckDB instance of the old handle.
//
// It reports false when one is still busy at the time limit. A write that runs
// then keeps its open handle. Without one, the handle is closed for good all
// the same, so the next try is quick once the work ends.
//
// From here on, no backup of the file starts under the new handle. When the
// caller makes no new handle after all, it calls giveBack, and the file gets
// its backup.
func takeFile(path string, left []*leftFile) (giveBack func(), ok bool) {
	var taken []*leftFile
	giveBack = func() {
		for _, l := range taken {
			l.taken.Store(false)
		}
	}
	deadline := time.Now().Add(prevDrainTimeout)
	for _, l := range left {
		if !sameTarget(path, l.db.Path()) {
			continue
		}
		l.taken.Store(true) // before the wait: a backup that waits behind it must see it
		taken = append(taken, l)
		for runningWrites.on(l.db) {
			if time.Now().After(deadline) {
				giveBack()
				return giveBack, false
			}
			time.Sleep(5 * time.Millisecond)
		}
		if settled, err := l.db.CloseAndSettle(time.Until(deadline)); err != nil || !settled {
			giveBack()
			return giveBack, false
		}
	}
	return giveBack, true
}

// writeCount counts, for each handle, the write commands that run now. asWrite
// counts them.
type writeCount struct {
	mu sync.Mutex
	n  map[*db.DB]int
}

// runningWrites are the writes of all files that run now.
var runningWrites writeCount

// begin counts one more write on h, and returns the func that ends it.
func (c *writeCount) begin(h *db.DB) (end func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.n == nil {
		c.n = map[*db.DB]int{}
	}
	c.n[h]++
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.n[h]--; c.n[h] <= 0 {
			delete(c.n, h)
		}
	}
}

// on reports whether a write runs on h.
func (c *writeCount) on(h *db.DB) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.n[h] > 0
}
