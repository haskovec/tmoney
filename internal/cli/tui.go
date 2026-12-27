package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/tui"
)

// runTUI launches the interactive TUI mode for the given database file.
// Empty file means "use the last-opened file from config or the default
// location". errW gets the line that says it waits for the file.
func runTUI(ctx context.Context, file string, errW io.Writer) error {
	return launchTUI(ctx, file, "", errW)
}

// runTUIResume launches the TUI for a program resume (OSC 7577): the
// terminal runs the command that the TUI reported before the terminal closed,
// with resume as the --resume value (see tui/resume.go).
func runTUIResume(ctx context.Context, file, resume string, errW io.Writer) error {
	return launchTUI(ctx, file, resume, errW)
}

// resumeLockWait is how long a resume waits for the file while another
// process has it open. At a terminal restart, the tmoney that the terminal
// closed can still be in its shutdown; the spec also lets a terminal run a
// resume more than once. A var so tests can shorten it.
var resumeLockWait = 10 * time.Second

// lockRetryInterval is the pause between the opens of that wait. A var so
// tests can shorten it.
var lockRetryInterval = 200 * time.Millisecond

// launchTUI opens file and runs the TUI on it; resume is the --resume value,
// or "" for a normal start.
func launchTUI(ctx context.Context, file, resume string, errW io.Writer) error {
	cfg, err := config.Load()
	if err != nil {
		cfg = &config.Config{}
	}

	if file == "" {
		file = cfg.ResolveDefaultFile()
	}
	if file == "" {
		file = filepath.Join(db.DefaultDirectory(), "default.tdb")
	}
	// The file can come from the command line (a quoted "~" or "--file=~/x"
	// reach tmoney as typed) or from the config. The os calls below, the
	// folder that a new file gets and the recent files take the expanded
	// path; before, a "~/x.tdb" that did not exist made a folder "~" in the
	// working folder and a new, empty database in it.
	file, err = db.ExpandHome(file)
	if err != nil {
		return err
	}
	// db.Create adds ".tdb" to a name without it, so "tmoney ~/finances"
	// makes ~/finances.tdb. A name without ".tdb" that is not on file names
	// that file, as in File > New: before, a second "tmoney ~/finances" did
	// not find ~/finances, and the create of ~/finances.tdb failed with
	// "file already exists". A file on file without ".tdb" is opened as it is.
	if _, statErr := os.Stat(file); os.IsNotExist(statErr) && !strings.HasSuffix(file, db.FileExtension) {
		file += db.FileExtension
	}

	var database *db.DB
	if _, statErr := os.Stat(file); os.IsNotExist(statErr) {
		// A resume never creates a file. The file was moved, renamed or
		// deleted, or its volume is not mounted: an empty database at the old
		// path would show no data, and the quit backup would copy it.
		if resume != "" {
			return fmt.Errorf("cannot resume: %s does not exist", file)
		}
		dir := filepath.Dir(file)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("failed to create directory: %w", err)
		}

		database, err = db.Create(ctx, file)
		if err != nil {
			return fmt.Errorf("failed to create database: %w", err)
		}
	} else {
		wait := time.Duration(0)
		if resume != "" {
			wait = resumeLockWait
		}
		database, err = openWaitingForLock(ctx, file, wait, errW)
		if err != nil {
			return fmt.Errorf("failed to open database: %w", err)
		}
	}
	defer database.Close()

	// The recent files get the path of the file that is open, as File > New
	// and Open record it, so that the next start with no file opens it.
	cfg.AddRecentFile(database.Path())
	_ = cfg.Save()

	return runProgram(database, cfg, resume)
}

// runProgram is tui.Run. A var so tests can check the file that launchTUI
// opens without a terminal.
var runProgram = tui.Run

// openDatabase and lockedElsewhere are db.OpenWaiting and the check of a lock
// that another process holds; tests replace them. openDatabase waits up to
// db.GateWait for the gate of the file, and calls waiting once when that wait
// starts.
var (
	openDatabase = func(ctx context.Context, file string, waiting func()) (*db.DB, error) {
		return db.OpenWaiting(ctx, file, db.GateWait, waiting)
	}
	lockedElsewhere = func(path string, err error) bool {
		if db.IsLockedElsewhere(err) {
			return true
		}
		expanded, eerr := db.ExpandHome(path)
		if eerr != nil {
			return false
		}
		held, herr := db.HeldElsewhere(expanded)
		return herr == nil && held
	}
)

// openWaitingForLock opens file. While another process has it open, it tries
// again for up to wait, and says once on w that it waits. With wait 0 it
// tries once, as a normal start does.
//
// Each open also waits for the gate of the file while another tmoney closes
// it, or makes or restores a backup of it (see db.OpenWaiting). That wait
// says the same line, and only once for both waits. When the gate stays busy
// to its deadline, the error is final: the other tmoney did not finish in
// time, and a try again would wait as long.
func openWaitingForLock(ctx context.Context, file string, wait time.Duration, w io.Writer) (*db.DB, error) {
	deadline := time.Now().Add(wait)
	told := false
	tell := func() {
		if !told {
			_, _ = fmt.Fprintf(w, "Waiting for another tmoney to close %s...\n", file)
			told = true
		}
	}
	for {
		database, err := openDatabase(ctx, file, tell)
		if err == nil || wait <= 0 || !time.Now().Before(deadline) || errors.Is(err, db.ErrGateBusy) || !lockedElsewhere(file, err) {
			return database, err
		}
		tell()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(lockRetryInterval):
		}
	}
}
