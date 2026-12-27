package db

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	tmoneydb "github.com/haskovec/tmoney/internal/db"
	"github.com/spf13/cobra"
)

// dbRestoreOptions are the inputs to `tmoney db restore <backup-path>`.
type dbRestoreOptions struct {
	file       string
	backupPath string
}

// newDBRestoreCmd registers `tmoney db restore <backup-path>`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command; the single positional argument is
// the path of the backup file to restore from.
func newDBRestoreCmd() *cobra.Command {
	opts := &dbRestoreOptions{}
	cmd := &cobra.Command{
		Use:   "restore <backup-path>",
		Short: "Restore the database from a backup file",
		Long: "Restore the TMoney database from the specified backup " +
			"file. A safety backup of the current state is created " +
			"first so the restore can be undone.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			backupPath, err := tmoneydb.ExpandHome(args[0])
			if err != nil {
				return err
			}
			opts.backupPath = backupPath
			return runDBRestore(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	return cmd
}

// runDBRestore restores the database from a backup file.
//
// It holds the gate of the file during the restore (see tmoneydb.HoldGate),
// so no other tmoney opens the file then. Restore itself refuses a file that
// another program has open.
func runDBRestore(ctx context.Context, opts *dbRestoreOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	release, err := tmoneydb.HoldGate(ctx, opts.file, tmoneydb.GateWait, cmdutil.WaitNotice(opts.file, errW))
	if err != nil {
		return fmt.Errorf("failed to restore: %w", err)
	}
	defer release()

	fmt.Fprintln(w, "Creating backup of current state...")

	safetyPath, err := backup.Restore(opts.file, opts.backupPath)
	if safetyPath != "" {
		fmt.Fprintf(w, "Backup created: %s\n", safetyPath)
	}
	if err != nil {
		return fmt.Errorf("failed to restore: %w", err)
	}

	cmdutil.MarkSaved(w)
	fmt.Fprintf(w, "\nRestoring from: %s\n", opts.backupPath)
	fmt.Fprintln(w, "Restore complete.")

	return nil
}
