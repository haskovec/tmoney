package investment

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// Spin-offs: part of a parent holding's cost basis is allocated to a new security.
//
// The parent keeps its share count and loses a percentage of its basis; the
// spun-off security gets the remainder, at the ratio and price the action
// records.
//
// Each account gets its parent shares × ratio of the new security, and the
// broker pays the fraction over the whole shares in cash. The account
// receives every share, the fraction too, at the cost the spin-off moved, and
// then sells the fraction at the spin-off price (cash-in-lieu). The fraction
// takes its part of the basis into that sale's realized gain, so the whole
// shares keep only their own part and no basis is lost, also when the account
// gets less than one share. The fraction is found once per account, not once
// per lot: a broker pays one fraction to an account (CRIT-09).

// SpinOff applies a corporate spin-off to a security.
// It allocates cost basis between the parent and spin-off security, creates new lots/positions
// for the spin-off security, sells fractional shares for cash-in-lieu, creates a price record
// for the spin-off security, and records a corporate action audit entry.
//
// The spin-off applies to the shares held on its date (HIGH-17): the lots
// open on the date, and the position of each account that does not track
// lots and held shares on the date. A lot that a row dated after the date
// opened, and an account that got its first shares after the date, keep
// their cost and get no shares of the new security. It refuses a parent that
// is the spin-off security (SameSecurityError), and a date that tmoney cannot
// give it (ActionBeforeLaterEventError, corporate_action_datescope.go): a row
// after the date that took shares from a lot open on the date, a row after
// the date that changed a position held on the date, a corporate action of
// the parent after the date or of the new security on or after it, and a row
// of the new security on or after the date that removed shares from a
// position that gets its shares, or after the date that added shares to one
// that it sells a fraction of a share from.
//
// The price that it gives the new security on the date takes the place of a
// price from a trade, but not of a manual, an import or an API price.
func (s *CorporateActionService) SpinOff(ctx context.Context, parentSecurityID, spinOffSecurityID types.ID, spinOffDate types.Date, params SpinOffParams, spinOffPrice types.Money) (*CorporateAction, error) {
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid spin-off parameters: %s", errs.Error())
	}

	if !spinOffPrice.IsPositive() {
		return nil, fmt.Errorf("spin-off price must be positive")
	}

	// Create audit record
	paramsJSON, err := params.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("failed to serialize spin-off params: %w", err)
	}

	ca := NewCorporateAction(ActionTypeSpinOff, parentSecurityID, spinOffDate, paramsJSON)
	ca.SetTargetSecurity(spinOffSecurityID)

	// The entire spin-off — reallocated parent lots/positions, minted child
	// lots/positions/exchange rows, cash-in-lieu sales, the seeded child price,
	// and the audit row — commits atomically. Every refusal comes before the
	// first write.
	if err := s.runInTx(ctx, func(b *CorporateActionService) error {
		if err := b.checkActionSecurities(ctx, ActionTypeSpinOff, parentSecurityID, spinOffSecurityID); err != nil {
			return err
		}
		positions, err := b.refuseSpinOffDate(ctx, parentSecurityID, spinOffSecurityID, spinOffDate, params)
		if err != nil {
			return err
		}
		lots, err := b.lotRepo.ListOpenOnBySecurity(ctx, parentSecurityID, spinOffDate)
		if err != nil {
			return err
		}
		if err := b.applySpinOff(ctx, ca, params, spinOffPrice, lots, positions); err != nil {
			return err
		}
		accounts := make([]types.ID, 0, len(positions))
		for _, pos := range positions {
			accounts = append(accounts, pos.AccountID)
		}
		return b.replayActionPositions(ctx, accounts, parentSecurityID, spinOffSecurityID)
	}); err != nil {
		return nil, err
	}

	return ca, nil
}

// spinOffHolding is one parent holding of an account before a spin-off: a
// lot, or an average-cost position.
type spinOffHolding struct {
	Shares       types.Quantity
	CostPerShare types.Money
}

