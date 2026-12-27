package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// A File > Open kept the file before open until the next switch: another
// tmoney could not open it, and it got no auto-backup, although the quit
// backed up only the file that was open then. These tests cover the release
// of a file that the App left (letGoOfFile).

// twoFiles returns an App that left the first file for the second one.
func twoFiles(t *testing.T) (a *App, first *db.DB) {
	t.Helper()
	shortenLetGo(t)
	first, _ = dbtest.NewFile(t, "fictional-a.tdb")
	a = NewApp(first, &config.Config{})
	closeAll(t, a)
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	if len(a.left) != 1 || a.left[0].db != first {
		t.Fatalf("a.left = %v after the switch, want the first file", a.left)
	}
	return a, first
}

// released returns the message of cmd, a letGoOfFile that must end soon.
func released(t *testing.T, cmd tea.Cmd) fileReleasedMsg {
	t.Helper()
	got := make(chan tea.Msg, 1)
	go func() { got <- cmd() }()
	select {
	case msg := <-got:
		return msg.(fileReleasedMsg)
	case <-time.After(30 * time.Second):
		t.Fatal("the file was not let go")
		return fileReleasedMsg{}
	}
}

// failBackups makes createAutoBackup return err and count its calls.
func failBackups(t *testing.T, err error) *int {
	t.Helper()
	calls, saved := 0, createAutoBackup
	createAutoBackup = func(string) (string, error) { calls++; return "", err }
	t.Cleanup(func() { createAutoBackup = saved })
	return &calls
}

