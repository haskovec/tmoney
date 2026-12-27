package cmdutil

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// The open of a command says what the command does with the file. A command
// that only reads calls OpenForRead, and a command that writes data calls
// OpenForWrite. A command that writes only with --confirm calls
// OpenForConfirm, and a command that acts on one schedule calls
// OpenForScheduleWrite. A command that must read the file to know whether it
// writes calls OpenForDecision. There is no plain open, so a new command must
// choose (TestGuard_CommandsOpenForWhatTheyDo checks the choice).
//
// A cancel of ctx (Ctrl-C) ends the open with the error of ctx, also when it
// comes during the repairs or the auto-post. What the auto-post saved before
// it stays, and gets its auto-backup (BackupAutoPosted).
//
// Each func here prints its notices and warnings on errW, the stderr of the
// command (cobra's cmd.ErrOrStderr).

// OpenForRead opens the file for a command that only reads. It does not
// auto-post, and says so when schedules are due (NoticeAutoPostDue).
func OpenForRead(ctx context.Context, file string, errW io.Writer) (*db.DB, *app.Services, error) {
	database, svc, err := openPrepared(ctx, file, errW)
	if err != nil {
		return nil, nil, err
	}
	NoticeAutoPostDue(ctx, svc, errW)
	return unlessCancelled(ctx, database, svc)
}

// OpenForWrite opens the file for a command that writes data. It auto-posts
// the due schedules (AutoPost).
func OpenForWrite(ctx context.Context, file string, errW io.Writer) (*db.DB, *app.Services, error) {
	database, svc, err := openPrepared(ctx, file, errW)
	if err != nil {
		return nil, nil, err
	}
	AutoPost(ctx, database, svc, errW)
	return unlessCancelled(ctx, database, svc)
}

// unlessCancelled returns the open database and its services, or closes it and
// returns the error of ctx when ctx is cancelled.
func unlessCancelled(ctx context.Context, database *db.DB, svc *app.Services) (*db.DB, *app.Services, error) {
	if err := ctx.Err(); err != nil {
		_ = database.Close()
		return nil, nil, err
	}
	return database, svc, nil
}

// OpenForConfirm opens the file for a command that writes only with --confirm
// and else shows a preview.
func OpenForConfirm(ctx context.Context, file string, confirm bool, errW io.Writer) (*db.DB, *app.Services, error) {
	if confirm {
		return OpenForWrite(ctx, file, errW)
	}
	return OpenForRead(ctx, file, errW)
}

// OpenForScheduleWrite is OpenForWrite for a command that posts, skips, edits
// or deletes the schedule with the given ID. The auto-post leaves out that
// schedule, so the command acts on the occurrence that is due now (see
// scheduled.Service.AutoPostExcept).
func OpenForScheduleWrite(ctx context.Context, file string, id types.ID, errW io.Writer) (*db.DB, *app.Services, error) {
	database, svc, err := openPrepared(ctx, file, errW)
	if err != nil {
		return nil, nil, err
	}
	autoPost(ctx, database, func() (*scheduled.AutoPostSummary, error) { return svc.Scheduled.AutoPostExcept(ctx, id) }, errW)
	return unlessCancelled(ctx, database, svc)
}

// OpenForDecision opens the file for a command that must read it to know
// whether it writes. It does not auto-post. When the command decides, it calls
// NoticeAutoPostDue if it only shows a preview, or AutoPost before its write.
// The auto-post can add rows, so the command reads again after it.
func OpenForDecision(ctx context.Context, file string, errW io.Writer) (*db.DB, *app.Services, error) {
	return openPrepared(ctx, file, errW)
}

// NoticeAutoPostDue says in one line on errW how many schedules are due to
// auto-post: the figures of a command that only reads do not count them yet. A
// failure to count them is a warning, and the command still runs.
func NoticeAutoPostDue(ctx context.Context, svc *app.Services, errW io.Writer) {
	count, err := svc.Scheduled.CountAutoPostDue(ctx)
	switch {
	case count == 1:
		fmt.Fprintln(errW, "1 schedule is due to auto-post")
	case count > 1:
		fmt.Fprintf(errW, "%d schedules are due to auto-post\n", count)
	}
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(errW, "warning: check for schedules due to auto-post failed: %v\n", err)
	}
}

// AutoPost auto-posts the due schedules for a command that writes, and prints
// on errW how many transactions it posted. An auto-post in which some
// schedules fail prints both the summary of the others and a warning, and the
// command still runs.
func AutoPost(ctx context.Context, database *db.DB, svc *app.Services, errW io.Writer) {
	autoPost(ctx, database, func() (*scheduled.AutoPostSummary, error) {
		return svc.Scheduled.AutoPost(ctx)
	}, errW)
}

