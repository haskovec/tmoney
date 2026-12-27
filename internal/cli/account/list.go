package account

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/spf13/cobra"
)

// accountListOptions are the inputs to `tmoney account list`.
type accountListOptions struct {
	file          string
	includeClosed bool
}

// newAccountListCmd registers `tmoney account list`. The database
// file is taken from the persistent `--file` / `-f` flag inherited
// from the root command.
func newAccountListCmd() *cobra.Command {
	opts := &accountListOptions{}
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List accounts",
		Long: "List accounts in the TMoney database. By default only " +
			"active accounts are shown; pass `--include-closed` to " +
			"include closed accounts.",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runAccountList(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().BoolVar(&opts.includeClosed, "include-closed", false, "Include closed accounts in the listing")
	return cmd
}

// runAccountList lists accounts from the database.
func runAccountList(ctx context.Context, opts *accountListOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForRead(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	accounts, err := svc.Account.List(ctx, !opts.includeClosed)
	if err != nil {
		return fmt.Errorf("failed to list accounts: %w", err)
	}

	figs, err := svc.Report.AccountFigures(ctx, accounts)
	if err != nil {
		return fmt.Errorf("failed to get balances: %w", err)
	}

	printAccountsTable(w, accounts, figs)

	return figureErrors(accounts, figs)
}
