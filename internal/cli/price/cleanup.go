package price

import (
	"context"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/investment"
	pricedom "github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// priceCleanupOptions are the inputs to `tmoney price cleanup`.
type priceCleanupOptions struct {
	file     string
	ticker   string
	isin     string
	name     string
	confirm  bool
	refetch  bool
	provider string
}

// cleanupCandidate pairs an income-only price with the security it belongs to.
type cleanupCandidate struct {
	sec  *security.Security
	item investment.IncomeOnlyPrice
}

// newPriceCleanupCmd registers `tmoney price cleanup`.
func newPriceCleanupCmd() *cobra.Command {
	opts := &priceCleanupOptions{}
	cmd := &cobra.Command{
		Use:   "cleanup",
		Short: "Remove legacy reinvest/fee-liquidation prices",
		Long: "Find transaction-sourced prices that are justified only by a reinvested " +
			"dividend or fee liquidation (no buy or sell on that date). Their per-share " +
			"value is total_amount÷rounded-shares, unreliable for tiny income events, and " +
			"the current policy no longer creates them. Prints a dry-run plan by default; " +
			"pass --confirm to apply. With --refetch, tickered securities are replaced by " +
			"the provider's close for that date instead of deleted (tickerless and hidden " +
			"securities, fetch failures and a date whose session can still close are left " +
			"in place). The rows are written " +
			"together: if one write fails, nothing changes. Limit to one security with --ticker / " +
			"--isin / --name. Run `tmoney db backup` first.",
		Example: "  tmoney price cleanup\n" +
			"  tmoney price cleanup --confirm\n" +
			"  tmoney price cleanup --refetch --confirm\n" +
			"  tmoney price cleanup --ticker VSIAX --refetch --confirm",
		Args:         cobra.NoArgs,
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			opts.file, _ = cmd.Flags().GetString("file")
			return runPriceCleanup(cmd.Context(), opts, cmd.OutOrStdout(), cmd.ErrOrStderr())
		},
	}
	cmd.Flags().StringVar(&opts.ticker, "ticker", "", "Limit to one security by ticker (or use --isin / --name; default: all securities)")
	cmd.Flags().BoolVar(&opts.confirm, "confirm", false, "Apply the cleanup (default: dry-run preview only)")
	cmd.Flags().BoolVar(&opts.refetch, "refetch", false, "Replace tickered prices with the provider's close for that date instead of deleting")
	cmd.Flags().StringVar(&opts.provider, "provider", "", "Price provider for --refetch (default: yahoo)")
	cmdutil.AddSecuritySelectorFlags(cmd, &opts.isin, &opts.name)
	return cmd
}

// runPriceCleanup gathers the income-only transaction prices and either prints
// the plan (dry-run) or applies it (--confirm), deleting or refetching each.
func runPriceCleanup(ctx context.Context, opts *priceCleanupOptions, w, errW io.Writer) error {
	if err := cmdutil.RequireFile(opts.file); err != nil {
		return err
	}

	database, svc, err := cmdutil.OpenForConfirm(ctx, opts.file, opts.confirm, errW)
	if err != nil {
		return err
	}
	defer database.Close()

	// Resolve the security set: one (when a selector is given) or all.
	var secs []*security.Security
	if opts.ticker != "" || opts.isin != "" || opts.name != "" {
		sec, err := svc.Security.Resolve(ctx, opts.ticker, opts.isin, opts.name)
		if err != nil {
			return err
		}
		secs = []*security.Security{sec}
	} else {
		secs, err = svc.Security.List(ctx, security.Filter{}) // include hidden — bad prices corrupt their valuation too
		if err != nil {
			return fmt.Errorf("failed to list securities: %w", err)
		}
	}

	var candidates []cleanupCandidate
	for _, sec := range secs {
		items, err := svc.Investment.ListIncomeOnlyTransactionPrices(ctx, sec.ID)
		if err != nil {
			return err
		}
		for _, it := range items {
			candidates = append(candidates, cleanupCandidate{sec: sec, item: it})
		}
	}

	if len(candidates) == 0 {
		fmt.Fprintln(w, "No income-only transaction prices found. Nothing to clean up.")
		return nil
	}

	if !opts.confirm {
		printCleanupPlan(w, candidates, opts.refetch)
		return nil
	}

	return applyCleanup(ctx, w, errW, database, svc, opts, candidates)
}

// printCleanupPlan writes the dry-run table describing what --confirm would do.
func printCleanupPlan(w io.Writer, candidates []cleanupCandidate, refetch bool) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKER\tDATE\tPRICE\tPLANNED ACTION")
	for _, c := range candidates {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n",
			cmdutil.SecurityRef(c.sec.Ticker, c.sec.Name),
			c.item.Price.Date.String(), cmdutil.FormatPerShare(c.item.Price.Price, c.sec.Currency),
			plannedAction(c, refetch))
	}
	_ = tw.Flush()

	fmt.Fprintf(w, "\n%d candidate(s). Re-run with --confirm to apply", len(candidates))
	if refetch {
		fmt.Fprint(w, " (--refetch replaces tickered prices with the provider close).")
	} else {
		fmt.Fprint(w, " (deletes them; add --refetch to replace tickered prices with the provider close instead).")
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Tip: run `tmoney db backup` first.")
}

// plannedAction describes, for the dry-run, what would happen to one candidate.
func plannedAction(c cleanupCandidate, refetch bool) string {
	if refetch {
		if reason := refetchRefusal(c); reason != "" {
			return "keep (" + reason + ")"
		}
		if !pricedom.SessionsOver(c.item.Price.Date, time.Now()) {
			return "refetch provider close (kept if its session has not closed)"
		}
		return "refetch provider close"
	}
	if c.item.Fallback != nil {
		return fmt.Sprintf("delete (falls back to %s @ %s)", cmdutil.FormatPerShare(c.item.Fallback.Price, c.sec.Currency), c.item.Fallback.Date.String())
	}
	return "delete (no prior price — leaves a gap)"
}