// spinOffPart is what a spin-off does to one parent holding.
type spinOffPart struct {
	// ParentCost is the parent's new cost per share.
	ParentCost types.Money
	// Shares are the new security's shares the holding gets, the fraction
	// that is sold for cash-in-lieu included.
	Shares types.Quantity
	// CostPerShare is the basis that moves to the new security, per share.
	// It is zero when Shares is zero.
	CostPerShare types.Money
}

// spinOffPlan is the spin-off of the parent holdings of one account.
type spinOffPlan struct {
	// Parts has one entry for each holding, in the order of the holdings.
	Parts []spinOffPart
	// Whole are the whole shares of the new security the account keeps.
	Whole types.Quantity
	// Fraction is the part of a share the broker pays in cash. The Parts
	// add up to Whole + Fraction.
	Fraction types.Quantity
}

// planSpinOff divides a spin-off over the parent holdings of one account.
//
// The account gets (Σ shares) × ratio new shares, at the 8 places a share
// column keeps. Each holding gets its part of that total by cumulative
// rounding: holding i gets round(c_i × ratio) − round(c_(i−1) × ratio), where
// c_i is the sum of the shares of holdings 1 to i. Rounding each holding
// alone can make a total that should be 12 into 11.99999999, which would pay
// almost a whole share as cash; cumulative rounding makes the parts add up to
// the account's total exactly, and no part is negative.
//
// Holding i keeps parentAllocPct of its cost per share. The rest of its basis,
// cost × (1 − parentAllocPct) × shares, goes to its part of the new shares,
// divided over all of them, the fraction included. Both costs are rounded to
// the places a cost column keeps, types.PerSharePlaces. A holding whose part
// rounds to zero
// shares gets no part: the basis it would move is the cost of less than
// 0.00000001 of a new share.
func planSpinOff(holdings []spinOffHolding, parentAllocPct, ratio alpacadecimal.Decimal) spinOffPlan {
	spinOffAllocPct := alpacadecimal.NewFromInt(1).Sub(parentAllocPct)
	plan := spinOffPlan{Parts: make([]spinOffPart, len(holdings))}

	cumShares := alpacadecimal.NewFromInt(0)
	cumNew := alpacadecimal.NewFromInt(0)
	for i, h := range holdings {
		cumShares = cumShares.Add(h.Shares.Decimal())
		upTo := cumShares.Mul(ratio).Round(8)
		newShares := upTo.Sub(cumNew)
		cumNew = upTo

		part := spinOffPart{
			ParentCost:   types.NewMoneyFromDecimal(h.CostPerShare.Decimal().Mul(parentAllocPct).Round(types.PerSharePlaces)),
			Shares:       types.ZeroQuantity,
			CostPerShare: types.ZeroMoney,
		}
		if newShares.Sign() > 0 {
			movedBasis := h.CostPerShare.Decimal().Mul(spinOffAllocPct).Mul(h.Shares.Decimal())
			part.Shares = types.NewQuantityFromDecimal(newShares)
			part.CostPerShare = types.NewMoneyFromDecimal(movedBasis.Div(newShares).Round(types.PerSharePlaces))
		}
		plan.Parts[i] = part
	}

	total := types.NewQuantityFromDecimal(cumNew)
	plan.Whole = total.Floor()
	plan.Fraction = total.Sub(plan.Whole)
	return plan
}

// refuseSpinOffDate refuses a spin-off dated before what tmoney cannot give it
// (corporate_action_datescope.go), and returns the positions that it changes
// (spinOffPositions). It writes nothing.
func (s *CorporateActionService) refuseSpinOffDate(ctx context.Context, parentSecurityID, spinOffSecurityID types.ID, spinOffDate types.Date, params SpinOffParams) ([]*Position, error) {
	if err := s.refuseActionBeforeLaterAction(ctx, ActionTypeSpinOff, parentSecurityID, spinOffSecurityID, spinOffDate); err != nil {
		return nil, err
	}
	if err := s.refuseSpinOffBeforeLotRow(ctx, parentSecurityID, spinOffDate); err != nil {
		return nil, err
	}
	return s.spinOffPositions(ctx, parentSecurityID, spinOffSecurityID, spinOffDate, params)
}

