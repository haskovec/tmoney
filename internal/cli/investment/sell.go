package investment

import (
	"context"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// investmentSellOptions are the inputs to `tmoney investment sell`.
type investmentSellOptions struct {
	file          string
	account       string
	ticker        string
	isin          string
	name          string
	shares        string
	amount        string
	pricePerShare string
	commission    string
	date          string
	memo          string
	lots          []string
}

// newInvestmentSellCmd registers `tmoney investment sell`. The database
// file is taken from the persistent `--file` / `-f` flag inherited from
// the root command. `--account` and `--shares` are required; identify the
// security with `--ticker`, `--isin`, or `--name`; at least one of
// `--amount` or `--price-per-share` must be supplied.
func newInvestmentSellCmd() *cobra.Command {
	opts := &investmentSellOptions{}
	cmd := &cobra.Command{
		Use:   "sell",
		Short: "Sell shares of a security in an investment account",
		Long: "Record a sell of shares in an investment account. " +
			"Supply either --amount (the proceeds after the commission) or " +
			"--price-per-share, or both. Cash is credited to the account: the " +
			"shares times the price, less the commission. An account that " +
			"tracks lots takes the shares first in, first out from the lots " +
			"open on the date; pass --lot to choose the lots.",
		Example: "  tmoney investment sell --account Brokerage --ticker AAPL --shares 5 --price-per-share 160\n" +
			"  tmoney investment sell --account Brokerage --ticker AAPL --shares 5 --amount 800 --commission 10",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runInvestmentSell(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.account, "account", "", "Investment account name (required)")
	cmd.Flags().StringVar(&opts.ticker, "ticker", "", "Security ticker (or use --isin / --name)")
	cmd.Flags().StringVar(&opts.shares, "shares", "", "Number of shares (required)")
	cmd.Flags().StringVar(&opts.amount, "amount", "", "Proceeds after the commission (alternative or in addition to --price-per-share)")
	cmd.Flags().StringVar(&opts.pricePerShare, "price-per-share", "", "Price per share")
	cmd.Flags().StringVar(&opts.commission, "commission", "", "Commission amount (default 0)")
	cmd.Flags().StringVar(&opts.date, "date", "", "Transaction date YYYY-MM-DD (default today)")
	cmd.Flags().StringVar(&opts.memo, "memo", "", "Free-form memo")
	addLotFlag(cmd, &opts.lots, lotFlagUsage)
	cmdutil.AddSecuritySelectorFlags(cmd, &opts.isin, &opts.name)
	_ = cmd.MarkFlagRequired("account")
	_ = cmd.MarkFlagRequired("shares")
	return cmd
}

// runInvestmentSell executes `tmoney investment sell`: sell shares of a
// security in an investment account.
func runInvestmentSell(ctx context.Context, opts *investmentSellOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}
	if opts.amount == "" && opts.pricePerShare == "" {
		return fmt.Errorf("--amount (total) and/or --price-per-share is required")
	}

	shares, err := types.NewQuantity(opts.shares)
	if err != nil {
		return fmt.Errorf("invalid --shares: %w", err)
	}

	var totalAmount *types.Money
	if opts.amount != "" {
		a, err := types.NewMoney(opts.amount)
		if err != nil {
			return fmt.Errorf("invalid --amount: %w", err)
		}
		totalAmount = &a
	}

	var pricePerShare *types.Money
	if opts.pricePerShare != "" {
		p, err := types.NewMoney(opts.pricePerShare)
		if err != nil {
			return fmt.Errorf("invalid --price-per-share: %w", err)
		}
		pricePerShare = &p
	}

	commission := types.ZeroMoney
	if opts.commission != "" {
		commission, err = types.NewMoney(opts.commission)
		if err != nil {
			return fmt.Errorf("invalid --commission: %w", err)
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

	database, svc, err := cmdutil.OpenForWrite(ctx, opts.file, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	acct, err := svc.Account.GetByName(ctx, opts.account)
	if err != nil {
		return cmdutil.LookupError(err, "account %q", opts.account)
	}

	sec, err := svc.Security.Resolve(ctx, opts.ticker, opts.isin, opts.name)
	if err != nil {
		return err
	}
	if sec.Hidden {
		return fmt.Errorf("security %q is hidden; unhide it first to create transactions", cmdutil.SecurityRef(sec.Ticker, sec.Name))
	}

	lotAllocations, err := parseLotFlags(opts.lots, shares)
	if err != nil {
		return err
	}

	txn, err := svc.Investment.Sell(ctx, acct.ID, sec.ID, date, shares, totalAmount, pricePerShare, commission, opts.memo, lotAllocations)
	if err != nil {
		return fmt.Errorf("failed to create sell transaction: %w", err)
	}

	fmt.Fprintln(w, "Sell transaction created successfully!")
	fmt.Fprintf(w, "  Account:  %s\n", acct.Name)
	fmt.Fprintf(w, "  Security: %s\n", cmdutil.SecurityDisplay(sec.Ticker, sec.Name))
	fmt.Fprintf(w, "  Date:     %s\n", date.String())
	fmt.Fprintf(w, "  Shares:   %s\n", shares.String())
	if txn.PricePerShare.Valid {
		fmt.Fprintf(w, "  Price:    %s\n", cmdutil.FormatPerShare(txn.PricePerShare.Money, acct.Currency))
	}
	if txn.Commission.Valid {
		fmt.Fprintf(w, "  Commission: %s\n", cmdutil.FormatMoney(txn.Commission.Money, acct.Currency))
	}
	fmt.Fprintf(w, "  Total:    %s\n", cmdutil.FormatMoney(txn.TotalAmount, acct.Currency))

	cmdutil.AutoBackupAfterModification(database, w, errW)
	return nil
}
