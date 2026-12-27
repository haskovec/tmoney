package investment

import (
	"context"
	"fmt"
	"slices"
	"sort"

	"github.com/haskovec/tmoney/internal/types"
)

// dividends returns the total dividends received from a security. Both cash
// `dividend` and `reinvest_dividend` transactions count: a reinvested dividend is income the fund paid you (you
// chose to plow it back into shares), so it belongs in total return. The shares
// it bought carry their own cost basis, so those shares' appreciation is
// captured separately in unrealized gain; counting the dividend here adds only
// its principal once — with no double-count, since a later sale realizes gain
// against that same basis (proceeds = realized + the dividend already booked).
// Reinvested dividends are NOT counted as capital deployed (see
// costDeployedIn), so the total-return percent measures earnings against your
// own contributions.
func (b *accountBook) dividends(securityID types.ID) types.Money {
	total := types.ZeroMoney
	for _, txn := range b.bySecurity[securityID] {
		switch txn.Type {
		case TransactionTypeDividend, TransactionTypeReinvestDividend:
			total = total.Add(txn.TotalAmount)
		}
	}
	return total
}

// interest returns the total interest received on the cash
// sweep of an investment account. Interest is not tied to a specific
// security, so there is no security filter.
func (b *accountBook) interest() types.Money {
	total := types.ZeroMoney
	for _, txn := range b.txns {
		if txn.Type == TransactionTypeInterest {
			total = total.Add(txn.TotalAmount)
		}
	}
	return total
}

// tradeFee returns the fees that a transaction on a security paid, as a
// positive magnitude: the commission of a buy, sell or reinvest_dividend, and
// for a fee_liquidation the value of the shares it sold, which is the fee
// (total_amount) plus the commission that came out of the proceeds. Other
// types pay no fee on a security.
func tradeFee(txn *Transaction) types.Money {
	commission := types.ZeroMoney
	if txn.Commission.Valid {
		commission = txn.Commission.Money
	}
	switch txn.Type {
	case TransactionTypeBuy, TransactionTypeSell, TransactionTypeReinvestDividend:
		return commission
	case TransactionTypeFeeLiquidation:
		return txn.TotalAmount.Add(commission)
	}
	return types.ZeroMoney
}

// feesOf returns the total fees paid on a security, as a positive magnitude:
// the sum of tradeFee. Account-level `fee` transactions (no security_id) are
// part of fees only.
func (b *accountBook) feesOf(securityID types.ID) types.Money {
	total := types.ZeroMoney
	for _, txn := range b.bySecurity[securityID] {
		total = total.Add(tradeFee(txn))
	}
	return total
}

// realizedGainLotTracked returns the realized gain of a security in a
// lot-tracking account. It walks the `transaction_lots` junction
// table for every `sell` and `fee_liquidation` transaction on the security
// and sums (txn.price_per_share − junction.cost_per_share) × junction.shares.
// `txn.price_per_share` is the execution price, before the commission (see
// SmartCompute); the commission is counted once, as a fee (tradeFee).
//
// The junction keeps the lot's cost per share at the time of the sale, in the
// units of the sale. The lot's cost of today is not used: a later split or
// spin-off changes it in place, and a sale made before the action would then
// get its gain against the cost after it (CRIT-08). A junction with no cost
// (see TransactionLot.CostPerShare) uses the lot's cost, as before.
func (b *accountBook) realizedGainLotTracked(ctx context.Context, securityID types.ID) (types.Money, error) {
	total := types.ZeroMoney
	for _, txn := range b.bySecurity[securityID] {
		if txn.Type != TransactionTypeSell && txn.Type != TransactionTypeFeeLiquidation {
			continue
		}
		if !txn.PricePerShare.Valid {
			continue
		}
		junctions, err := b.lotsTakenBy(ctx, txn.ID)
		if err != nil {
			return types.ZeroMoney, fmt.Errorf("failed to get transaction lot junctions: %w", err)
		}
		for _, j := range junctions {
			cost := j.CostPerShare.Money
			if !j.CostPerShare.Valid {
				lot, err := b.svc.lotRepo.GetByID(ctx, j.LotID)
				if err != nil {
					return types.ZeroMoney, fmt.Errorf("failed to get lot %s: %w", j.LotID, err)
				}
				cost = lot.CostPerShare
			}
			perShareGain := txn.PricePerShare.Money.Sub(cost)
			total = total.Add(perShareGain.Mul(j.Shares.Decimal()))
		}
	}
	return total, nil
}