// ratios returns the part of its cost per share that the parent keeps, as a
// fraction, and the shares of the new security for each share of the parent.
func (sp SpinOffParams) ratios() (parentAllocPct, shareRatio alpacadecimal.Decimal) {
	return alpacadecimal.NewFromFloat(sp.ParentAllocationPct).Div(alpacadecimal.NewFromInt(100)),
		alpacadecimal.NewFromFloat(sp.ShareRatio)
}

// applySpinOff writes the spin-off ca of the parent lots and positions given:
// what SpinOff writes once refuseSpinOffDate accepts the date.
func (s *CorporateActionService) applySpinOff(ctx context.Context, ca *CorporateAction, params SpinOffParams, spinOffPrice types.Money, lots []*Lot, positions []*Position) error {
	spinOffSecurityID, spinOffDate := ca.TargetSecurityID.ID, ca.ActionDate
	parentAllocPct, shareRatio := params.ratios()

	// Process lot-tracking accounts
	if err := s.spinOffProcessLots(ctx, lots, spinOffSecurityID, spinOffDate, parentAllocPct, shareRatio, spinOffPrice); err != nil {
		return fmt.Errorf("failed to process lots for spin-off: %w", err)
	}

	// Process non-lot-tracking accounts (positions)
	if err := s.spinOffProcessPositions(ctx, positions, spinOffSecurityID, spinOffDate, parentAllocPct, shareRatio, spinOffPrice); err != nil {
		return fmt.Errorf("failed to process positions for spin-off: %w", err)
	}

	// Create price record for spin-off security, at the places that
	// security_prices keeps (types.PerSharePlaces). No split of it is dated on or after the spin-off
	// (refuseActionBeforeLaterAction), so the price is in the units of today.
	// As for a trade (autoCreatePrice), a price that rounds to $0 is not
	// stored: security_prices refuses it, and the spin-off with it.
	storedPrice := types.NewMoneyFromDecimal(spinOffPrice.Decimal().Round(types.PerSharePlaces))
	if storedPrice.IsPositivePerShare() {
		if err := s.writeSpinOffPrice(ctx, spinOffSecurityID, spinOffDate, storedPrice); err != nil {
			return err
		}
	}

	if err := s.caRepo.Create(ctx, ca); err != nil {
		return fmt.Errorf("failed to create corporate action record: %w", err)
	}
	return nil
}

// writeSpinOffPrice gives the new security its price on the spin-off date. It
// takes the place of a price from a trade, which the spin-off price is as good
// as, but not of a manual, an import or an API price: the spin-off wrote over
// those, and its reversal then deleted them.
func (s *CorporateActionService) writeSpinOffPrice(ctx context.Context, spinOffSecurityID types.ID, spinOffDate types.Date, storedPrice types.Money) error {
	existing, err := s.priceRepo.GetBySecurityAndDate(ctx, spinOffSecurityID, spinOffDate)
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); err != nil && !notFound {
		return fmt.Errorf("failed to read the price of the spin-off security on %s: %w", spinOffDate, err)
	}
	if err == nil && existing != nil && existing.Source != price.SourceTransaction {
		return nil
	}
	newPrice := price.NewPrice(spinOffSecurityID, spinOffDate, storedPrice, price.SourceTransaction)
	if err := s.priceRepo.CreateOrUpdate(ctx, newPrice); err != nil {
		return fmt.Errorf("failed to create spin-off price record: %w", err)
	}
	return nil
}

