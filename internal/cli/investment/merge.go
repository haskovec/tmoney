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

// investmentMergeOptions are the inputs to `tmoney investment merge`.
type investmentMergeOptions struct {
	file          string
	source        string
	target        string
	exchangeRatio string
	cashPerShare  string
	date          string
}

// newInvestmentMergeCmd registers `tmoney investment merge`. The
// database file is taken from the persistent `--file` / `-f` flag
// inherited from the root command. `--source`, `--target`, and
// `--exchange-ratio` are required.
func newInvestmentMergeCmd() *cobra.Command {
	opts := &investmentMergeOptions{}
	cmd := &cobra.Command{
		Use:   "merge",
		Short: "Apply a merger or acquisition between two securities",
		Long: "Apply a merger/acquisition: every share of the source " +
			"security is exchanged for `--exchange-ratio` shares of the " +
			"target security, optionally with cash consideration via " +
			"`--cash-per-share`. The merger applies to the shares held on " +
			"its date; a merger dated before a transaction that adds or " +
			"removes shares of the source is refused.",
		Example: "  tmoney investment merge --source AAPL --target GOOG --exchange-ratio 0.5\n" +
			"  tmoney investment merge --source AAPL --target GOOG --exchange-ratio 0.5 --cash-per-share 10.50",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runInvestmentMerge(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.source, "source", "", "Source security ticker or ID (required)")
	cmd.Flags().StringVar(&opts.target, "target", "", "Target security ticker or ID (required)")
	cmd.Flags().StringVar(&opts.exchangeRatio, "exchange-ratio", "", "Shares of target received per source share (required)")
	cmd.Flags().StringVar(&opts.cashPerShare, "cash-per-share", "", "Optional cash consideration per source share")
	cmd.Flags().StringVar(&opts.date, "date", "", "Effective date YYYY-MM-DD (default today)")
	_ = cmd.MarkFlagRequired("source")
	_ = cmd.MarkFlagRequired("target")
	_ = cmd.MarkFlagRequired("exchange-ratio")
	return cmd
}

// runInvestmentMerge executes `tmoney investment merge`: apply a merger or
// acquisition between two securities.
func runInvestmentMerge(ctx context.Context, opts *investmentMergeOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	ratio, err := investmentdom.ParseParamDecimal(opts.exchangeRatio)
	if err != nil {
		return fmt.Errorf("invalid --exchange-ratio: %w", err)
	}

	var cashPerShare investmentdom.ParamDecimal
	if opts.cashPerShare != "" {
		cashPerShare, err = investmentdom.ParseParamDecimal(opts.cashPerShare)
		if err != nil {
			return fmt.Errorf("invalid --cash-per-share: %w", err)
		}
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

	params := investmentdom.MergerParams{
		ExchangeRatio: ratio,
		CashPerShare:  cashPerShare,
	}

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	sourceSec, err := svc.Security.GetByTickerOrID(ctx, opts.source)
	if err != nil {
		return cmdutil.LookupError(err, "source security %q", opts.source)
	}
	if sourceSec.Hidden {
		return fmt.Errorf("source security %q is hidden; unhide it first to apply corporate actions", opts.source)
	}

	targetSec, err := svc.Security.GetByTickerOrID(ctx, opts.target)
	if err != nil {
		return cmdutil.LookupError(err, "target security %q", opts.target)
	}
	if targetSec.Hidden {
		return fmt.Errorf("target security %q is hidden; unhide it first to apply corporate actions", opts.target)
	}

	action, err := svc.CorporateAction.Merger(ctx, sourceSec.ID, targetSec.ID, date, params)
	if err != nil {
		return fmt.Errorf("failed to apply merger: %w", err)
	}

	fmt.Fprintln(w, "Merger applied successfully!")
	fmt.Fprintf(w, "  Source:   %s (%s)\n", sourceSec.Ticker, sourceSec.Name)
	fmt.Fprintf(w, "  Target:   %s (%s)\n", targetSec.Ticker, targetSec.Name)
	fmt.Fprintf(w, "  Date:     %s\n", date.String())
	fmt.Fprintf(w, "  Exchange Ratio: %s\n", opts.exchangeRatio)
	if params.HasCashConsideration() {
		fmt.Fprintf(w, "  Cash/Share: $%s\n", types.NewMoneyFromDecimal(cashPerShare.Decimal()).PerShareString())
	}
	fmt.Fprintf(w, "  Action ID: %s\n", action.ID.String())

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