// autoPost runs post, shows its result, and records that the database needs an
// auto-backup (autoPosted). A cancel of ctx is no warning: it ends the command.
func autoPost(ctx context.Context, database *db.DB, post func() (*scheduled.AutoPostSummary, error), errW io.Writer) {
	// A schedule that fails does not stop the others, so a failure can come
	// with a summary of what did post: show both.
	summary, err := post()
	if summary != nil && summary.PostedCount > 0 {
		autoPosted.Store(database, database.Path())
		fmt.Fprintf(errW, "Auto-posted %d scheduled transaction(s)\n", summary.PostedCount)
	}
	if err != nil && ctx.Err() == nil {
		fmt.Fprintf(errW, "warning: auto-post of scheduled transactions failed: %v\n", err)
	}
}

// openPrepared opens the database and creates all services via the shared
// registry. It also does a best-effort update of the recent files in the
// config, and runs the open-time repairs (app.Services.Prepare). A failed
// repair is printed to errW as a warning, and the command still runs.
//
// While another tmoney closes the file, or makes or restores a backup of it,
// the open waits up to db.GateWait for it (see db.OpenWaiting), and says so
// once on errW. A tmoney that has the file open fails the open at once.
func openPrepared(ctx context.Context, file string, errW io.Writer) (*db.DB, *app.Services, error) {
	database, err := db.OpenWaiting(ctx, file, db.GateWait, WaitNotice(file, errW))
	if err != nil {
		return nil, nil, fmt.Errorf("failed to open database: %w", err)
	}

	// Best-effort update recent files, with the path of the file that is
	// open, as launchTUI and the TUI's File > New and Open record it.
	if cfg, err := config.Load(); err == nil {
		cfg.AddRecentFile(database.Path())
		_ = cfg.Save()
	}

	svc := app.NewServices(database)

	// Run the open-time repairs. A failure is shown, not fatal: failing here
	// would also lock the user out of the commands that fix it
	// (`investment rebuild-positions`, backup, export), and writes do not
	// depend on these repairs. Printing it means no command hides it.
	if err := svc.Prepare(ctx); err != nil && ctx.Err() == nil {
		fmt.Fprintf(errW, "warning: startup repair failed: %v\n", err)
	}

	return unlessCancelled(ctx, database, svc)
}

// WaitNotice returns the waiting func of a CLI command's wait for the gate
// of file (see db.OpenWaiting and db.HoldGate). It tells the user on errW
// that the command waits for another tmoney, so that a wait of some seconds
// does not look like a hang.
func WaitNotice(file string, errW io.Writer) func() {
	return func() {
		fmt.Fprintf(errW, "Waiting for another tmoney to finish with %s...\n", file)
	}
}

// AutoBackupAfterModification creates an auto-backup after a data-modifying CLI
// command. It closes the database first, waits for a heal in flight, and
// copies the file while it holds the gate of the file (see
// db.DB.CloseAndSettleWith), so no other tmoney opens the file before the copy
// ends. Call it as the command's last database action; the deferred Close is
// then a no-op.
//
// It also records in the output w that the change is saved (MarkSaved).
func AutoBackupAfterModification(database *db.DB, w, errW io.Writer) {
	MarkSaved(w)
	autoBackup(database, errW)
}

// autoBackup makes the auto-backup of AutoBackupAfterModification.
func autoBackup(database *db.DB, errW io.Writer) {
	autoPosted.Delete(database)
	// Best-effort: don't fail the CLI command if the close or backup fails, and
	// skip the backup while a heal could still open the file under the copy.
	ran, err := database.CloseAndSettleWith(db.SettleTimeout, func(path string) error {
		_, err := createAutoBackup(path)
		return err
	})
	switch {
	case !ran && err != nil:
		fmt.Fprintf(errW, "warning: auto-backup skipped: %v\n", err)
	case !ran:
		fmt.Fprintf(errW, "warning: auto-backup skipped: the database was still busy\n")
	case err != nil:
		fmt.Fprintf(errW, "warning: auto-backup failed: %v\n", err)
	}
}

// autoPosted holds the databases that a command auto-posted to and that have
// no auto-backup yet: *db.DB to its path.
var autoPosted sync.Map

// BackupAutoPosted makes the auto-backup of a command that auto-posted to file
// and then failed or found nothing to do: the posted rows
// are on file, but the command did not call AutoBackupAfterModification. The
// root command calls it at the end of each command. It does nothing when the
// command auto-posted nothing, or when the command made its backup.
//
// The command has closed the database by then. Another tmoney can open the
// file before this takes the gate; the backup is then refused, with a warning.
func BackupAutoPosted(file string, errW io.Writer) {
	autoPosted.Range(func(database, posted any) bool {
		if posted == file {
			autoBackup(database.(*db.DB), errW)
		}
		return true
	})
}

// createAutoBackup is backup.CreateAutoBackup. Tests replace it to look at
// the file from another process during the copy, and to make it fail.
var createAutoBackup = backup.CreateAutoBackup

// RequireFile returns the standard error when no database file was supplied via
// the persistent --file flag. It folds the identical guard repeated across
// every data-touching command; callers do:
//
//	if err := cmdutil.RequireFile(opts.file); err != nil {
//		return err
//	}
func RequireFile(file string) error {
	if file == "" {
		return errors.New("--file is required to specify a database")
	}
	return nil
}
