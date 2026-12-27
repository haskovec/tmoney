package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/haskovec/tmoney/internal/cli/account"
	"github.com/haskovec/tmoney/internal/cli/category"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/cli/db"
	"github.com/haskovec/tmoney/internal/cli/investment"
	"github.com/haskovec/tmoney/internal/cli/loan"
	"github.com/haskovec/tmoney/internal/cli/payee"
	"github.com/haskovec/tmoney/internal/cli/price"
	"github.com/haskovec/tmoney/internal/cli/reconcile"
	"github.com/haskovec/tmoney/internal/cli/report"
	"github.com/haskovec/tmoney/internal/cli/scheduled"
	"github.com/haskovec/tmoney/internal/cli/security"
	"github.com/haskovec/tmoney/internal/cli/theme"
	"github.com/haskovec/tmoney/internal/cli/transaction"
	"github.com/haskovec/tmoney/internal/cli/transfer"
	"github.com/spf13/cobra"
)

// Cobra runs only the persistent pre-run hook nearest to the command, unless
// EnableTraverseRunHooks is set: then it runs the hook of each command from
// the root down to it. The root's hook expands --file (expandFileFlag), so a
// persistent hook that a subcommand gets must not take its place: with this
// set, the subcommand's hook runs after the root's. No command has a
// persistent post-run hook, so that part of the setting changes nothing.
// It is set once here, not in newRootCmd, because it is a package variable
// that tests reading it from many goroutines must not see written.
func init() {
	cobra.EnableTraverseRunHooks = true
}

// tuiLauncher launches the bubbletea TUI for the given file path
// (empty file means "use the last-opened file from config or the
// default location"). Overridden in tests.
var tuiLauncher = runTUI

// resumeLauncher launches the TUI for a program resume: the file and the
// hidden --resume value of the command that the TUI reported to the terminal
// (see tui/resume.go). Overridden in tests.
var resumeLauncher = runTUIResume

// SwapTUILauncher replaces the TUI launcher with fn and returns a restore
// func that puts the original back. It is the exported seam tests use to
// intercept TUI launches; noun subpackages drive it through their own
// external `_test` packages instead of poking the unexported tuiLauncher
// var directly. Calls nest correctly: each call captures the launcher in
// effect at call time, so deferred restores unwind in LIFO order. It changes
// a global, so a test that calls it must not call t.Parallel
// (TestGuard_LauncherSwapsAreNotParallel).
func SwapTUILauncher(fn func(string) error) (restore func()) {
	orig := tuiLauncher
	tuiLauncher = func(_ context.Context, file string, _ io.Writer) error { return fn(file) }
	return func() {
		tuiLauncher = orig
	}
}

// Execute is the entry point used by main.go. It dispatches to the
// Cobra root command for all invocations.
//
// Ctrl-C cancels the context of a command. The TUI has its own signals.
func Execute() error {
	return execute(context.Background(), os.Args[1:], os.Stdout, os.Stderr, cancelOnInterrupt)
}

// cancelOnInterrupt returns a context that the first Ctrl-C cancels. The
// second Ctrl-C ends the process, for a command that does not stop. A process
// that ignores Ctrl-C (a job that a script starts in the background) still
// ignores it.
func cancelOnInterrupt(ctx context.Context) (context.Context, context.CancelFunc) {
	if signal.Ignored(os.Interrupt) {
		return context.WithCancel(ctx)
	}
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt)
	context.AfterFunc(ctx, stop)
	return ctx, stop
}

// ExecuteWith builds the root command, runs it with args, and writes
// output to stdout/stderr. It is the exported entry point that lets tests
// in noun subpackages drive the full CLI by argv without reaching into the
// unexported command tree.
//
// A command that auto-posted when it opened the file, and then failed or
// changed nothing, gets its auto-backup here (cmdutil.BackupAutoPosted). The
// error stays that of the command.
//
// A command whose output failed (a full disk) fails too, also when it saved
// its change: the error then says so (cmdutil.OutputError).
//
// A command whose context is cancelled (Ctrl-C) always fails, with an
// *InterruptedError, also when its work was done before the cancel.
func ExecuteWith(args []string, stdout, stderr io.Writer) error {
	return execute(context.Background(), args, stdout, stderr, context.WithCancel)
}

// execute is ExecuteWith in the context that cancelable makes for a command.
// The TUI runs in ctx.
func execute(ctx context.Context, args []string, stdout, stderr io.Writer, cancelable func(context.Context) (context.Context, context.CancelFunc)) error {
	cmd := newRootCmd()
	cmd.SetArgs(args)
	if target, _, err := cmd.Find(args); err == nil && target != cmd {
		var stop context.CancelFunc
		ctx, stop = cancelable(ctx)
		defer stop()
	}
	out := cmdutil.NewOutput(stdout)
	cmd.SetOut(out)
	cmd.SetErr(stderr)
	err := cmd.ExecuteContext(ctx)
	file, _ := cmd.PersistentFlags().GetString("file") // expanded by expandFileFlag
	cmdutil.BackupAutoPosted(file, stderr)
	err = out.Finish(err)
	if ctx.Err() != nil {
		return &InterruptedError{Saved: out.Saved(), Err: err}
	}
	return err
}

