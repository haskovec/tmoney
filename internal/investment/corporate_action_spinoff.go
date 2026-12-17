package investment

import (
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
func (s *CorporateActionService) SpinOff(parentSecurityID, spinOffSecurityID types.ID, spinOffDate types.Date, params SpinOffParams, spinOffPrice types.Money) (*CorporateAction, error) {
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid spin-off parameters: %s", errs.Error())
	}

	if !spinOffPrice.IsPositive() {
		return nil, fmt.Errorf("spin-off price must be positive")
	}

	parentAllocPct := alpacadecimal.NewFromFloat(params.ParentAllocationPct).Div(alpacadecimal.NewFromInt(100))
	shareRatio := alpacadecimal.NewFromFloat(params.ShareRatio)

	// Create audit record
	paramsJSON, err := params.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("failed to serialize spin-off params: %w", err)
	}

	ca := NewCorporateAction(ActionTypeSpinOff, parentSecurityID, spinOffDate, paramsJSON)
	ca.SetTargetSecurity(spinOffSecurityID)

	// The entire spin-off — reallocated parent lots/positions, minted child
	// lots/positions/exchange rows, cash-in-lieu sales, the seeded child price,
	// and the audit row — commits atomically.
	if err := s.runInTx(func(b *CorporateActionService) error {
		// Process lot-tracking accounts
		if err := b.spinOffProcessLots(parentSecurityID, spinOffSecurityID, spinOffDate, parentAllocPct, shareRatio, spinOffPrice); err != nil {
			return fmt.Errorf("failed to process lots for spin-off: %w", err)
		}

		// Process non-lot-tracking accounts (positions)
		if err := b.spinOffProcessPositions(parentSecurityID, spinOffSecurityID, spinOffDate, parentAllocPct, shareRatio, spinOffPrice); err != nil {
			return fmt.Errorf("failed to process positions for spin-off: %w", err)
		}

		// Create price record for spin-off security, in the units of today: a
		// split of it dated after this spin-off can already have run.
		storedPrice, err := priceAcrossSplits(b.caRepo, spinOffSecurityID, spinOffDate, spinOffPrice)
		if err != nil {
			return err
		}
		// As for a trade (autoCreatePrice), a price that rounds to $0 is not
		// stored: security_prices refuses it, and the spin-off with it.
		if storablePrice(storedPrice) {
			newPrice := price.NewPrice(spinOffSecurityID, spinOffDate, storedPrice, price.SourceTransaction)
			if err := b.priceRepo.CreateOrUpdate(newPrice); err != nil {
				return fmt.Errorf("failed to create spin-off price record: %w", err)
			}
		}

		if err := b.caRepo.Create(ca); err != nil {
			return fmt.Errorf("failed to create corporate action record: %w", err)
		}
		return nil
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
// the 4 places a cost column keeps. A holding whose part rounds to zero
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
			ParentCost:   types.NewMoneyFromDecimal(h.CostPerShare.Decimal().Mul(parentAllocPct).Round(4)),
			Shares:       types.ZeroQuantity,
			CostPerShare: types.ZeroMoney,
		}
		if newShares.Sign() > 0 {
			movedBasis := h.CostPerShare.Decimal().Mul(spinOffAllocPct).Mul(h.Shares.Decimal())
			part.Shares = types.NewQuantityFromDecimal(newShares)
			part.CostPerShare = types.NewMoneyFromDecimal(movedBasis.Div(newShares).Round(4))
		}
		plan.Parts[i] = part
	}

	total := types.NewQuantityFromDecimal(cumNew)
	plan.Whole = total.Floor()
	plan.Fraction = total.Sub(plan.Whole)
	return plan
}

// spinOffProcessLots handles the spin-off for lot-tracking accounts. Each
// account's open lots of the parent are planned together (planSpinOff): each
// lot keeps its part of the cost, and gets a lot of the new security with the
// lot's purchase date, so the holding period carries over. The account's
// fraction is then sold for cash-in-lieu from those new lots, oldest first.
func (s *CorporateActionService) spinOffProcessLots(parentSecurityID, spinOffSecurityID types.ID, spinOffDate types.Date, parentAllocPct, shareRatio alpacadecimal.Decimal, spinOffPrice types.Money) error {
	lots, err := s.lotRepo.GetOpenLotsBySecurity(parentSecurityID)
	if err != nil {
		return err
	}

	// Group the lots by account. GetOpenLotsBySecurity orders them by
	// purchase date, and each group keeps that order.
	var accounts []types.ID
	byAccount := make(map[types.ID][]*Lot)
	for _, lot := range lots {
		if _, seen := byAccount[lot.AccountID]; !seen {
			accounts = append(accounts, lot.AccountID)
		}
		byAccount[lot.AccountID] = append(byAccount[lot.AccountID], lot)
	}

	for _, accountID := range accounts {
		if err := s.spinOffAccountLots(accountID, byAccount[accountID], spinOffSecurityID, spinOffDate, parentAllocPct, shareRatio, spinOffPrice); err != nil {
			return err
		}
	}
	return nil
}

