package reconcile

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/spf13/cobra"
)

// reconcileFinishOptions are the inputs to `tmoney reconcile finish`.
type reconcileFinishOptions struct {
	file    string
	account string
	force   bool
}

// newReconcileFinishCmd registers `tmoney reconcile finish`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command.
func newReconcileFinishCmd() *cobra.Command {
	opts := &reconcileFinishOptions{}
	cmd := &cobra.Command{
		Use:   "finish",
		Short: "Finish the active reconciliation session for an account",
		Long: "Complete the active reconciliation session: reconciles " +
			"every cleared transaction dated on or before the statement " +
			"date and closes the session. Uncleared transactions stay " +
			"uncleared; use `tmoney reconcile mark` to mark transactions " +
			"cleared. Refuses to finish when the cleared total does not " +
			"match the statement balance unless --force is given.",
		Example:      "  tmoney reconcile finish --account Checking --file personal.tdb",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runReconcileFinish(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.account, "account", "", "Account name to finish reconciliation for (required)")
	cmd.Flags().BoolVar(&opts.force, "force", false, "Finish even if the cleared total differs from the statement balance")
	_ = cmd.MarkFlagRequired("account")
	return cmd
}

// runReconcileFinish completes the reconciliation for an account.
func runReconcileFinish(ctx context.Context, opts *reconcileFinishOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	account, err := svc.Account.GetByName(ctx, opts.account)
	if err != nil {
		return cmdutil.LookupError(err, "account %q", opts.account)
	}

	session, reconciled, err := svc.Reconciliation.FinishCleared(ctx, account.ID, opts.force)
	if err != nil {
		if _, ok := errors.AsType[*reconciliation.NoActiveError](err); ok {
			return fmt.Errorf("no active reconciliation session for %s", account.Name)
		}
		if diffErr, ok := errors.AsType[*reconciliation.DifferenceError](err); ok {
			return fmt.Errorf("cannot complete reconciliation. Difference: %s\nUse `tmoney reconcile mark` to mark more transactions cleared, `tmoney reconcile unmark` to take one out, or --force to complete anyway",
				cmdutil.FormatMoney(diffErr.Difference, account.Currency))
		}
		return fmt.Errorf("failed to finish reconciliation: %w", err)
	}

	fmt.Fprintf(w, "Reconciliation completed for %s\n", account.Name)
	fmt.Fprintf(w, "  Statement date:         %s\n", session.StatementDate.String())
	fmt.Fprintf(w, "  Transactions reconciled: %d\n", reconciled)
	fmt.Fprintf(w, "  Balance:                %s\n", cmdutil.FormatMoney(session.StatementBalance, account.Currency))

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
