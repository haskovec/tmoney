package investment

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// Assembling the holdings list an account valuation is built from.
//
// Which source answers depends on the account: a lot-tracked account sums its
// open lots, a position-only account reads its running position, and the
// holdings view answers when it can. Pricing and total-return enrichment are
// layered on top of whichever one ran.

// getHoldings builds holdings for an account based on its tracking mode.
// When the holdings repository is available, it uses the portfolio_holdings
// database view for better performance. Otherwise falls back to manual computation.
//
// When opts.IncludeClosed is true, after the open-position list is built
// the function appends one synthesized Holding per ever-held security that
// is no longer held (Shares == 0, IsClosed = true, total-return components
// enriched from the ledger).
func (b *accountBook) getHoldings(ctx context.Context, asOf types.Date, opts ValuationOptions) ([]Holding, error) {
	var (
		holdings []Holding
		err      error
	)
	switch {
	// The portfolio_holdings view lists active accounts only. A closed account
	// can still hold shares (closed before the close rule refused that, or
	// restored closed by undo), so its holdings come from its own lots or
	// positions, by the view's rule, rather than silently from nothing.
	case b.svc.holdingsRepo != nil && b.acct.Active:
		holdings, err = b.getHoldingsFromView(ctx, asOf)
	case b.acct.TrackLots:
		holdings, err = b.getHoldingsFromLots(ctx, asOf)
	default:
		holdings, err = b.getHoldingsFromPositions(ctx, asOf)
	}
	if err != nil {
		return nil, err
	}
	if !opts.IncludeClosed {
		return holdings, nil
	}
	return b.appendClosedHoldings(ctx, holdings)
}

// appendClosedHoldings synthesizes a Holding row for every security the
// account has ever held but no longer holds, and appends those rows to the
// supplied open-position slice. The closed rows have zero shares / cost
// basis / market value but their total-return components are populated by
// the same enrichment helper used for open positions, so they show
// realized gain, dividends received, fees paid, and total cost deployed.
func (b *accountBook) appendClosedHoldings(ctx context.Context, open []Holding) ([]Holding, error) {
	everHeld := b.everHeld()
	if len(everHeld) == 0 {
		return open, nil
	}
	openSet := make(map[types.ID]struct{}, len(open))
	for _, h := range open {
		openSet[h.SecurityID] = struct{}{}
	}
	out := open
	for _, secID := range everHeld {
		if _, ok := openSet[secID]; ok {
			continue
		}
		h := Holding{
			SecurityID: secID,
			Shares:     types.ZeroQuantity,
			IsClosed:   true,
		}
		if err := b.enrichHoldingTotalReturn(ctx, &h); err != nil {
			return nil, fmt.Errorf("enrich closed holding %s: %w", secID, err)
		}
		out = append(out, h)
	}
	return out, nil
}

// getHoldingsFromView builds holdings using the portfolio_holdings database view.
// The view handles both lot-tracking and non-lot-tracking accounts, returning
// pre-aggregated shares and cost basis. Pricing is enriched on top.
func (b *accountBook) getHoldingsFromView(ctx context.Context, asOf types.Date) ([]Holding, error) {
	viewHoldings, err := b.svc.holdingsRepo.ListByAccount(ctx, b.acct.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to query holdings view: %w", err)
	}

	secIDs := make([]types.ID, len(viewHoldings))
	for i, vh := range viewHoldings {
		secIDs[i] = vh.SecurityID
	}
	quotes, err := b.latestPrices(ctx, secIDs, asOf)
	if err != nil {
		return nil, err
	}

	holdings := make([]Holding, 0, len(viewHoldings))
	for _, vh := range viewHoldings {
		quote := quotes[vh.SecurityID]
		costBasis := vh.TotalCostBasis

		// Compute average cost per share
		avgCost := costBasis.Quo(vh.TotalShares.Decimal())

		var marketValue types.Money
		if quote.ok {
			marketValue = quote.price.Mul(vh.TotalShares.Decimal())
		} else {
			marketValue = costBasis
		}

		gainLoss := marketValue.Sub(costBasis)

		h := Holding{
			SecurityID:   vh.SecurityID,
			Shares:       vh.TotalShares,
			AvgCost:      avgCost,
			CurrentPrice: quote.price,
			PriceDate:    quote.date,
			MarketValue:  marketValue,
			CostBasis:    costBasis,
			GainLoss:     gainLoss,
			GainPct:      computeGainPct(marketValue, costBasis),
			HasPricing:   quote.ok,
		}
		if err := b.enrichHoldingTotalReturn(ctx, &h); err != nil {
			return nil, err
		}
		holdings = append(holdings, h)
	}

	return holdings, nil
}

// getHoldingsFromPositions builds holdings from positions (non-lot-tracking).
func (b *accountBook) getHoldingsFromPositions(ctx context.Context, asOf types.Date) ([]Holding, error) {
	positions, err := b.svc.positionRepo.ListByAccount(ctx, b.acct.ID, true)
	if err != nil {
		return nil, fmt.Errorf("failed to list positions: %w", err)
	}

	secIDs := make([]types.ID, len(positions))
	for i, pos := range positions {
		secIDs[i] = pos.SecurityID
	}
	quotes, err := b.latestPrices(ctx, secIDs, asOf)
	if err != nil {
		return nil, err
	}

	holdings := make([]Holding, 0, len(positions))
	for _, pos := range positions {
		quote := quotes[pos.SecurityID]
		costBasis := pos.CostBasis()

		var marketValue types.Money
		if quote.ok {
			marketValue = pos.MarketValue(quote.price)
		} else {
			marketValue = costBasis
		}

		gainLoss := marketValue.Sub(costBasis)

		h := Holding{
			SecurityID:   pos.SecurityID,
			Shares:       pos.Shares,
			AvgCost:      pos.AverageCostPerShare,
			CurrentPrice: quote.price,
			PriceDate:    quote.date,
			MarketValue:  marketValue,
			CostBasis:    costBasis,
			GainLoss:     gainLoss,
			GainPct:      computeGainPct(marketValue, costBasis),
			HasPricing:   quote.ok,
		}
		if err := b.enrichHoldingTotalReturn(ctx, &h); err != nil {
			return nil, err
		}
		holdings = append(holdings, h)
	}

	return holdings, nil
}