// spinOffPositions returns the positions that a spin-off dated spinOffDate
// changes: the stored position of each account that does not track lots and
// held shares of the parent on the date (sharesHeldOn). An account that got
// its first shares after the date is left alone. It refuses an account whose
// position is not the one it held on the date, because it has a row of the
// parent dated after the date that added or removed shares, and an account
// that removed shares of the spin-off security on or after the date. When the
// spin-off sells a fraction of a share from the account's position of the
// spin-off security, it also refuses a row of that security after the date
// that added shares. It writes nothing.
func (s *CorporateActionService) spinOffPositions(ctx context.Context, parentSecurityID, spinOffSecurityID types.ID, spinOffDate types.Date, params SpinOffParams) ([]*Position, error) {
	parentAllocPct, shareRatio := params.ratios()
	accounts, err := s.tradingAccounts(ctx, parentSecurityID)
	if err != nil {
		return nil, err
	}
	var positions []*Position
	for _, id := range accounts {
		// spinOffProcessLots does the accounts that hold the security in lots.
		if usesLots, err := s.accountUsesLotsFor(ctx, id, parentSecurityID); err != nil {
			return nil, err
		} else if usesLots {
			continue
		}
		held, err := sharesHeldOn(ctx, s.invRepo, s.caRepo, id, parentSecurityID, spinOffDate)
		if err != nil {
			return nil, err
		}
		if !held.IsPositive() {
			continue // held nothing on the date
		}
		if err := s.refuseRowAfterInAccount(ctx, ActionTypeSpinOff, spinOffDate, false, id, parentSecurityID, (*Transaction).movesShares,
			"changed the shares of a position that the spin-off applies to as it was on its date"); err != nil {
			return nil, err
		}
		if err := s.refuseTargetRemovalAfter(ctx, ActionTypeSpinOff, spinOffDate, id, spinOffSecurityID); err != nil {
			return nil, err
		}
		pos, err := s.positionRepo.GetByAccountAndSecurity(ctx, id, parentSecurityID)
		if err != nil {
			return nil, fmt.Errorf("failed to get the parent position: %w", err)
		}
		if !pos.Shares.IsPositive() {
			return nil, fmt.Errorf("the position of account %s holds no shares of the parent, but its ledger held %s shares on %s", id, held, spinOffDate)
		}
		// spinOffProcessPositions adds the shares to the stored position of
		// the spin-off security, after the rows dated after the date, and
		// then sells the fraction at the average cost of that position. Adding
		// gives the same position in either order, but a row after the date
		// that added shares changed the average cost of the sale.
		plan := planSpinOff([]spinOffHolding{{Shares: pos.Shares, CostPerShare: pos.AverageCostPerShare}}, parentAllocPct, shareRatio)
		if plan.Fraction.IsPositive() {
			if err := s.refuseRowAfterInAccount(ctx, ActionTypeSpinOff, spinOffDate, false, id, spinOffSecurityID, (*Transaction).movesShares,
				"changed the average cost at which the spin-off sells a fraction of a share for cash on its date"); err != nil {
				return nil, err
			}
		}
		positions = append(positions, pos)
	}
	return positions, nil
}

// spinOffProcessLots handles the spin-off for lot-tracking accounts: the lots
// of the parent that were open on the spin-off date. Each account's lots are
// planned together (planSpinOff): each lot keeps its part of the cost, and
// gets a lot of the new security with the lot's purchase date, so the holding
// period carries over. The account's fraction is then sold for cash-in-lieu
// from those new lots, oldest first.
func (s *CorporateActionService) spinOffProcessLots(ctx context.Context, lots []*Lot, spinOffSecurityID types.ID, spinOffDate types.Date, parentAllocPct, shareRatio alpacadecimal.Decimal, spinOffPrice types.Money) error {
	// Group the lots by account. The lots come by purchase date, and each
	// group keeps that order.
	var accounts []types.ID
	byAccount := make(map[types.ID][]*Lot)
	for _, lot := range lots {
		if _, seen := byAccount[lot.AccountID]; !seen {
			accounts = append(accounts, lot.AccountID)
		}
		byAccount[lot.AccountID] = append(byAccount[lot.AccountID], lot)
	}

	for _, accountID := range accounts {
		if err := s.spinOffAccountLots(ctx, accountID, byAccount[accountID], spinOffSecurityID, spinOffDate, parentAllocPct, shareRatio, spinOffPrice); err != nil {
			return err
		}
	}
	return nil
}

