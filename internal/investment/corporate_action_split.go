package investment

import (
	"fmt"
	"slices"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// Share splits and reverse splits.
//
// A split multiplies share counts and divides per-share costs and prices across
// lots, positions and price history. CatchUpSplitsFor* applies any split a lot or
// transaction missed because it was entered after the split date.

// Split applies a stock split (or reverse split) to a security.
// It adjusts the lots that were open on the split date, the positions of the
// accounts that do not track lots, and the historical prices on or before the
// split date. A corporate action audit record is created.
//
// A row dated after the split is in the units after it. A split dated before
// such a row (a back-dated split) is refused when the row took shares from a
// lot that the split changes (SplitBeforeLaterRowError), and a split dated
// before a recorded merger or spin-off of the security is refused because it
// would change the shares that the action applied to
// (refuseSplitBeforeAction). In an account that
// does not track lots, the ledger replay with the split gives the position
// (the heal gives the same), and a share transfer after the split date sent
// its shares at the new average: the basis on its legs, and in the account
// that received them, moves with it (keepSentBases, HIGH-46).
func (s *CorporateActionService) Split(securityID types.ID, splitDate types.Date, params SplitParams) (*CorporateAction, error) {
	// Validate parameters
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid split parameters: %s", errs.Error())
	}

	ratio, inverseRatio := params.multipliers()

	// Create audit record
	actionType := ActionTypeSplit
	if params.Ratio() < 1 {
		actionType = ActionTypeReverseSplit
	}

	paramsJSON, err := params.ToJSON()
	if err != nil {
		return nil, fmt.Errorf("failed to serialize split params: %w", err)
	}

	ca := NewCorporateAction(actionType, securityID, splitDate, paramsJSON)

	// The lot/position/price adjustments, the moved bases of later share
	// transfers and the audit row commit atomically: a split either fully
	// lands or not at all.
	if err := s.runInTx(func(b *CorporateActionService) error {
		accounts, err := b.tradingAccounts(securityID)
		if err != nil {
			return err
		}
		pairs := make([][2]types.ID, 0, len(accounts))
		for _, id := range accounts {
			pairs = append(pairs, [2]types.ID{id, securityID})
		}
		return b.ledger().keepSentBases(pairs, func() error {
			if err := b.refuseSplitBeforeAction(actionType, securityID, splitDate); err != nil {
				return err
			}
			if err := b.refuseSplitBeforeLotRow(securityID, splitDate); err != nil {
				return err
			}
			// Adjust the lots that were open on the split date. Shares
			// acquired after the split were already recorded at post-split
			// quantities, so they must NOT be re-split.
			if err := b.adjustLots(securityID, splitDate, ratio, inverseRatio); err != nil {
				return fmt.Errorf("failed to adjust lots: %w", err)
			}

			// Adjust price history on or before split date
			if err := b.adjustPrices(securityID, splitDate, inverseRatio); err != nil {
				return fmt.Errorf("failed to adjust prices: %w", err)
			}

			return b.splitPositions(securityID, splitDate, ratio, func() error {
				if err := b.caRepo.Create(ca); err != nil {
					return fmt.Errorf("failed to create corporate action record: %w", err)
				}
				return nil
			})
		})
	}); err != nil {
		return nil, err
	}

	return ca, nil
}

// refuseSplitBeforeLotRow refuses a split dated before a row that took shares
// from a lot that the split changes. The split would scale the shares that the
// row took (lot_shares) as if they were in the units before it, and the cost
// per share that the row took them at is the lot's cost before it. The lot
// would also be wrong when the row closed it: adjustLots skips a closed lot.
func (s *CorporateActionService) refuseSplitBeforeLotRow(securityID types.ID, splitDate types.Date) error {
	txnType, txnDate, ok, err := s.transactionLotRepo.FirstTakenAfter(securityID, splitDate)
	if err != nil || !ok {
		return err
	}
	return &SplitBeforeLaterRowError{
		SplitDate: splitDate,
		TxnType:   txnType,
		Date:      txnDate,
		Reason:    "took shares from a lot that the split changes",
	}
}