// replayRealizedGain reconstructs the realized gain for a non-lot-tracking
// (account, security) pair by replaying its transaction ledger. It mirrors
// replayPosition's chronological walk, capturing the running average cost
// per share immediately before each disposition and accumulating
// (price_per_share − avg_cost_at_disposition) × shares.
//
// Both sell and fee_liquidation are dispositions: shares leave the position
// at their market price, so both realize gain against the running average
// cost — matching realizedGainLotTracked, which walks both types. (A
// fee_liquidation's dollar amount is also booked as a fee by
// feesOf; realized gain and the fee are independent total-return
// terms, so there is no double-count.) transfer_shares is NOT a disposition —
// it carries cost basis with the shares — so it adjusts only the running
// share count, never realized gain.
//
// txns must be sorted by date ascending, then created_at ascending — the
// same canonical order replayPosition expects. The TR-008 service wrapper
// loads and sorts the slice before delegating here.
func (s *ValuationService) replayRealizedGain(accountID, securityID types.ID, txns []*Transaction, splits []splitEvent) (types.Money, error) {
	pos := NewPosition(accountID, securityID)
	total := types.ZeroMoney
	si := 0
	for _, t := range txns {
		// A split before this transaction rescales the running basis (shares ×
		// ratio, avg cost ÷ ratio), so a later sell measures gain against the
		// post-split per-share cost.
		si = applyDueSplits(&pos, splits, si, t.Date)
		if !t.Shares.Valid || t.Shares.Quantity.IsZero() {
			continue
		}
		switch t.Type {
		case TransactionTypeBuy, TransactionTypeReinvestDividend:
			price := types.ZeroMoney
			if t.PricePerShare.Valid {
				price = t.PricePerShare.Money
			}
			if err := pos.AddShares(t.Shares.Quantity, price); err != nil {
				return types.ZeroMoney, fmt.Errorf("replayRealizedGain Buy/Reinvest %s: %w", t.ID, err)
			}
		case TransactionTypeSell:
			avgCost := pos.AverageCostPerShare
			price := types.ZeroMoney
			if t.PricePerShare.Valid {
				price = t.PricePerShare.Money
			}
			perShareGain := price.Sub(avgCost)
			total = total.Add(perShareGain.Mul(t.Shares.Quantity.Decimal()))
			if held := pos.removableShares(); held.Cmp(t.Shares.Quantity) < 0 {
				return types.ZeroMoney, fmt.Errorf("replayRealizedGain Sell %s: have %s shares, sold %s",
					t.ID, held.String(), t.Shares.Quantity.String())
			}
			if err := pos.RemoveShares(t.Shares.Quantity); err != nil {
				return types.ZeroMoney, fmt.Errorf("replayRealizedGain Sell %s: %w", t.ID, err)
			}
		case TransactionTypeFeeLiquidation:
			// A fee_liquidation disposes of shares at their market price to pay
			// a fee, so it realizes gain against the running average cost
			// exactly like a sell (and like realizedGainLotTracked, which walks
			// both types). The dollar amount is booked separately as a fee by
			// feesOf, so the two are independent terms — no
			// double-count.
			avgCost := pos.AverageCostPerShare
			price := types.ZeroMoney
			if t.PricePerShare.Valid {
				price = t.PricePerShare.Money
			}
			perShareGain := price.Sub(avgCost)
			total = total.Add(perShareGain.Mul(t.Shares.Quantity.Decimal()))
			if held := pos.removableShares(); held.Cmp(t.Shares.Quantity) < 0 {
				return types.ZeroMoney, fmt.Errorf("replayRealizedGain FeeLiquidation %s: have %s shares, fee %s",
					t.ID, held.String(), t.Shares.Quantity.String())
			}
			if err := pos.RemoveShares(t.Shares.Quantity); err != nil {
				return types.ZeroMoney, fmt.Errorf("replayRealizedGain FeeLiquidation %s: %w", t.ID, err)
			}
		case TransactionTypeTransferShares:
			if t.TotalAmount.IsNegative() {
				if held := pos.removableShares(); held.Cmp(t.Shares.Quantity) < 0 {
					return types.ZeroMoney, fmt.Errorf("replayRealizedGain TransferShares %s: have %s shares, sent %s",
						t.ID, held.String(), t.Shares.Quantity.String())
				}
				if err := pos.RemoveShares(t.Shares.Quantity); err != nil {
					return types.ZeroMoney, fmt.Errorf("replayRealizedGain TransferShares %s: %w", t.ID, err)
				}
			} else {
				price := types.ZeroMoney
				if t.PricePerShare.Valid {
					price = t.PricePerShare.Money
				} else if !t.Shares.Quantity.IsZero() {
					price = t.TotalAmount.Quo(t.Shares.Quantity.Decimal())
				}
				if err := pos.AddShares(t.Shares.Quantity, price); err != nil {
					return types.ZeroMoney, fmt.Errorf("replayRealizedGain TransferShares-in %s: %w", t.ID, err)
				}
			}
		}
	}
	// Splits dated after the last transaction rescale the (now closed-out or
	// remaining) basis; they add no realized gain themselves.
	for ; si < len(splits); si++ {
		applySplitToPosition(&pos, splits[si].Ratio)
	}
	return total, nil
}