// spinOffAccountLots applies a spin-off to the open parent lots of one account.
func (s *CorporateActionService) spinOffAccountLots(ctx context.Context, accountID types.ID, lots []*Lot, spinOffSecurityID types.ID, spinOffDate types.Date, parentAllocPct, shareRatio alpacadecimal.Decimal, spinOffPrice types.Money) error {
	holdings := make([]spinOffHolding, len(lots))
	for i, lot := range lots {
		holdings[i] = spinOffHolding{Shares: lot.Shares, CostPerShare: lot.CostPerShare}
	}
	plan := planSpinOff(holdings, parentAllocPct, shareRatio)

	var (
		newLots     []*Lot
		lastReceipt *Transaction
	)
	for i, lot := range lots {
		part := plan.Parts[i]
		lot.CostPerShare = part.ParentCost
		if err := s.lotRepo.Update(ctx, lot); err != nil {
			return fmt.Errorf("failed to update parent lot %s: %w", lot.ID.String(), err)
		}
		if !part.Shares.IsPositive() {
			continue
		}

		receipt, err := s.createSpinOffReceipt(ctx, accountID, spinOffSecurityID, spinOffDate, part)
		if err != nil {
			return err
		}
		newLot := NewLot(accountID, spinOffSecurityID, part.Shares, part.CostPerShare, lot.PurchaseDate, receipt.ID)
		if err := s.lotRepo.Create(ctx, &newLot); err != nil {
			return fmt.Errorf("failed to create spin-off lot: %w", err)
		}
		newLots = append(newLots, &newLot)
		lastReceipt = receipt
	}

	if !plan.Fraction.IsPositive() {
		return nil
	}
	sale, err := s.createCashInLieuSale(ctx, accountID, spinOffSecurityID, spinOffDate, plan.Fraction, spinOffPrice, lastReceipt)
	if err != nil {
		return err
	}
	remaining := plan.Fraction
	for _, lot := range newLots {
		if !remaining.IsPositive() {
			break
		}
		take := lot.Shares
		if take.Cmp(remaining) > 0 {
			take = remaining
		}
		if err := consumeLot(ctx, s.lotRepo, s.transactionLotRepo, sale.ID, lot, take); err != nil {
			return fmt.Errorf("failed to sell the cash-in-lieu fraction: %w", err)
		}
		remaining = remaining.Sub(take)
	}
	if remaining.IsPositive() {
		return fmt.Errorf("spin-off lots of account %s hold %s fewer shares than the cash-in-lieu fraction %s", accountID, remaining, plan.Fraction)
	}
	return nil
}

