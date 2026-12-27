package investment

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	investmentdom "github.com/haskovec/tmoney/internal/investment"
	"github.com/spf13/cobra"
)

// investmentRebuildPositionsOptions are the inputs to `tmoney investment rebuild-positions`.
type investmentRebuildPositionsOptions struct {
	file    string
	account string // optional: restrict to one account
}

// newInvestmentRebuildPositionsCmd registers `tmoney investment rebuild-positions`.
// Recomputes investment_positions (or lot shares/closed for lot-tracking
// accounts) from the transaction ledger + junction records. Use this to
// recover from desynced state caused by aborted edits or older code that
// failed to reverse position updates correctly.
func newInvestmentRebuildPositionsCmd() *cobra.Command {
	opts := &investmentRebuildPositionsOptions{}
	cmd := &cobra.Command{
		Use:   "rebuild-positions",
		Short: "Recompute positions and lot shares from the transaction ledger",
		Long: "Recompute investment_positions (or lot shares/closed for " +
			"lot-tracking accounts) from the transaction ledger + lot " +
			"junction records. Use this to recover from desynced state. " +
			"If --account is omitted, every investment account is rebuilt. " +
			"In an account that tracks lots, a security with a corporate action " +
			"(split, merger, spin-off) is skipped. In an account that does not " +
			"track lots, the replay applies splits, mergers and spin-offs on " +
			"their dates; a security is skipped only when its rows do not agree " +
			"with a merger or spin-off of it (one recorded by an older version " +
			"changed shares that were not held on its date). Every other " +
			"security is still rebuilt.",
		Example: "  tmoney -f personal.tdb investment rebuild-positions\n" +
			"  tmoney -f personal.tdb investment rebuild-positions --account Brokerage",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runInvestmentRebuildPositions(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.account, "account", "", "Limit rebuild to a single investment account (default: all)")
	return cmd
}

// runInvestmentRebuildPositions runs the rebuild against one or every investment account.
func runInvestmentRebuildPositions(ctx context.Context, opts *investmentRebuildPositionsOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	if opts.account != "" {
		acct, err := svc.Account.GetByName(ctx, opts.account)
		if err != nil {
			return cmdutil.LookupError(err, "account %q", opts.account)
		}
		res, err := svc.Investment.RebuildPositions(ctx, acct.ID)
		if err != nil {
			return fmt.Errorf("rebuild failed: %w", err)
		}
		printRebuildResult(w, res)
		cmdutil.AutoBackupAfterModification(database, w, errW)
		return nil
	}

	accounts, err := svc.Account.List(ctx, false)
	if err != nil {
		return fmt.Errorf("failed to list accounts: %w", err)
	}
	processed := 0
	for _, acct := range accounts {
		if !acct.Type.IsInvestmentType() {
			continue
		}
		res, err := svc.Investment.RebuildPositions(ctx, acct.ID)
		if err != nil {
			if processed > 0 { // the accounts before this one are saved
				cmdutil.AutoBackupAfterModification(database, w, errW)
			}
			return fmt.Errorf("rebuild for %q failed: %w", acct.Name, err)
		}
		printRebuildResult(w, res)
		processed++
	}
	if processed == 0 {
		fmt.Fprintln(w, "No investment accounts found.")
		return nil
	}
	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}

// printRebuildResult writes a human-readable summary for one account's rebuild.
func printRebuildResult(w io.Writer, res *investmentdom.RebuildResult) {
	fmt.Fprintf(w, "%s: %d position(s) recomputed, %d lot(s) recomputed",
		res.AccountName, res.PositionsRecomputed, res.LotsRecomputed)
	if res.SkippedSecurities > 0 {
		fmt.Fprintf(w, ", %d corporate-action security(ies) skipped", res.SkippedSecurities)
	}
	fmt.Fprintln(w)
}
