package account

import (
	"context"
	"fmt"
	"io"

	accountdom "github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/spf13/cobra"
)

// accountShowOptions are the inputs to `tmoney account show <name>`.
type accountShowOptions struct {
	file string
	name string
}

// newAccountShowCmd registers `tmoney account show <name>`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command; the single positional argument is
// the account name.
func newAccountShowCmd() *cobra.Command {
	opts := &accountShowOptions{}
	cmd := &cobra.Command{
		Use:          "show <name>",
		Short:        "Show details for a single account",
		Long:         "Show full details and current balance for the account with the given name.",
		Args:         cobra.ExactArgs(1),
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			opts.name = args[0]
			return runAccountShow(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	return cmd
}

// runAccountShow shows detailed information for a specific account.
func runAccountShow(ctx context.Context, opts *accountShowOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForRead(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	acct, err := svc.Account.GetByName(ctx, opts.name)
	if err != nil {
		return cmdutil.LookupError(err, "account %q", opts.name)
	}

	bal, err := svc.Account.GetBalance(ctx, acct.ID)
	if err != nil {
		return fmt.Errorf("failed to get balance: %w", err)
	}
	figs, err := svc.Report.AccountFigures(ctx, []*accountdom.Account{acct})
	if err != nil {
		return fmt.Errorf("failed to get balance: %w", err)
	}

	printAccountDetails(w, acct, bal, figs[0])

	return figureErrors([]*accountdom.Account{acct}, figs)
}