// realizedGain is the dispatcher entry point that valuation code calls
// to obtain the realized gain of a security. The bool
// return ("unavailable") is true when a real number cannot be produced
// — currently only the non-lot path when *this* security has any
// corporate action on file, since the ledger reflects post-action share
// counts that the chronological replay is unaware of. A corporate
// action on an unrelated security does not affect this security's
// replay, so the check reads the actions of the security (actionsOf).
// Callers surface this as Holding.RealizedGainUnavailable.
//
// The lot-tracked path is robust to corporate actions because each
// transaction_lots junction keeps the cost basis and the shares of its sale in
// the units of the sale, which no later action changes; see
// realizedGainLotTracked.
func (b *accountBook) realizedGain(ctx context.Context, securityID types.ID) (types.Money, bool, error) {
	if b.acct.TrackLots {
		gain, err := b.realizedGainLotTracked(ctx, securityID)
		return gain, false, err
	}
	// Splits are a dated ratio transform the non-lot replay can reconstruct;
	// mergers and spin-offs (cross-security, cost-basis reallocation) still
	// cannot, so they remain "unavailable".
	actions, err := b.actionsOf(ctx, securityID)
	if err != nil {
		return types.ZeroMoney, false, fmt.Errorf("failed to inspect corporate actions for security: %w", err)
	}
	if slices.ContainsFunc(actions, func(ca *CorporateAction) bool { return !isSplitAction(ca.ActionType) }) {
		return types.ZeroMoney, true, nil
	}
	gain, err := b.realizedGainNonLot(securityID, actions)
	return gain, false, err
}

// realizedGainNonLot returns the realized gain of a security in an account
// that does not track lots, given the security's corporate actions. It puts
// the rows of the security in ledger order (sortLedger), the order
// replayPosition uses, and delegates to replayRealizedGain.
func (b *accountBook) realizedGainNonLot(securityID types.ID, actions []*CorporateAction) (types.Money, error) {
	txns := slices.Clone(b.bySecurity[securityID])
	sortLedger(txns)
	splits, err := splitEventsOf(actions)
	if err != nil {
		return types.ZeroMoney, err
	}
	return b.svc.replayRealizedGain(b.acct.ID, securityID, txns, splits)
}

// costDeployedIn returns the capital YOU put into a security — the
// denominator for total-return percent.
// Only `buy` transactions count: that is your own money. Shares received via
// `transfer_shares` carry their basis with them (not new capital here), and
// `reinvest_dividend` is income the fund paid you (counted in the numerator as
// a dividend), so neither contributes to deployed capital. The result is a
// positive magnitude; buy transactions store `total_amount` as a negative cash
// debit, so the magnitude is taken via Abs(). A position built without any buy
// (e.g. transfer-in only, or reinvested-dividends only) returns zero, which the
// caller renders as "—" for the percent.
func (b *accountBook) costDeployedIn(securityID types.ID) types.Money {
	return costDeployed(b.bySecurity[securityID])
}

// costDeployed returns the capital YOU put into the securities of txns. For
// the whole ledger it is the account-level denominator for total-return
// percent. Only `buy` transactions count (your own money); `transfer_shares`
// carry their basis with them and `reinvest_dividend` is income (counted in the
// numerator as a dividend), so both are excluded. The result is a positive
// magnitude.
func costDeployed(txns []*Transaction) types.Money {
	total := types.ZeroMoney
	for _, txn := range txns {
		if txn.Type == TransactionTypeBuy {
			total = total.Add(txn.TotalAmount.Abs())
		}
	}
	return total
}

// everHeld returns the distinct security IDs that the account
// has ever held shares of — both currently-open positions and fully-sold
// (closed) positions. It scans every row that moves shares (movesShares):
// `buy`, `sell`, `reinvest_dividend`, `fee_liquidation`, `transfer_shares`
// and `exchange`. So a security received only via a transfer-in, a merger or
// a spin-off is included, and a security that has been fully sold or merged
// away is still surfaced. Rows that move no shares (`dividend`, `interest`,
// `fee`, `deposit`, `withdrawal`, `transfer_cash`) do not contribute, which
// prevents a stray dividend on a never-held ticker from leaking into the
// closed-position list.
//
// The returned slice is in stable order (security ID ascending as a string)
// so callers can iterate it deterministically.
func (b *accountBook) everHeld() []types.ID {
	seen := make(map[types.ID]struct{})
	for _, t := range b.txns {
		if t.movesShares() {
			seen[t.SecurityID.ID] = struct{}{}
		}
	}

	ids := make([]types.ID, 0, len(seen))
	for id := range seen {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i].String() < ids[j].String() })
	return ids
}

// fees returns the total fees paid across every security in
// the account plus any account-level `fee` transactions (which carry no
// security_id). The result is a positive magnitude — the spec's
// fees_paid[account] from the total-return formula.
func (b *accountBook) fees() types.Money {
	total := types.ZeroMoney
	for _, txn := range b.txns {
		switch txn.Type {
		case TransactionTypeFee:
			// `Fee` transactions store `total_amount` as a negative cash
			// debit; take the magnitude so it adds to the fee total.
			total = total.Add(txn.TotalAmount.Abs())
		default:
			total = total.Add(tradeFee(txn))
		}
	}
	return total
}