// adjustLots adjusts the lots that were open on the split date by the split
// multipliers. Shares and original_shares are multiplied by shareMul;
// cost_per_share by costMul. A lot bought after the split date, or opened by
// a row dated after it (ListOpenOnBySecurity), is left untouched: it was
// acquired post-split and is already at split-adjusted quantities.
//
// original_shares and the lot_shares of the lot's junctions are scaled in
// lock-step with shares, so the lot keeps shares = original_shares − Σ
// lot_shares, and a reversal of a sell made before the split gives the lot back
// the shares that sell took in post-split units. The junctions' shares and
// cost_per_share stay in the units of their transactions, so the realized gain
// of a sell made before the split does not change (CRIT-08). reverseSplit
// passes the inverse multipliers, so a forward-then-reverse round-trips
// original_shares exactly. Keeping original_shares aligned also means the
// buy/reinvest edit guard (shares != original_shares ⇒ "already sold against")
// no longer mis-fires on a freshly-split lot.
func (s *CorporateActionService) adjustLots(securityID types.ID, splitDate types.Date, shareMul, costMul alpacadecimal.Decimal) error {
	lots, err := s.lotRepo.ListOpenOnBySecurity(securityID, splitDate)
	if err != nil {
		return err
	}

	for _, lot := range lots {
		if err := checkScaledShares(lot, shareMul); err != nil {
			return err
		}
		if err := scaleLot(s.lotRepo, s.transactionLotRepo, lot, shareMul, costMul); err != nil {
			return err
		}
	}
	return nil
}

// checkScaledShares refuses a split that would leave an open lot with 0 shares
// at the 8 places that the column keeps. A FIFO sale and a merger fail on such
// a lot (LOW-10).
func checkScaledShares(lot *Lot, shareMul alpacadecimal.Decimal) error {
	if lot.Shares.Decimal().Mul(shareMul).Round(8).IsPositive() {
		return nil
	}
	return &UnstorableLotSharesError{Shares: lot.Shares, Date: lot.PurchaseDate}
}

// scaleLot applies one split to one lot: shares, original_shares and the
// lot_shares of its junctions are multiplied by shareMul, and cost_per_share
// by costMul. adjustLots calls it for each open lot, and a reversal calls it
// for a closed lot that a split skipped, before the lot opens again
// (catchUpClosedLot), so both give the same lot.
func scaleLot(lotRepo *LotRepository, transactionLotRepo *TransactionLotRepository, lot *Lot, shareMul, costMul alpacadecimal.Decimal) error {
	lot.Shares = lot.Shares.Mul(shareMul)
	lot.OriginalShares = lot.OriginalShares.Mul(shareMul)
	lot.CostPerShare = lot.CostPerShare.Mul(costMul)
	if err := lotRepo.Update(lot); err != nil {
		return fmt.Errorf("failed to update lot %s: %w", lot.ID.String(), err)
	}
	if err := transactionLotRepo.ScaleLotShares(lot.ID, shareMul); err != nil {
		return fmt.Errorf("failed to scale the junctions of lot %s: %w", lot.ID.String(), err)
	}
	return nil
}

