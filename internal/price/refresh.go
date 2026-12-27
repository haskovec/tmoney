package price

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// RefreshOutcome labels the per-security result of a RefreshPrices run.
type RefreshOutcome string

const (
	OutcomeUpdated         RefreshOutcome = "updated"
	OutcomeUpToDate        RefreshOutcome = "up_to_date"
	OutcomeSkippedHidden   RefreshOutcome = "skipped_hidden"
	OutcomeSkippedNoTicker RefreshOutcome = "skipped_no_ticker"
	OutcomeSkippedCurrency RefreshOutcome = "skipped_currency_mismatch"
	OutcomeFailed          RefreshOutcome = "failed"
)

// RefreshEntry is the per-security outcome of a RefreshPrices call.
// Date and Price are populated for OutcomeUpdated and OutcomeUpToDate.
// Error is populated for OutcomeFailed.
// Note carries human-readable detail (e.g., "USD vs EUR" for currency
// mismatches, security name for no-ticker skips).
type RefreshEntry struct {
	Ticker  string
	Outcome RefreshOutcome
	Date    types.Date
	Price   types.Money
	Error   error
	Note    string
}

// RefreshResult aggregates the outcomes of a RefreshPrices call.
type RefreshResult struct {
	Entries []RefreshEntry
}

// CountByOutcome returns counts grouped by outcome.
func (r *RefreshResult) CountByOutcome() map[RefreshOutcome]int {
	counts := make(map[RefreshOutcome]int)
	for _, e := range r.Entries {
		counts[e.Outcome]++
	}
	return counts
}

// HasFailures reports whether any entry failed.
func (r *RefreshResult) HasFailures() bool {
	for _, e := range r.Entries {
		if e.Outcome == OutcomeFailed {
			return true
		}
	}
	return false
}

// SetRefreshSleep sets the polite delay between consecutive provider
// requests during RefreshPrices. Defaults to 200ms; pass 0 to disable
// (used in tests).
func (s *Service) SetRefreshSleep(d time.Duration) {
	s.refreshSleep = d
}

// RefreshPrices fetches the latest closed-session price from the named
// provider for each visible security with a ticker, and stores it as an
// API price when the security has no price on the quote's date. A price
// already on that date, from any source, is left as it is: a manual or
// import price is the user's, a transaction price is an execution, and an
// API price is the same closed session.
//
// If tickers is empty, all visible securities are refreshed. If tickers
// is non-empty, only matching securities are refreshed (case-insensitive).
//
// Per-security failures are recorded in the result and do not abort the
// run. The fatal errors are unknown providers, database listing failures and
// a cancel of ctx. A cancel stops the run, also in a request or in the delay
// between two of them. The prices stored before it stay, and the result has
// the outcomes up to it.
func (s *Service) RefreshPrices(ctx context.Context, providerName string, tickers []string) (*RefreshResult, error) {
	provider, err := s.registry.Get(providerName)
	if err != nil {
		return nil, err
	}

	securities, err := s.secRepo.List(ctx, security.Filter{})
	if cerr := ctx.Err(); err != nil && cerr != nil { // the driver can give a cancel as another error
		return nil, refreshStopped(cerr)
	}
	if err != nil {
		return nil, fmt.Errorf("list securities: %w", err)
	}

	tickerFilter := normalizeTickerFilter(tickers)
	result := &RefreshResult{}
	fetchCount := 0

	for _, sec := range securities {
		if tickerFilter != nil && !tickerFilter[strings.ToUpper(sec.Ticker)] {
			continue
		}
		if sec.Ticker == "" {
			result.Entries = append(result.Entries, RefreshEntry{
				Outcome: OutcomeSkippedNoTicker,
				Note:    sec.Name,
			})
			continue
		}
		if sec.Hidden {
			result.Entries = append(result.Entries, RefreshEntry{
				Ticker:  sec.Ticker,
				Outcome: OutcomeSkippedHidden,
			})
			continue
		}

		// Polite delay between provider requests.
		delay := s.refreshSleep
		if fetchCount == 0 {
			delay = 0
		}
		fetchCount++
		if err := pause(ctx, delay); err != nil {
			return result, refreshStopped(err)
		}

		entry := s.refreshOne(ctx, provider, sec)
		if err := ctx.Err(); err != nil && entry.Outcome == OutcomeFailed {
			return result, refreshStopped(err)
		}
		result.Entries = append(result.Entries, entry)
	}
	return result, nil
}