// spinOffAccountLots applies a spin-off to the open parent lots of one account.
func (s *CorporateActionService) spinOffAccountLots(accountID types.ID, lots []*Lot, spinOffSecurityID types.ID, spinOffDate types.Date, parentAllocPct, shareRatio alpacadecimal.Decimal, spinOffPrice types.Money) error {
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
		if err := s.lotRepo.Update(lot); err != nil {
			return fmt.Errorf("failed to update parent lot %s: %w", lot.ID.String(), err)
		}
		if !part.Shares.IsPositive() {
			continue
		}

		receipt, err := s.createSpinOffReceipt(accountID, spinOffSecurityID, spinOffDate, part)
		if err != nil {
			return err
		}
		newLot := NewLot(accountID, spinOffSecurityID, part.Shares, part.CostPerShare, lot.PurchaseDate, receipt.ID)
		if err := s.lotRepo.Create(&newLot); err != nil {
			return fmt.Errorf("failed to create spin-off lot: %w", err)
		}
		newLots = append(newLots, &newLot)
		lastReceipt = receipt
	}

	if !plan.Fraction.IsPositive() {
		return nil
	}
	sale, err := s.createCashInLieuSale(accountID, spinOffSecurityID, spinOffDate, plan.Fraction, spinOffPrice, lastReceipt)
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
		if err := lot.Reduce(take); err != nil {
			return fmt.Errorf("failed to sell the cash-in-lieu fraction from lot %s: %w", lot.ID, err)
		}
		if err := s.lotRepo.Update(lot); err != nil {
			return fmt.Errorf("failed to update spin-off lot %s: %w", lot.ID, err)
		}
		tl := NewTransactionLot(sale.ID, lot.ID, take, lot.CostPerShare)
		if err := s.transactionLotRepo.Create(&tl); err != nil {
			return fmt.Errorf("failed to record the cash-in-lieu lot sale: %w", err)
		}
		remaining = remaining.Sub(take)
	}
	if remaining.IsPositive() {
		return fmt.Errorf("spin-off lots of account %s hold %s fewer shares than the cash-in-lieu fraction %s", accountID, remaining, plan.Fraction)
	}
	return nil
}

// spinOffProcessPositions handles the spin-off for non-lot-tracking accounts.
// Each position of the parent keeps its part of the average cost, and the
// account's position in the new security gets the new shares at the moved
// basis. The fraction is then sold for cash-in-lieu from that position.
func (s *CorporateActionService) spinOffProcessPositions(parentSecurityID, spinOffSecurityID types.ID, spinOffDate types.Date, parentAllocPct, shareRatio alpacadecimal.Decimal, spinOffPrice types.Money) error {
	positions, err := s.positionRepo.GetPositionsBySecurity(parentSecurityID)
	if err != nil {
		return err
	}

	for _, pos := range positions {
		// Skip lot-tracked accounts: their holdings ARE the lots, already
		// processed by spinOffProcessLots. Processing the redundant aggregate
		// position too would double-create the spin-off shares.
		if usesLots, err := s.accountUsesLotsFor(pos.AccountID, parentSecurityID); err != nil {
			return err
		} else if usesLots {
			continue
		}

		plan := planSpinOff([]spinOffHolding{{Shares: pos.Shares, CostPerShare: pos.AverageCostPerShare}}, parentAllocPct, shareRatio)
		part := plan.Parts[0]

		pos.AverageCostPerShare = part.ParentCost
		if err := s.positionRepo.CreateOrUpdate(pos); err != nil {
			return fmt.Errorf("failed to update parent position: %w", err)
		}
		if !part.Shares.IsPositive() {
			continue
		}

		receipt, err := s.createSpinOffReceipt(pos.AccountID, spinOffSecurityID, spinOffDate, part)
		if err != nil {
			return err
		}
		spinOffPos, err := s.positionRepo.GetByAccountAndSecurity(pos.AccountID, spinOffSecurityID)
		if err != nil {
			return fmt.Errorf("failed to get spin-off position: %w", err)
		}
		if err := spinOffPos.AddShares(part.Shares, part.CostPerShare); err != nil {
			return fmt.Errorf("failed to add shares to spin-off position: %w", err)
		}

		if plan.Fraction.IsPositive() {
			if _, err := s.createCashInLieuSale(pos.AccountID, spinOffSecurityID, spinOffDate, plan.Fraction, spinOffPrice, receipt); err != nil {
				return err
			}
			if err := spinOffPos.RemoveShares(plan.Fraction); err != nil {
				return fmt.Errorf("failed to sell the cash-in-lieu fraction: %w", err)
			}
		}

		if spinOffPos.Shares.IsZero() {
			// Less than one share: the account sold all it got.
			if err := s.positionRepo.Delete(pos.AccountID, spinOffSecurityID); err != nil {
				if _, notFound := errors.AsType[*dberrors.NotFoundError](err); !notFound {
					return fmt.Errorf("failed to delete empty spin-off position: %w", err)
				}
			}
			continue
		}
		if err := s.positionRepo.CreateOrUpdate(spinOffPos); err != nil {
			return fmt.Errorf("failed to save spin-off position: %w", err)
		}
	}

	return nil
}

// createSpinOffReceipt writes the exchange row that puts a holding's part of
// the new security into an account, at the basis the spin-off moved.
func (s *CorporateActionService) createSpinOffReceipt(accountID, spinOffSecurityID types.ID, spinOffDate types.Date, part spinOffPart) (*Transaction, error) {
	totalAmount := part.CostPerShare.Mul(part.Shares.Decimal())
	txn := NewTransactionWithSecurity(accountID, spinOffDate, TransactionTypeExchange, totalAmount, spinOffSecurityID, part.Shares)
	txn.SetPricePerShare(part.CostPerShare)
	txn.SetMemo(fmt.Sprintf("Spin-off: %s shares received", part.Shares.String()))
	if err := s.invRepo.Create(txn); err != nil {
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
func (s *CorporateActionService) createCashInLieuSale(accountID, spinOffSecurityID types.ID, spinOffDate types.Date, fraction types.Quantity, spinOffPrice types.Money, after *Transaction) (*Transaction, error) {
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
	if err := s.invRepo.Create(txn); err != nil {
		return nil, fmt.Errorf("failed to create cash-in-lieu sale: %w", err)
	}
	return txn, nil
}