// splitPositions brings the positions of the accounts that do not track lots
// in line with a split, or with its reversal (shareMul is then the inverse
// ratio), around write: the create, or the delete, of the split's audit row.
// An account that tracks lots has no position: adjustLots did all of its part.
//
// A position that a replay can rebuild (replayGate) is replayed after write,
// with the splits that are recorded then: the result that the heal gives. A
// row after the split date is in the units after it, so a sell there removes
// the shares at the average after the split (HIGH-16). A split dated before a
// merger or a spin-off of the security is refused (refuseSplitBeforeAction,
// and refuseReversalBeforeAction for its reversal),
// so the shares held on the date of each such action, and with them whether a
// replay can rebuild the position, are the same before and after write
// (replayKept).
//
// A position that no replay can rebuild has the shares held on the date
// scaled before write (scaleUnreplayablePosition).
func (s *CorporateActionService) splitPositions(securityID types.ID, splitDate types.Date, shareMul alpacadecimal.Decimal, write func() error) error {
	led := s.ledger()
	accounts, err := s.tradingAccounts(securityID)
	if err != nil {
		return err
	}
	var replayed []*account.Account
	for _, id := range accounts {
		acct, err := led.getInvestmentAccount(id)
		if err != nil {
			return err
		}
		if acct.TrackLots {
			continue
		}
		ok, err := led.replaysAverageCost(acct, securityID)
		if err != nil {
			return err
		}
		if ok {
			replayed = append(replayed, acct)
			continue
		}
		if err := s.scaleUnreplayablePosition(acct, securityID, splitDate, shareMul); err != nil {
			return fmt.Errorf("failed to adjust positions: %w", err)
		}
	}
	if err := write(); err != nil {
		return err
	}
	for _, acct := range replayed {
		if err := led.replayKept(acct, securityID); err != nil {
			return fmt.Errorf("failed to adjust the position of account %q: %w", acct.Name, err)
		}
	}
	return nil
}

// scaleUnreplayablePosition applies a split, or its reversal, to the stored
// position of an account that does not track lots, in a security whose
// position no replay rebuilds: its ledger does not agree with a merger or a
// spin-off that changed its shares or cost outside the ledger. It runs before
// the audit row is created or deleted, so sharesHeldOn gives the shares held
// on the date in the units of the splits recorded before this one: those
// shares are multiplied by shareMul. The total cost stays: a split does not
// change what was paid. That is exact only when no row after the date removed
// shares, at an average that the split changes, so such a row refuses the
// split. An account with a row of the security is checked also when a later
// sale emptied its position: it has no stored position, but the split changes
// it.
func (s *CorporateActionService) scaleUnreplayablePosition(acct *account.Account, securityID types.ID, splitDate types.Date, shareMul alpacadecimal.Decimal) error {
	one := alpacadecimal.NewFromInt(1)
	held, err := sharesHeldOn(s.invRepo, s.caRepo, acct.ID, securityID, splitDate)
	if err != nil {
		return err
	}
	if !held.IsPositive() {
		return nil // held nothing at the split date — nothing to adjust
	}
	if err := s.refuseRemovalAfter(acct.ID, securityID, splitDate); err != nil {
		return err
	}
	pos, err := s.positionRepo.GetByAccountAndSecurity(acct.ID, securityID)
	if err != nil {
		return err
	}
	if !pos.Shares.IsPositive() {
		// No row removed the shares, so a merger dated after the split
		// exchanged them for its target, and wrote no row for this
		// security. sharesHeldOn counts that merger only after its date.
		return nil
	}
	cost := pos.CostBasis()
	pos.Shares = pos.Shares.Add(held.Mul(shareMul.Sub(one)))
	if !pos.Shares.IsPositive() {
		return fmt.Errorf("the split leaves account %q with %s shares: its position does not hold the %s shares that its ledger held on %s",
			acct.Name, pos.Shares, held, splitDate)
	}
	pos.AverageCostPerShare = cost.Mul(one.Div(pos.Shares.Decimal()))
	if err := s.positionRepo.CreateOrUpdate(pos); err != nil {
		return fmt.Errorf("failed to update position for account %q: %w", acct.Name, err)
	}
	return nil
}