// getHoldingsFromLots builds holdings aggregated from lots (lot-tracking).
func (b *accountBook) getHoldingsFromLots(ctx context.Context, asOf types.Date) ([]Holding, error) {
	lots, err := b.svc.lotRepo.ListAllByAccount(ctx, b.acct.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to list lots: %w", err)
	}
	var secIDs []types.ID
	open := make(map[types.ID][]*Lot)
	for _, lot := range lots {
		if lot.Closed {
			continue
		}
		if _, ok := open[lot.SecurityID]; !ok {
			secIDs = append(secIDs, lot.SecurityID)
		}
		open[lot.SecurityID] = append(open[lot.SecurityID], lot)
	}
	quotes, err := b.latestPrices(ctx, secIDs, asOf)
	if err != nil {
		return nil, err
	}

	holdings := make([]Holding, 0, len(secIDs))
	for _, secID := range secIDs {
		// Aggregate lots
		totalShares := types.ZeroQuantity
		totalCostBasis := types.ZeroMoney
		for _, lot := range open[secID] {
			totalShares = totalShares.Add(lot.Shares)
			totalCostBasis = totalCostBasis.Add(lot.CostBasis())
		}

		if totalShares.IsZero() {
			continue
		}

		// Compute average cost
		avgCost := totalCostBasis.Quo(totalShares.Decimal())

		quote := quotes[secID]

		var marketValue types.Money
		if quote.ok {
			marketValue = quote.price.Mul(totalShares.Decimal())
		} else {
			marketValue = totalCostBasis
		}

		gainLoss := marketValue.Sub(totalCostBasis)

		h := Holding{
			SecurityID:   secID,
			Shares:       totalShares,
			AvgCost:      avgCost,
			CurrentPrice: quote.price,
			PriceDate:    quote.date,
			MarketValue:  marketValue,
			CostBasis:    totalCostBasis,
			GainLoss:     gainLoss,
			GainPct:      computeGainPct(marketValue, totalCostBasis),
			HasPricing:   quote.ok,
		}
		if err := b.enrichHoldingTotalReturn(ctx, &h); err != nil {
			return nil, err
		}
		holdings = append(holdings, h)
	}

	return holdings, nil
}

// priceQuote is a security's most recent stored price on or before a date.
// ok is false when the security has no price by then; price is then zero.
type priceQuote struct {
	price types.Money
	date  types.Date
	ok    bool
}

// latestPrice returns the most recent price for a security on or before asOf.
// Only "no price yet" gives a quote that is not ok. Every other error is
// returned: a failed read must not value a holding at its cost basis as if the
// security had no price.
func (s *ValuationService) latestPrice(ctx context.Context, securityID types.ID, asOf types.Date) (priceQuote, error) {
	p, err := s.priceRepo.GetCurrentPrice(ctx, securityID, asOf)
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
		return quoteOf(nil), nil
	}
	if err != nil {
		return quoteOf(nil), fmt.Errorf("failed to get the price of security %s: %w", securityID, err)
	}

	return quoteOf(p), nil
}

// enrichHoldingTotalReturn populates the total-return breakdown on a holding:
// RealizedGain, DividendsReceived, FeesPaid, TotalCostDeployed, TotalReturn,
// TotalReturnPct, and RealizedGainUnavailable. Per-security interest is not
// modeled — interest is account-level only and applied in GetAccountValuation.
//
// TotalReturn = GainLoss (unrealized) + RealizedGain + DividendsReceived − FeesPaid.
// TotalReturnPct = TotalReturn / TotalCostDeployed × 100, or nil when no
// capital has been deployed (e.g., shares received only via transfer_shares).
//
// Realized gain is dispatched between the lot-tracked and non-lot paths via
// the account's TrackLots. When the non-lot path is gated by corporate actions, the
// dispatcher returns (zero, unavailable=true) and the flag is forwarded onto
// the holding so the UI can render `(unavailable)`.
func (b *accountBook) enrichHoldingTotalReturn(ctx context.Context, h *Holding) error {
	realized, unavailable, err := b.realizedGain(ctx, h.SecurityID)
	if err != nil {
		return fmt.Errorf("realized gain for %s: %w", h.SecurityID, err)
	}
	dividends := b.dividends(h.SecurityID)
	fees := b.feesOf(h.SecurityID)
	deployed := b.costDeployedIn(h.SecurityID)

	h.RealizedGain = realized
	h.RealizedGainUnavailable = unavailable
	h.DividendsReceived = dividends
	h.FeesPaid = fees
	h.TotalCostDeployed = deployed
	h.TotalReturn = h.GainLoss.Add(realized).Add(dividends).Sub(fees)

	if !deployed.IsZero() {
		pct := (h.TotalReturn.Float64() / deployed.Float64()) * 100
		h.TotalReturnPct = &pct
	}
	return nil
}
