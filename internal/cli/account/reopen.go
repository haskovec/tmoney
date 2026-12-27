package account

import (
	"context"
	"errors"
	"fmt"
	"io"

	accountdom "github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/spf13/cobra"
)

// accountReopenOptions are the inputs to `tmoney account reopen <name>`.
type accountReopenOptions struct {
	file string
	name string
}

// newAccountReopenCmd registers `tmoney account reopen <name>`. Reopening
// clears the account's close date and allows transactions again.
func newAccountReopenCmd() *cobra.Command {
	opts := &accountReopenOptions{}
	cmd := &cobra.Command{
		Use:          "reopen <name>",
		Short:        "Reopen a closed account",
		Long:         "Reopen a closed account, clearing its close date and allowing transactions again.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.name = args[0]
			return runAccountReopen(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	return cmd
}

// runAccountReopen reopens a closed account.
func runAccountReopen(ctx context.Context, opts *accountReopenOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	acct, err := svc.Account.GetByName(ctx, opts.name)
	if err != nil {
		return cmdutil.LookupError(err, "account %q", opts.name)
	}

	if err := svc.Account.Reopen(ctx, acct.ID); err != nil {
		if _, ok := errors.AsType[*accountdom.NotClosedError](err); ok {
			return fmt.Errorf("account %q is not closed", acct.Name)
		}
		return err
	}

	fmt.Fprintln(w, "Account reopened.")
	fmt.Fprintf(w, "  Name: %s\n", acct.Name)

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