// refuseRemovalAfter refuses a split of a position that no replay rebuilds
// when the account has a row dated after the split that removed shares.
func (s *CorporateActionService) refuseRemovalAfter(accountID, securityID types.ID, splitDate types.Date) error {
	txns, err := s.invRepo.ListByAccount(accountID, TransactionFilter{SecurityID: &securityID})
	if err != nil {
		return err
	}
	for _, t := range txns {
		if !t.Date.Time().After(splitDate.Time()) || !t.removesShares() {
			continue
		}
		return &SplitBeforeLaterRowError{
			SplitDate: splitDate,
			TxnType:   t.Type,
			Date:      t.Date,
			Reason:    "removed shares, and tmoney changes this position in steps because its rows do not agree with a merger or spin-off of this security",
		}
	}
	return nil
}

// tradingAccounts returns the accounts that have a row of the security, in
// the order of their first row.
func (s *CorporateActionService) tradingAccounts(securityID types.ID) ([]types.ID, error) {
	return accountsWithRows(s.invRepo, securityID)
}

// adjustPrices adjusts all prices on or before the split date by dividing by the ratio.
// A price that rounds to $0 at the places that security_prices keeps
// (types.PerSharePlaces) is
// deleted: the table refuses it, which refused the whole split, and a trade
// written after the split stores no such price either (autoCreatePrice).
func (s *CorporateActionService) adjustPrices(securityID types.ID, splitDate types.Date, inverseRatio alpacadecimal.Decimal) error {
	prices, err := s.priceRepo.GetPriceHistory(securityID, nil, &splitDate)
	if err != nil {
		return err
	}

	for _, p := range prices {
		adjustedPrice := p.Price.Mul(inverseRatio)
		if !adjustedPrice.IsPositivePerShare() {
			if err := s.priceRepo.Delete(p.ID); err != nil {
				return fmt.Errorf("failed to delete the price for date %s: %w", p.Date.String(), err)
			}
			continue
		}
		updated := price.NewPrice(p.SecurityID, p.Date, adjustedPrice, p.Source)
		if err := s.priceRepo.CreateOrUpdate(updated); err != nil {
			return fmt.Errorf("failed to update price for date %s: %w", p.Date.String(), err)
		}
	}
	return nil
}

// SplitLot applies a split ratio to a single open lot. It is a targeted repair
// for a lot entered AFTER a global split had already run (so the global action
// never scaled it): it brings just that lot into the post-split state the global
// action would have produced. Shares, original_shares, and the per-share cost
// are scaled by the ratio.
//
// Unlike Split, SplitLot creates NO corporate-action audit record — the global
// action (if any) remains the record of the event; this only patches a lot that
// was added too late to be caught by it. It refuses on a lot that has already
// been sold against (shares != original_shares) or is closed, since scaling a
// consumed lot without also scaling its junction records would corrupt realized
// gain on the dependent sells.
func (s *CorporateActionService) SplitLot(lotID types.ID, params SplitParams) (*Lot, error) {
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid split parameters: %s", errs.Error())
	}
	lot, err := s.lotRepo.GetByID(lotID)
	if err != nil {
		return nil, err
	}
	if lot.Closed || lot.Shares.Cmp(lot.OriginalShares) != 0 {
		return nil, fmt.Errorf("cannot split lot %s: it has been sold against or is closed; split-lot only supports un-consumed lots", lotID)
	}

	// A per-lot scale only lasts when the security has a recorded split: an edit
	// of the row that opened the lot opens it again, and keeps its ratio to the
	// row only then (carrySplits). Refuse rather than leave a scale that an edit
	// of a memo takes off.
	hasSplit, err := s.securityHasSplitAction(lot.SecurityID)
	if err != nil {
		return nil, err
	}
	if !hasSplit {
		return nil, fmt.Errorf("cannot split lot %s: security has no recorded split; a per-lot split is only durable alongside one — record it with `investment split` first, or enter the lot already split-adjusted", lotID)
	}

	ratio, inverseRatio := params.multipliers()
	if err := checkScaledShares(lot, ratio); err != nil {
		return nil, err
	}
	lot.Shares = lot.Shares.Mul(ratio)
	lot.OriginalShares = lot.OriginalShares.Mul(ratio)
	lot.CostPerShare = lot.CostPerShare.Mul(inverseRatio)

	if err := s.lotRepo.Update(lot); err != nil {
		return nil, fmt.Errorf("failed to update lot %s: %w", lotID, err)
	}
	return lot, nil
}