// cleanupResult is what the cleanup does with one candidate: the price that
// replaces the row (refetch only), or nil to delete it (or, on a refetch, to
// keep it), and the ACTION and DETAIL columns.
type cleanupResult struct {
	replacement    *pricedom.Price
	action, detail string
}

// applyCleanup executes the cleanup for every candidate and prints the outcome.
// It fetches each quote first, and then writes every row in one transaction, so
// a cleanup that fails changes nothing and prints no outcome.
func applyCleanup(ctx context.Context, w, errW io.Writer, database *db.DB, svc *app.Services, opts *priceCleanupOptions, candidates []cleanupCandidate) error {
	results := make([]cleanupResult, 0, len(candidates))
	var deleted, refetched, kept int
	if opts.refetch {
		providerName := opts.provider
		if providerName == "" {
			providerName = "yahoo"
		}
		registerPriceProviders(svc)
		provider, err := svc.Price.ProviderRegistry().Get(providerName)
		if err != nil {
			return err
		}
		var replacements []*pricedom.Price
		for _, c := range candidates {
			r := refetchOne(ctx, provider, c)
			if err := ctx.Err(); err != nil {
				return fmt.Errorf("refetch prices (nothing was changed): %w", err)
			}
			if r.replacement != nil {
				replacements = append(replacements, r.replacement)
			}
			results = append(results, r)
		}
		// Overwrite the existing rows in place (price + source) rather than
		// delete+add: the import upserts by (security, date), so it keeps each
		// row and avoids DuckDB's "Failed to delete all rows from index" error,
		// which can strike an individual row on a DELETE.
		if len(replacements) > 0 {
			if _, err := svc.Price.BulkImport(ctx, replacements, true); err != nil {
				return fmt.Errorf("replace prices (nothing was changed): %w", err)
			}
		}
		refetched = len(replacements)
		kept = len(candidates) - refetched
	} else {
		ids := make([]types.ID, 0, len(candidates))
		for _, c := range candidates {
			ids = append(ids, c.item.Price.ID)
			detail := "no prior price (gap)"
			if c.item.Fallback != nil {
				detail = fmt.Sprintf("falls back to %s @ %s", cmdutil.FormatPerShare(c.item.Fallback.Price, c.sec.Currency), c.item.Fallback.Date.String())
			}
			results = append(results, cleanupResult{action: "deleted", detail: detail})
		}
		if len(ids) > 0 {
			if err := svc.Price.DeletePrices(ctx, ids); err != nil {
				return fmt.Errorf("delete prices (nothing was changed): %w", err)
			}
		}
		deleted = len(ids)
	}

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "TICKER\tDATE\tOLD\tACTION\tDETAIL")
	for i, c := range candidates {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\n",
			cmdutil.SecurityRef(c.sec.Ticker, c.sec.Name), c.item.Price.Date.String(),
			cmdutil.FormatPerShare(c.item.Price.Price, c.sec.Currency), results[i].action, results[i].detail)
	}
	_ = tw.Flush()

	fmt.Fprintf(w, "\n%d deleted, %d refetched, %d kept\n", deleted, refetched, kept)
	if deleted+refetched > 0 {
		cmdutil.AutoBackupAfterModification(database, w, errW)
	}
	return nil
}

// refetchOne gets the provider's close for a candidate's date as the price that
// replaces it. It writes nothing. The candidate is kept if the security has no
// ticker or is hidden (a hidden security takes no new price), the fetch fails,
// the currency disagrees, the date's session can still close, or the quote is
// not a price that can be stored.
//
// The provider gives the close of an earlier session for a date with no closed
// session. When the date is over everywhere, it had no session (a weekend or a
// holiday), and that close is its price. Before that, a session of the date can
// still close, and the earlier close with the source api would keep `price
// update` from storing it. The row is kept then, and a later run replaces it.
func refetchOne(ctx context.Context, provider pricedom.Provider, c cleanupCandidate) cleanupResult {
	keep := func(detail string) cleanupResult { return cleanupResult{action: "kept", detail: detail} }
	if reason := refetchRefusal(c); reason != "" {
		return keep(reason)
	}
	quote, err := provider.FetchQuoteOn(ctx, c.sec.Ticker, c.item.Price.Date)
	if err != nil {
		return keep("fetch failed: " + err.Error())
	}
	if quote.Currency != "" && !strings.EqualFold(quote.Currency, c.sec.Currency) {
		return keep(fmt.Sprintf("currency mismatch (%s vs %s)", quote.Currency, c.sec.Currency))
	}
	if quote.Date.Before(c.item.Price.Date) && !pricedom.SessionsOver(c.item.Price.Date, time.Now()) {
		return keep(fmt.Sprintf("no close for this date yet (the last is of %s); run it again later", quote.Date))
	}
	p := pricedom.NewPrice(c.sec.ID, c.item.Price.Date, quote.Price, pricedom.SourceAPI)
	if errs := p.Validate(); errs.HasErrors() {
		return keep("invalid quote: " + errs.Error())
	}
	return cleanupResult{replacement: p, action: "refetched", detail: cmdutil.FormatPerShare(quote.Price, c.sec.Currency)}
}

// refetchRefusal says why a candidate cannot be refetched, or "" when it can.
func refetchRefusal(c cleanupCandidate) string {
	switch {
	case c.sec.Ticker == "":
		return "no ticker to refetch"
	case c.sec.Hidden:
		return "hidden security takes no new price"
	}
	return ""
}