// spinOffProcessPositions handles the spin-off for non-lot-tracking accounts:
// the positions that spinOffPositions gave. Each position of the parent keeps
// its part of the average cost, and the account's position in the new
// security gets the new shares at the moved basis. The fraction is then sold
// for cash-in-lieu from that position.
func (s *CorporateActionService) spinOffProcessPositions(ctx context.Context, positions []*Position, spinOffSecurityID types.ID, spinOffDate types.Date, parentAllocPct, shareRatio alpacadecimal.Decimal, spinOffPrice types.Money) error {
	for _, pos := range positions {
		plan := planSpinOff([]spinOffHolding{{Shares: pos.Shares, CostPerShare: pos.AverageCostPerShare}}, parentAllocPct, shareRatio)
		part := plan.Parts[0]

		pos.AverageCostPerShare = part.ParentCost
		if err := s.positionRepo.CreateOrUpdate(ctx, pos); err != nil {
			return fmt.Errorf("failed to update parent position: %w", err)
		}
		if !part.Shares.IsPositive() {
			continue
		}

		receipt, err := s.createSpinOffReceipt(ctx, pos.AccountID, spinOffSecurityID, spinOffDate, part)
		if err != nil {
			return err
		}
		spinOffPos, err := s.positionRepo.GetByAccountAndSecurity(ctx, pos.AccountID, spinOffSecurityID)
		if err != nil {
			return fmt.Errorf("failed to get spin-off position: %w", err)
		}
		if err := spinOffPos.AddShares(part.Shares, part.CostPerShare); err != nil {
			return fmt.Errorf("failed to add shares to spin-off position: %w", err)
		}

		if plan.Fraction.IsPositive() {
			if _, err := s.createCashInLieuSale(ctx, pos.AccountID, spinOffSecurityID, spinOffDate, plan.Fraction, spinOffPrice, receipt); err != nil {
				return err
			}
			if err := spinOffPos.RemoveShares(plan.Fraction); err != nil {
				return fmt.Errorf("failed to sell the cash-in-lieu fraction: %w", err)
			}
		}

		if spinOffPos.Shares.IsZero() {
			// Less than one share: the account sold all it got.
			if err := s.positionRepo.Delete(ctx, pos.AccountID, spinOffSecurityID); err != nil {
				if _, notFound := errors.AsType[*dberrors.NotFoundError](err); !notFound {
					return fmt.Errorf("failed to delete empty spin-off position: %w", err)
				}
			}
			continue
		}
		if err := s.positionRepo.CreateOrUpdate(ctx, spinOffPos); err != nil {
			return fmt.Errorf("failed to save spin-off position: %w", err)
		}
	}

	return nil
}

// createSpinOffReceipt writes the exchange row that puts a holding's part of
// the new security into an account, at the basis the spin-off moved.
func (s *CorporateActionService) createSpinOffReceipt(ctx context.Context, accountID, spinOffSecurityID types.ID, spinOffDate types.Date, part spinOffPart) (*Transaction, error) {
	totalAmount := part.CostPerShare.Mul(part.Shares.Decimal())
	txn := NewTransactionWithSecurity(accountID, spinOffDate, TransactionTypeExchange, totalAmount, spinOffSecurityID, part.Shares)
	txn.SetPricePerShare(part.CostPerShare)
	txn.SetMemo(fmt.Sprintf("Spin-off: %s shares received", part.Shares.String()))
	if err := s.invRepo.Create(ctx, txn); err != nil {
		return nil, fmt.Errorf("failed to create exchange transaction: %w", err)
	}
	return txn, nil
}

// createCashInLieuSale writes the sale of the fraction of a share that the
// broker pays in cash, at the spin-off price. It has the date of the
// spin-off and a created_at after the last receipt of the account (after), so
// a replay in ledger order adds the shares before it sells the fraction. The
// store keeps created_at to the microsecond, so the sale is set to the next
// microsecond when the clock has not moved past it.
func (s *CorporateActionService) createCashInLieuSale(ctx context.Context, accountID, spinOffSecurityID types.ID, spinOffDate types.Date, fraction types.Quantity, spinOffPrice types.Money, after *Transaction) (*Transaction, error) {
	if after == nil {
		return nil, fmt.Errorf("spin-off cash-in-lieu sale of %s shares has no receipt to sell from", fraction)
	}
	txn := NewTransactionWithSecurity(accountID, spinOffDate, TransactionTypeSell, spinOffPrice.Mul(fraction.Decimal()), spinOffSecurityID, fraction)
	txn.SetPricePerShare(spinOffPrice)
	txn.SetMemo(MemoSpinOffCashInLieu)
	next := after.CreatedAt.Time().Truncate(time.Microsecond).Add(time.Microsecond)
	if txn.CreatedAt.Time().Before(next) {
		txn.CreatedAt = types.NewTimestamp(next)
		txn.UpdatedAt = txn.CreatedAt
	}
	if err := s.invRepo.Create(ctx, txn); err != nil {
		return nil, fmt.Errorf("failed to create cash-in-lieu sale: %w", err)
	}
	return txn, nil
}