// CatchUpSplitsForLot applies every split / reverse-split corporate action for
// the lot's security whose effective date is on or after the lot's purchase
// date, in the order they ran, to that single lot. It is the engine behind
// `investment buy --catch-up-splits`: a buy that is back-dated before an
// existing split creates a raw (un-scaled) lot, and this brings it into line
// with the splits that have already run — exactly as if the buy had been
// entered before those splits.
//
// It is a no-op when the lot's security has no split actions on or after the
// purchase date. Lots that have been sold against are rejected by SplitLot.
// The splits apply in one transaction, so when one of them is refused, the lot
// gets none. Returns the number of splits applied.
func (s *CorporateActionService) CatchUpSplitsForLot(lotID types.ID) (int, error) {
	applied := 0
	if err := s.runInTx(func(b *CorporateActionService) error {
		var err error
		applied, err = b.catchUpSplitsForLot(lotID)
		return err
	}); err != nil {
		return 0, err
	}
	return applied, nil
}

// catchUpSplitsForLot is the body of CatchUpSplitsForLot, on the service bound
// to its transaction.
func (s *CorporateActionService) catchUpSplitsForLot(lotID types.ID) (int, error) {
	lot, err := s.lotRepo.GetByID(lotID)
	if err != nil {
		return 0, err
	}

	actions, err := s.caRepo.ListBySecurity(lot.SecurityID)
	if err != nil {
		return 0, fmt.Errorf("failed to list corporate actions: %w", err)
	}

	// In the order they ran, as they scaled the lots that were there: each one
	// starts from rounded values, so another order can differ in the last place.
	slices.SortFunc(actions, byRun)

	applied := 0
	for _, ca := range actions {
		if ca.ActionType != ActionTypeSplit && ca.ActionType != ActionTypeReverseSplit {
			continue
		}
		// adjustLots scales lots with purchase_date <= split_date, so a split
		// applies to this lot iff its date is on or after the purchase date.
		if ca.ActionDate.Time().Before(lot.PurchaseDate.Time()) {
			continue
		}
		params, err := ParseSplitParams(ca.Parameters)
		if err != nil {
			return 0, fmt.Errorf("failed to parse split params for action %s: %w", ca.ID, err)
		}
		if params.changesNothing() {
			continue // recorded before Validate refused it
		}
		if _, err := s.SplitLot(lotID, *params); err != nil {
			return 0, err
		}
		applied++
	}
	return applied, nil
}

// CatchUpSplitsForTransaction runs CatchUpSplitsForLot on the lot opened by the
// given buy/reinvest transaction. It is the CLI entry point for
// `investment buy --catch-up-splits`, which has the transaction but not the lot
// ID. On a non-lot-tracking account (no lot exists for the transaction) it is a
// silent no-op returning 0 — those accounts already replay splits during heal.
func (s *CorporateActionService) CatchUpSplitsForTransaction(txnID types.ID) (int, error) {
	lot, err := s.lotRepo.GetBySourceTransaction(txnID)
	if err != nil {
		if _, ok := err.(*dberrors.NotFoundError); ok {
			return 0, nil // non-lot account, or no lot — nothing to catch up
		}
		return 0, err
	}
	return s.CatchUpSplitsForLot(lot.ID)
}

// securityHasSplitAction reports whether the security has any split or reverse
// split corporate action on record.
func (s *CorporateActionService) securityHasSplitAction(securityID types.ID) (bool, error) {
	return securityHasAction(s.caRepo, securityID, isSplitAction)
}
