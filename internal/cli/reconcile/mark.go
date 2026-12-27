package reconcile

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// reconcileMarkOptions are the inputs to `tmoney reconcile mark` and
// `tmoney reconcile unmark`.
type reconcileMarkOptions struct {
	file string
	ids  []string
}

// newReconcileMarkCmd registers `tmoney reconcile mark <id>...`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command.
func newReconcileMarkCmd() *cobra.Command {
	opts := &reconcileMarkOptions{}
	cmd := &cobra.Command{
		Use:   "mark <id>...",
		Short: "Mark transactions cleared for the active reconciliation",
		Long: "Mark one or more transactions cleared, for the active " +
			"reconciliation session of their account. The cleared status " +
			"is saved, and `reconcile finish` reconciles the cleared " +
			"transactions. All the transactions must be in one account, " +
			"dated on or before the statement date, and not void; if one " +
			"is refused, none is marked. A reconciled transaction is left " +
			"as it is. Reports the cleared total and the difference from " +
			"the statement balance.",
		Example:      "  tmoney reconcile mark <id1> <id2> --file personal.tdb",
		Args:         cobra.MinimumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.ids = args
			return runReconcileMark(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr(), true)
		},
	}
	return cmd
}

// newReconcileUnmarkCmd registers `tmoney reconcile unmark <id>...`.
func newReconcileUnmarkCmd() *cobra.Command {
	opts := &reconcileMarkOptions{}
	cmd := &cobra.Command{
		Use:   "unmark <id>...",
		Short: "Set marked transactions back to uncleared",
		Long: "Set one or more cleared transactions back to uncleared, for " +
			"the active reconciliation session of their account, so " +
			"`reconcile finish` does not reconcile them. It has the rules " +
			"of `reconcile mark`, and it also refuses a reconciled " +
			"transaction. Reports the cleared total and the difference from " +
			"the statement balance.",
		Example:      "  tmoney reconcile unmark <id1> --file personal.tdb",
		Args:         cobra.MinimumNArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.ids = args
			return runReconcileMark(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr(), false)
		},
	}
	return cmd
}

// runReconcileMark sets the rows cleared (mark) or uncleared (unmark). The
// account is the account of the first row; the service refuses a row of
// another account.
func runReconcileMark(ctx context.Context, opts *reconcileMarkOptions, w, errW io.Writer, mark bool) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	var txnIDs []types.ID
	for _, idStr := range opts.ids {
		id, err := types.ParseID(idStr)
		if err != nil {
			return fmt.Errorf("invalid transaction ID %q: %w", idStr, err)
		}
		txnIDs = append(txnIDs, id)
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	firstTxn, err := svc.Transaction.GetByID(ctx, txnIDs[0])
	if err != nil {
		return cmdutil.LookupError(err, "transaction %s", opts.ids[0])
	}
	account, err := svc.Account.GetByID(ctx, firstTxn.AccountID)
	if err != nil {
		return fmt.Errorf("failed to read the transaction's account: %w", err)
	}

	res, err := markRows(ctx, svc, account.ID, txnIDs, mark)
	if err != nil {
		if _, ok := errors.AsType[*reconciliation.NoActiveError](err); ok {
			return fmt.Errorf("no active reconciliation session for %s; use `tmoney reconcile start` first", account.Name)
		}
		if nf, ok := errors.AsType[*dberrors.NotFoundError](err); ok && nf.Entity == "transaction" {
			// A later ID that is not on file: the same message as for the
			// first ID, with the ID as the user typed it.
			return cmdutil.LookupError(err, "transaction %s", typedID(opts.ids, txnIDs, nf.ID))
		}
		return err
	}

	printMarkResult(w, res, account.Currency, mark)

	if res.Changed > 0 {
		cmdutil.AutoBackupAfterModification(database, w, errW)
	}
	return nil
}

// typedID gives the argument that the user typed for the ID id (the
// service names an ID in its canonical form), or id when no argument has it.
func typedID(args []string, ids []types.ID, id string) string {
	for i, parsed := range ids {
		if parsed.String() == id {
			return args[i]
		}
	}
	return id
}

func markRows(ctx context.Context, svc *app.Services, accountID types.ID, ids []types.ID, mark bool) (*reconciliation.MarkResult, error) {
	if mark {
		return svc.Reconciliation.MarkCleared(ctx, accountID, ids)
	}
	return svc.Reconciliation.UnmarkCleared(ctx, accountID, ids)
}