// InterruptedError says that the user stopped a command with Ctrl-C.
type InterruptedError struct {
	Saved bool  // the command saved a change
	Err   error // the error of the command, or nil when it finished its work
}

func (e *InterruptedError) Error() string {
	switch {
	case e.Err != nil && e.Err.Error() != context.Canceled.Error():
		return fmt.Sprintf("interrupted: %v", e.Err)
	case e.Saved:
		return "interrupted, but the change is saved. Do not run the command again"
	default:
		return "interrupted"
	}
}

func (e *InterruptedError) Unwrap() error { return e.Err }

// exitBrokenPipe is the exit code of a process that SIGPIPE ended, as a shell
// reports it.
const exitBrokenPipe = 128 + int(syscall.SIGPIPE)

// exitInterrupted is the exit code of a command that Ctrl-C stopped, as a
// shell reports it.
const exitInterrupted = 128 + int(syscall.SIGINT)

// Exit prints the error of Execute on stderr and returns the exit code of the
// process. A command that only read and whose reader went away
// (`tmoney report net-worth | head -1`) ends with no message, as other
// programs do.
func Exit(err error, stderr io.Writer) int {
	if err == nil {
		return 0
	}
	if _, ok := errors.AsType[*InterruptedError](err); ok {
		fmt.Fprintf(stderr, "Error: %v\n", err)
		return exitInterrupted
	}
	if outErr, ok := errors.AsType[*cmdutil.OutputError](err); ok && !outErr.Saved && errors.Is(err, syscall.EPIPE) {
		return exitBrokenPipe
	}
	fmt.Fprintf(stderr, "Error: %v\n", err)
	return 1
}

func newRootCmd() *cobra.Command {
	var fileFlag, resumeFlag string

	cmd := &cobra.Command{
		Use:   "tmoney [file]",
		Short: "Personal finance management in your terminal",
		Long: "TMoney is a keyboard-driven personal finance manager. " +
			"Run with no arguments to launch the TUI, or use a subcommand " +
			"for scripted operations.",
		Example: "  tmoney                          Launch TUI with last opened file\n" +
			"  tmoney finances.tdb             Launch TUI with the given file\n" +
			"  tmoney --file=finances.tdb      Same as above\n" +
			"  tmoney version                  Print version information",
		Args:          cobra.MaximumNArgs(1),
		SilenceUsage:  true,
		SilenceErrors: true,
		// It runs before each command, also one that has a persistent hook
		// of its own (see the init of this file).
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			if cmd.HasParent() { // not the TUI: it must end when its output is gone
				cmdutil.KeepRunningOnBrokenPipe(cmd.OutOrStdout())
			}
			return expandFileFlag(cmd)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			file := fileFlag
			if file == "" && len(args) > 0 {
				file = args[0]
			}
			if resumeFlag != "" {
				return resumeLauncher(cmd.Context(), file, resumeFlag, cmd.ErrOrStderr())
			}
			return tuiLauncher(cmd.Context(), file, cmd.ErrOrStderr())
		},
	}
	cmd.PersistentFlags().StringVarP(&fileFlag, "file", "f", "", "Database file path")
	// --resume is the screen of a program resume (OSC 7577): the terminal
	// runs the command that the TUI reported, after the terminal restarts.
	// It is hidden, and it must stay: a terminal can run the report of an
	// older tmoney after an upgrade, and an unknown flag would fail it.
	cmd.Flags().StringVar(&resumeFlag, "resume", "", "Screen to open (set by a terminal that resumes tmoney)")
	_ = cmd.Flags().MarkHidden("resume")
	cmd.AddCommand(newVersionCmd())
	cmd.AddCommand(theme.NewCmd())
	cmd.AddCommand(db.NewCmd())
	cmd.AddCommand(account.NewCmd())
	cmd.AddCommand(category.NewCmd())
	cmd.AddCommand(payee.NewCmd())
	cmd.AddCommand(transaction.NewCmd())
	cmd.AddCommand(transfer.NewCmd())
	cmd.AddCommand(scheduled.NewCmd())
	cmd.AddCommand(reconcile.NewCmd())
	cmd.AddCommand(security.NewCmd())
	cmd.AddCommand(price.NewCmd())
	cmd.AddCommand(investment.NewCmd())
	cmd.AddCommand(loan.NewCmd())
	cmd.AddCommand(newImportCmd())
	cmd.AddCommand(newExportCmd())
	cmd.AddCommand(report.NewCmd())
	return cmd
}
