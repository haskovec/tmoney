package scheduled

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// scheduledSkipOptions are the inputs to `tmoney scheduled skip`.
type scheduledSkipOptions struct {
	file string
	id   string
}

// newScheduledSkipCmd registers `tmoney scheduled skip <id>`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command.
func newScheduledSkipCmd() *cobra.Command {
	opts := &scheduledSkipOptions{}
	cmd := &cobra.Command{
		Use:   "skip <id>",
		Short: "Skip a scheduled transaction's next occurrence",
		Long: "Advance a scheduled transaction, identified by its UUID (find it " +
			"with `tmoney scheduled list --show-ids`), to its next occurrence " +
			"without creating a real transaction for the current one. An " +
			"auto-post schedule does not post that occurrence first.",
		Example:      "  tmoney scheduled skip <id> --file personal.tdb",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.id = args[0]
			return runScheduledSkip(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	return cmd
}

// runScheduledSkip skips a scheduled transaction (advances to next date without posting).
func runScheduledSkip(ctx context.Context, opts *scheduledSkipOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	stID, err := types.ParseID(opts.id)
	if err != nil {
		return fmt.Errorf("invalid scheduled transaction ID: %w", err)
	}

	database, svc, err := cmdutil.OpenForScheduleWrite(ctx, opts.file, stID, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	st, err := svc.Scheduled.GetByID(ctx, stID)
	if err != nil {
		return cmdutil.LookupError(err, "scheduled transaction %s", opts.id)
	}

	oldNextDate := st.NextDate

	acct, err := svc.Account.GetByID(ctx, st.AccountID)
	if err != nil {
		return fmt.Errorf("failed to read the schedule's account: %w", err)
	}
	payeeName := "-"
	if st.HasPayee() {
		py, err := svc.Payee.GetByID(ctx, st.PayeeID.ID)
		if err != nil {
			return fmt.Errorf("failed to read the schedule's payee: %w", err)
		}
		payeeName = py.Name
	}

	if err := svc.Scheduled.Skip(ctx, stID); err != nil {
		return fmt.Errorf("failed to skip scheduled transaction: %w", err)
	}

	// Read back the schedule for its next date. The skip is already saved, so
	// a failed read is shown in the summary and does not fail the command.
	ctx = context.WithoutCancel(ctx) // the change is saved: finish the command
	stUpdated, readErr := svc.Scheduled.GetByID(ctx, stID)

	fmt.Fprintln(w, "Scheduled transaction skipped!")
	fmt.Fprintf(w, "  Account:     %s\n", acct.Name)
	if payeeName != "-" {
		fmt.Fprintf(w, "  Payee:       %s\n", payeeName)
	}
	fmt.Fprintf(w, "  Frequency:   %s\n", st.Frequency.DisplayName())
	fmt.Fprintf(w, "  Skipped:     %s\n", oldNextDate.String())
	printScheduleNext(w, stUpdated, readErr)

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