// The command of the switch itself (File > Open, as Update returns it) lets
// the file go: another process opens it, and its backup has the last change.
func TestSwitchLetsTheFileGoWithABackup(t *testing.T) {
	shortenLetGo(t)
	first, path := dbtest.NewFile(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	if err := first.SetMetadata(t.Context(), "fictional_state", "last change"); err != nil {
		t.Fatal(err)
	}
	second, _ := dbtest.NewFile(t, "fictional-b.tdb")
	_, cmd := a.Update(fileDialogSavedMsg{db: second, path: second.Path()})
	if word := dbtest.OpenElsewhere(t, path); word != "locked" {
		t.Fatalf("before the release, an open in another process: %s, want locked", word)
	}

	found := false
	for _, msg := range runBatch(cmd) {
		if m, ok := msg.(fileReleasedMsg); ok {
			found = true
			a.Update(m)
		}
	}
	if !found {
		t.Fatal("the switch returned no command that lets the file go")
	}
	if a.err != nil || len(a.left) != 0 {
		t.Errorf("after the release: err = %v, a.left = %v; want none", a.err, a.left)
	}
	if word := dbtest.OpenElsewhere(t, path); word != "opened" {
		t.Errorf("after the release, an open in another process: %s, want opened", word)
	}
	backups, err := backup.ListBackups(path)
	if err != nil || len(backups) != 1 || backups[0].Type != backup.BackupTypeAuto {
		t.Fatalf("backups = %v (%v), want one auto-backup", backups, err)
	}
	copied, err := db.Open(t.Context(), backups[0].Path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = copied.Close() }()
	if got, err := copied.GetMetadata(t.Context(), "fictional_state"); err != nil || got != "last change" {
		t.Errorf("the backup shows fictional_state = %q (%v), want the last change", got, err)
	}
}

// A write of the file that still prepares (a price refresh reads the network
// first) must land: the release waits for it. A
// write can also give a batch: its commands start after the write returns.
func TestReleaseWaitsForAWriteThatHasNotReachedTheDatabase(t *testing.T) {
	a, first := twoFiles(t)
	started, proceed := make(chan struct{}), make(chan struct{})
	write := asWrite(fileOf{db: first}, func(_ context.Context) tea.Msg {
		close(started)
		<-proceed
		return tea.BatchMsg{func() tea.Msg { return first.SetMetadata(t.Context(), "fictional_state", "late") }}
	})
	wrote := make(chan tea.Msg, 1)
	go func() {
		for _, cmd := range write().(tea.BatchMsg) {
			wrote <- cmd()
		}
	}()
	<-started

	got := make(chan tea.Msg, 1)
	go func() { got <- letGoOfFile(a.left[0])() }()
	select {
	case msg := <-got:
		t.Fatalf("the file was let go under a write: %#v", msg)
	case <-time.After(10 * writesQuiet):
	}
	close(proceed)
	if err, _ := (<-wrote).(error); err != nil {
		t.Errorf("the write failed: %v", err)
	}
	a.Update(<-got)
	if n := backupFiles(t, first.Path()); n != 1 || len(a.left) != 0 {
		t.Errorf("%d backups, a.left = %v; want 1 and none", n, a.left)
	}
}

// A write that Update started just before the switch can start to run just
// after it. So the file stays open for writesQuiet, also when no write runs.
func TestReleaseWaitsForTheQuietTime(t *testing.T) {
	a, _ := twoFiles(t)
	failBackups(t, nil)       // no backup, so only the wait takes time
	writesQuiet = time.Second // twoFiles restores it
	start := time.Now()
	msg := released(t, letGoOfFile(a.left[0]))
	if waited := time.Since(start); waited < writesQuiet || !msg.done {
		t.Errorf("the file was let go (%v) after %v, want at least %v", msg.done, waited, writesQuiet)
	}
}

// An undo, a redo and a price refresh are writes too. The refresh reads the
// network for each ticker, so it is the longest one.
func TestUndoRedoAndRefreshCountAsWrites(t *testing.T) {
	d := dbtest.New(t)
	a := NewApp(d, &config.Config{})
	running := false
	probe := func() { running = runningWrites.on(d) }
	if err := a.undoManager.Execute(t.Context(), &probeCommand{run: probe}); err != nil {
		t.Fatal(err)
	}
	if err := security.NewRepository(d).Create(t.Context(), security.NewSecurity("FICT", "Fictional Inc.", security.TypeStock)); err != nil {
		t.Fatal(err)
	}
	a.services.Price.ProviderRegistry().Register(&probeProvider{run: probe})
	for _, w := range []struct {
		name string
		cmd  tea.Cmd
	}{{"undo", a.performUndo()}, {"redo", a.performRedo()}, {"price refresh", a.refreshPricesCmd()}} {
		running = false
		if msg := w.cmd(); !running {
			t.Errorf("no write was counted during the %s (%#v)", w.name, msg)
		}
	}
	if runningWrites.on(d) {
		t.Error("a write is counted after all of them ended")
	}
}

// probeProvider is a price provider that calls run at each quote.
type probeProvider struct {
	fakeRefreshProvider
	run func()
}

func (p *probeProvider) FetchQuote(ctx context.Context, ticker string) (*price.Quote, error) {
	p.run()
	return p.fakeRefreshProvider.FetchQuote(ctx, ticker)
}

func (p *probeProvider) FetchQuoteOn(ctx context.Context, ticker string, _ types.Date) (*price.Quote, error) {
	return p.FetchQuote(ctx, ticker)
}

// probeCommand is an undo command that calls run each time it runs.
type probeCommand struct{ run func() }

func (c *probeCommand) Execute(_ context.Context) error { c.run(); return nil }
func (c *probeCommand) Undo(_ context.Context) error    { c.run(); return nil }
func (*probeCommand) Description() string               { return "fictional" }

// The failure of the backup shows, and it is not tried again: also the quit
// makes no second one.
func TestAFailedBackupOfALeftFileShows(t *testing.T) {
	a, _ := twoFiles(t)
	calls := failBackups(t, errors.New("fictional disk full"))
	left := a.left[0]
	msg := released(t, letGoOfFile(left))
	if _, cmd := a.Update(msg); cmd != nil || len(a.left) != 0 {
		t.Errorf("the file stays in the list: %v", a.left)
	}
	for _, want := range []string{"fictional-a.tdb", "no longer open", "fictional disk full"} {
		if a.err == nil || !strings.Contains(a.err.Error(), want) {
			t.Errorf("a.err = %v, want %q in it", a.err, want)
		}
	}
	if done, err := left.release(time.Second); !done || err != nil || *calls != 1 {
		t.Errorf("a second release = %v, %v after %d backups; want done with no second backup", done, err, *calls)
	}
}

// The file can be open again when the failure arrives: File > Open waited for
// the backup. A close that failed is no failed backup; the next try makes it.
func TestTheFailureOfALeftFileSaysWhatFailed(t *testing.T) {
	a, first := twoFiles(t)
	left, failure := a.left[0], errors.New("fictional failure")
	a.Update(fileReleasedMsg{file: left, err: failure})
	if want := "the close of fictional-a.tdb, which is no longer open, failed: fictional failure"; a.err == nil || a.err.Error() != want {
		t.Errorf("a.err = %v, want %q", a.err, want)
	}
	switchTo(t, a, first.Path())
	a.Update(fileReleasedMsg{file: left, done: true, err: failure})
	if want := "the auto-backup of fictional-a.tdb failed: fictional failure"; a.err == nil || a.err.Error() != want {
		t.Errorf("a.err = %v, want %q", a.err, want)
	}
}

// A load that holds the file past the wait: the file stays in the list, and is
// asked again after a pause. It is backed up when the load ends.
func TestAHeldFileIsAskedAgain(t *testing.T) {
	a, first := twoFiles(t)
	rows, err := first.Conn().QueryContext(t.Context(), `SELECT key FROM _metadata`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	if done, err := a.left[0].release(50 * time.Millisecond); done || err != nil {
		t.Fatalf("release under a read = %v, %v; want not done", done, err)
	}
	asked := time.Now()
	_, again := a.Update(fileReleasedMsg{file: a.left[0]})
	if again == nil || len(a.left) != 1 {
		t.Fatalf("a file that did not let go is not asked again (a.left = %v)", a.left)
	}
	_ = rows.Close()
	msg := released(t, again)
	if waited := time.Since(asked); waited < releaseRetryDelay {
		t.Errorf("asked again after %v, want a pause of %v", waited, releaseRetryDelay)
	}
	a.Update(msg)
	if n := backupFiles(t, first.Path()); n != 1 || len(a.left) != 0 {
		t.Errorf("%d backups, a.left = %v; want 1 and none", n, a.left)
	}
	if _, cmd := a.Update(fileReleasedMsg{file: msg.file}); cmd != nil {
		t.Error("a report on a file that is not in the list asked again")
	}
}

// The user switches back before the file was let go: the new handle opens,
// and the late release makes no backup under it, now or later.
func TestSwitchBackBeforeTheRelease(t *testing.T) {
	a, first := twoFiles(t)
	calls := failBackups(t, nil)
	old := a.left[0]
	switchTo(t, a, first.Path())
	for _, l := range a.left {
		if l == old {
			t.Error("the file that is open again is still in the list")
		}
	}
	msg := released(t, letGoOfFile(old))
	if _, cmd := a.Update(msg); cmd != nil || *calls != 0 {
		t.Errorf("the late release made %d backups and a command %v; want none", *calls, cmd != nil)
	}
	if err := a.db.SetMetadata(t.Context(), "fictional_state", "again"); err != nil {
		t.Errorf("the file that is open again does not work: %v", err)
	}
}

// A switch back while the backup is written waits for its end.
func TestSwitchBackWaitsForTheBackup(t *testing.T) {
	a, first := twoFiles(t)
	saved := createAutoBackup
	inFn, proceed := make(chan struct{}), make(chan struct{})
	createAutoBackup = func(p string) (string, error) { close(inFn); <-proceed; return saved(p) }
	t.Cleanup(func() { createAutoBackup = saved })
	got, opened := make(chan tea.Msg, 1), make(chan tea.Msg, 1)
	release := letGoOfFile(a.left[0])
	go func() { got <- release() }()
	<-inFn
	open := a.submitOpenFile(first.Path())
	go func() { opened <- open() }()
	select {
	case msg := <-opened:
		t.Errorf("the file opened under its backup: %#v", msg)
		close(proceed)
		return
	case <-time.After(300 * time.Millisecond):
	}
	close(proceed)
	a.Update(<-opened)
	a.Update(<-got)
	if a.err != nil || !sameFile(a.db.Path(), first.Path()) {
		t.Errorf("err = %v, open file %s; want %s open again", a.err, a.db.Path(), first.Path())
	}
	if n := backupFiles(t, first.Path()); n != 1 {
		t.Errorf("%d backups, want 1", n)
	}
}

// An open that takes the file and then fails gives it back: the file still
// gets its backup.
func TestAFailedSwitchBackStillLeavesABackup(t *testing.T) {
	a, first := twoFiles(t)
	path := first.Path()
	giveBack, ok := takeFile(path, a.leftFiles())
	if !ok {
		t.Fatal("takeFile did not get the file")
	}
	msg := released(t, letGoOfFile(a.left[0]))
	if msg.done || backupFiles(t, path) != 0 {
		t.Fatalf("a release while an open has the file = %+v, want not done and no backup", msg)
	}
	giveBack()
	_, again := a.Update(msg)
	if again == nil {
		t.Fatal("the file is not asked again")
	}
	a.Update(released(t, again))
	if n := backupFiles(t, path); n != 1 || len(a.left) != 0 {
		t.Errorf("%d backups, a.left = %v; want 1 and none", n, a.left)
	}
}

// Each failed File > Open and New gives the file back.
func TestFailedFileOperationsGiveTheFileBack(t *testing.T) {
	for name, submit := range map[string]func(a *App, path string) tea.Cmd{
		"open":           (*App).submitOpenFile,
		"new":            (*App).submitNewFile,
		"new, no folder": (*App).submitNewFile,
	} {
		t.Run(name, func(t *testing.T) {
			a, first := twoFiles(t)
			path := first.Path()
			_ = first.Close()
			if err := os.Remove(path); err != nil {
				t.Fatal(err)
			}
			if name == "new, no folder" { // a link to nothing: no file, and MkdirAll fails
				dir := filepath.Dir(path)
				if err := os.RemoveAll(dir); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(filepath.Join(t.TempDir(), "gone"), dir); err != nil {
					t.Skipf("needs a symlink: %v", err)
				}
			}
			if name == "new" { // no Create can make a file in this folder
				if runtime.GOOS == "windows" || os.Geteuid() == 0 {
					t.Skip("needs a folder that this user cannot write in")
				}
				dir := filepath.Dir(path)
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			}
			msg := submit(a, path)()
			if _, ok := msg.(fileOpFailedMsg); !ok {
				t.Fatalf("the operation = %#v, want a failure", msg)
			}
			if a.left[0].taken.Load() {
				t.Error("the failed operation kept the file, so it gets no backup")
			}
		})
	}
}

// A write that runs on the file: a switch back says "try again" after its
// wait, and the write still lands. The open closed the handle under it.
func TestSwitchBackKeepsARunningWrite(t *testing.T) {
	saved := prevDrainTimeout
	prevDrainTimeout = 100 * time.Millisecond
	t.Cleanup(func() { prevDrainTimeout = saved })
	a, first := twoFiles(t)
	end := runningWrites.begin(first)
	msg := a.submitOpenFile(first.Path())()
	if failed, ok := msg.(fileOpFailedMsg); !ok || !strings.Contains(failed.err.Error(), "try again") {
		t.Fatalf("File > Open under a write = %#v, want try again", msg)
	}
	a.Update(msg)
	if err := first.SetMetadata(t.Context(), "fictional_state", "late"); err != nil {
		t.Errorf("the write was lost: %v", err)
	}
	end()
	switchTo(t, a, first.Path())
	if got, _ := a.db.GetMetadata(t.Context(), "fictional_state"); got != "late" {
		t.Errorf("fictional_state = %q, want the late write", got)
	}
}

// The open after a restore leaves the closed handle of the rows before. The
// restore made a safety backup, and a backup here would copy the open file.
func TestReopenAfterARestoreMakesNoBackup(t *testing.T) {
	first, bk := restoreFixture(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	calls := failBackups(t, nil)
	_, reopen := a.Update(restoreFile(first, bk, backup.Restore))
	saved := false
	for _, msg := range runBatch(reopen) {
		if m, ok := msg.(fileDialogSavedMsg); ok {
			saved = true
			_, cmd := a.Update(m)
			runBatch(cmd)
		}
	}
	if !saved || len(a.left) != 0 || *calls != 0 {
		t.Errorf("reopened = %v, a.left = %v, %d auto-backups; want the file open again, none left and no backup", saved, a.left, *calls)
	}
}

// A restore of a file that ends after the switch: the file is a copy of a
// backup, so its release makes no other one.
func TestALeftFileThatARestoreReplacedGetsNoBackup(t *testing.T) {
	shortenLetGo(t)
	first, bk := restoreFixture(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	if msg := restoreFile(first, bk, backup.Restore); !isRestoreConfirmed(msg) {
		t.Fatalf("restore = %#v", msg)
	}
	calls := failBackups(t, nil)
	msg := released(t, letGoOfFile(a.left[0]))
	if !msg.done || *calls != 0 {
		t.Errorf("release = %+v with %d backups, want done and none", msg, *calls)
	}
}

// A quit right after a switch backs up both files, once each.
func TestQuitBacksUpAFileThatIsNotLetGoYet(t *testing.T) {
	a, first := twoFiles(t)
	second := a.db.Path()
	a.shutdown()
	for _, path := range []string{first.Path(), second} {
		if n := backupFiles(t, path); n != 1 {
			t.Errorf("%s has %d backups after the quit, want 1", path, n)
		}
	}
}

// A change or a backup of the first file that starts after two switches, and
// before the file closes, succeeds. The second switch closed the file at once,
// so it failed.
func TestAWriteOfALeftFileLandsUntilTheFileCloses(t *testing.T) {
	first, path := dbtest.NewFile(t, "fictional-a.tdb")
	acct := newAccountIn(t, first)
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	selectAccount(t, a, acct)
	cmds := []tea.Cmd{
		a.createSecurity("FICT", "Fictional Index Fund", "", security.TypeETF, security.AssetClassLargeCapStock, "USD", ""),
		a.deleteSelectedAccount(),
		a.createManualBackupCmd(),
	}
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	switchTo(t, a, closedFile(t, "fictional-c.tdb"))
	for _, cmd := range cmds {
		deliver(a, cmd)
	}
	if a.err != nil {
		t.Errorf("a write of A failed: %v", a.err)
	}
	if sec, err := security.NewService(security.NewRepository(first), first).GetByTicker(t.Context(), "FICT", ""); err != nil || sec == nil {
		t.Errorf("the new security is not in A: %v, %v", sec, err)
	}
	if got, err := account.NewRepository(first).GetByID(t.Context(), acct.ID); err == nil && got != nil {
		t.Error("the deleted account is still in A")
	}
	if n := backupFiles(t, path); n != 1 {
		t.Errorf("A has %d backups, want the 1 that the user asked for", n)
	}
}