// refreshStopped is the error of a refresh that the cancel err stopped.
func refreshStopped(err error) error {
	return fmt.Errorf("price refresh stopped; the prices stored before that are kept: %w", err)
}

// pause waits for d, or returns the error of ctx when ctx is cancelled first.
func pause(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// refreshOne fetches the price of sec and stores it, as RefreshPrices says.
func (s *Service) refreshOne(ctx context.Context, provider Provider, sec *security.Security) RefreshEntry {
	failed := func(err error) RefreshEntry {
		return RefreshEntry{Ticker: sec.Ticker, Outcome: OutcomeFailed, Error: err}
	}
	quote, err := provider.FetchQuote(ctx, sec.Ticker)
	if err != nil {
		return failed(err)
	}
	if quote.Currency != "" && !strings.EqualFold(quote.Currency, sec.Currency) {
		return RefreshEntry{
			Ticker:  sec.Ticker,
			Outcome: OutcomeSkippedCurrency,
			Note:    fmt.Sprintf("provider %s vs security %s", quote.Currency, sec.Currency),
		}
	}

	var entry RefreshEntry
	// One transaction for the check and the write: WithTx keeps every other
	// write out, and the undo of an action that runs now needs that (see
	// recordChanges in internal/undo). The request above is not in it.
	err = s.db.WithTx(ctx, func(tx db.Queryer) error {
		var err error
		entry, err = storeQuote(ctx, s.repo.WithTx(tx), sec, quote)
		return err
	})
	if err != nil {
		return failed(err)
	}
	return entry
}

// storeQuote stores quote, unless a price is already on file for its date.
func storeQuote(ctx context.Context, repo *Repository, sec *security.Security, quote *Quote) (RefreshEntry, error) {
	// Read the date of the quote itself: the newest price on file can be dated
	// after the quote (a trade today, while the quote is yesterday's close),
	// and the write below goes to the quote's date.
	existing, err := repo.GetBySecurityAndDate(ctx, sec.ID, quote.Date)
	if err == nil {
		return RefreshEntry{
			Ticker:  sec.Ticker,
			Outcome: OutcomeUpToDate,
			Date:    quote.Date,
			Price:   existing.Price,
		}, nil
	}
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		return RefreshEntry{}, fmt.Errorf("check existing price: %w", err)
	}

	priceRecord := NewPrice(sec.ID, quote.Date, quote.Price, SourceAPI)
	if errs := priceRecord.Validate(); errs.HasErrors() {
		return RefreshEntry{}, fmt.Errorf("invalid quote: %s", errs.Error())
	}
	if err := repo.Create(ctx, priceRecord); err != nil {
		return RefreshEntry{}, fmt.Errorf("save price: %w", err)
	}
	return RefreshEntry{
		Ticker:  sec.Ticker,
		Outcome: OutcomeUpdated,
		Date:    quote.Date,
		Price:   quote.Price,
	}, nil
}

// normalizeTickerFilter returns a case-insensitive set of tickers, or nil
// if the input is empty (meaning "no filter — all securities").
func normalizeTickerFilter(tickers []string) map[string]bool {
	if len(tickers) == 0 {
		return nil
	}
	set := make(map[string]bool, len(tickers))
	for _, t := range tickers {
		t = strings.ToUpper(strings.TrimSpace(t))
		if t != "" {
			set[t] = true
		}
	}
	if len(set) == 0 {
		return nil
	}
	return set
}
