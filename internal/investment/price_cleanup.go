package investment

import (
	"context"
	"fmt"
	"sort"

	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// IncomeOnlyPrice is a source=transaction security price whose date carries a
// reinvest_dividend or fee_liquidation but no buy or sell — a price the
// buy/sell-only auto-price policy (see TransactionType.CreatesAutoPrice) would
// no longer create. The `price cleanup` command removes or refetches these
// legacy rows; their per-share value is total_amount÷rounded-shares, unreliable
// for tiny income events.
type IncomeOnlyPrice struct {
	// Price is the security_prices row to clean up.
	Price *price.Price
	// Fallback is the latest recorded price before Price.Date that is not itself
	// an income-only price — the price that would value the security on
	// Price.Date once the cleanup has deleted every income-only price. nil means
	// there is no such price, so deletion leaves a gap.
	Fallback *price.Price
}

// ListIncomeOnlyTransactionPrices returns, oldest first, the income-only
// transaction-sourced prices for one security: rows with source=transaction on
// a date that has a reinvest_dividend or fee_liquidation but no buy or sell.
// A buy or sell on the same date justifies the price (a real execution), so it
// is kept; corporate-action `exchange` and `transfer_shares` dates are likewise
// left alone — they are not income events. Used by the `price cleanup` command.
func (s *Service) ListIncomeOnlyTransactionPrices(ctx context.Context, securityID types.ID) ([]IncomeOnlyPrice, error) {
	history, err := s.priceRepo.GetPriceHistory(ctx, securityID, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to load price history for %s: %w", securityID, err)
	}
	txns, err := s.repo.ListBySecurity(ctx, securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to load transactions for %s: %w", securityID, err)
	}

	hasExecution := make(map[string]bool) // date string -> a buy/sell exists
	hasIncome := make(map[string]bool)    // date string -> a reinvest/fee-liq exists
	for _, t := range txns {
		switch t.Type {
		case TransactionTypeBuy, TransactionTypeSell:
			hasExecution[t.Date.String()] = true
		case TransactionTypeReinvestDividend, TransactionTypeFeeLiquidation:
			hasIncome[t.Date.String()] = true
		}
	}

	sort.SliceStable(history, func(i, j int) bool {
		return history[i].Date.Time().Before(history[j].Date.Time())
	})

	var out []IncomeOnlyPrice
	// The latest price so far that the cleanup keeps. Of two income-only prices
	// in a row, the first is deleted too, so the second cannot fall back to it.
	var fallback *price.Price
	for _, p := range history {
		d := p.Date.String()
		if p.Source != price.SourceTransaction || !hasIncome[d] || hasExecution[d] {
			fallback = p
			continue
		}
		out = append(out, IncomeOnlyPrice{Price: p, Fallback: fallback})
	}
	return out, nil
}
