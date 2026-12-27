package investment

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	investmentdom "github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// investmentSplitOptions are the inputs to `tmoney investment split`.
type investmentSplitOptions struct {
	file   string
	ticker string
	isin   string
	name   string
	ratio  string
	date   string
}

// newInvestmentSplitCmd registers `tmoney investment split`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command. `--ratio` is required; identify the
// security with `--ticker`, `--isin`, or `--name`.
func newInvestmentSplitCmd() *cobra.Command {
	opts := &investmentSplitOptions{}
	cmd := &cobra.Command{
		Use:   "split",
		Short: "Apply a stock split or reverse split to a security",
		Long: "Apply a stock split (e.g. 4:1) or reverse split (e.g. 1:10) " +
			"to a security. It changes the shares held on its date: the lots " +
			"open then and, in an account that does not track lots, the " +
			"position, rebuilt from the ledger with every recorded split. A " +
			"row dated after the split is in the units after it. A split " +
			"dated before a later sale is refused when the sale took shares " +
			"from a lot that the split changes, or when a later row would be " +
			"short of shares.",
		Example: "  tmoney investment split --ticker AAPL --ratio 4:1\n" +
			"  tmoney investment split --ticker AAPL --ratio 1:10 --date 2025-01-15",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runInvestmentSplit(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.ticker, "ticker", "", "Security ticker (or use --isin / --name)")
	cmd.Flags().StringVar(&opts.ratio, "ratio", "", "Split ratio N:D, e.g. 4:1 forward or 1:10 reverse (required)")
	cmd.Flags().StringVar(&opts.date, "date", "", "Effective date YYYY-MM-DD (default today)")
	cmdutil.AddSecuritySelectorFlags(cmd, &opts.isin, &opts.name)
	_ = cmd.MarkFlagRequired("ratio")
	return cmd
}

// runInvestmentSplit executes `tmoney investment split`: apply a stock
// split or reverse split to a security.
func runInvestmentSplit(ctx context.Context, opts *investmentSplitOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	params, err := investmentdom.ParseSplitRatio(opts.ratio)
	if err != nil {
		return fmt.Errorf("invalid --ratio: %w", err)
	}

	var date types.Date
	if opts.date != "" {
		date, err = types.ParseDate(opts.date)
		if err != nil {
			return fmt.Errorf("invalid --date: %w", err)
		}
	} else {
		date = types.Today()
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	sec, err := svc.Security.Resolve(ctx, opts.ticker, opts.isin, opts.name)
	if err != nil {
		return err
	}
	if sec.Hidden {
		return fmt.Errorf("security %q is hidden; unhide it first to apply corporate actions", cmdutil.SecurityRef(sec.Ticker, sec.Name))
	}

	action, err := svc.CorporateAction.Split(ctx, sec.ID, date, *params)
	if err != nil {
		return fmt.Errorf("failed to apply stock split: %w", err)
	}

	fmt.Fprintln(w, "Stock split applied successfully!")
	fmt.Fprintf(w, "  Security: %s\n", cmdutil.SecurityDisplay(sec.Ticker, sec.Name))
	fmt.Fprintf(w, "  Date:     %s\n", date.String())
	fmt.Fprintf(w, "  Ratio:    %s\n", params.RatioString())
	fmt.Fprintf(w, "  Action ID: %s\n", action.ID.String())

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
