package investment

import (
	"context"
	"errors"
	"fmt"
	"slices"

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
func (s *CorporateActionService) Split(ctx context.Context, securityID types.ID, splitDate types.Date, params SplitParams) (*CorporateAction, error) {
	// Validate parameters
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid split parameters: %s", errs.Error())
	}

	// Create audit record
	actionType := ActionTypeSplit
	if params.Numerator < params.Denominator {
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
	if err := s.runInTx(ctx, func(b *CorporateActionService) error {
		accounts, err := b.tradingAccounts(ctx, securityID)
		if err != nil {
			return err
		}
		pairs := make([][2]types.ID, 0, len(accounts))
		for _, id := range accounts {
			pairs = append(pairs, [2]types.ID{id, securityID})
		}
		return b.ledger().keepSentBases(ctx, pairs, func() error {
			if err := b.refuseSplitBeforeAction(ctx, actionType, securityID, splitDate); err != nil {
				return err
			}
			if err := b.refuseSplitBeforeLotRow(ctx, securityID, splitDate); err != nil {
				return err
			}
			// Adjust the lots that were open on the split date. Shares
			// acquired after the split were already recorded at post-split
			// quantities, so they must NOT be re-split.
			if err := b.adjustLots(ctx, securityID, splitDate, params); err != nil {
				return fmt.Errorf("failed to adjust lots: %w", err)
			}

			// Adjust price history on or before split date
			if err := b.adjustPrices(ctx, securityID, splitDate, params); err != nil {
				return fmt.Errorf("failed to adjust prices: %w", err)
			}

			return b.splitPositions(ctx, securityID, splitDate, params, func() error {
				if err := b.caRepo.Create(ctx, ca); err != nil {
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
func (s *CorporateActionService) refuseSplitBeforeLotRow(ctx context.Context, securityID types.ID, splitDate types.Date) error {
	txnType, txnDate, ok, err := s.transactionLotRepo.FirstTakenAfter(ctx, securityID, splitDate)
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

// adjustLots adjusts the lots that were open on the split date by the ratio
// of the split. Shares and original_shares are multiplied by the ratio;
// cost_per_share is divided by it. A lot bought after the split date, or
// opened by a row dated after it (ListOpenOnBySecurity), is left untouched: it
// was acquired post-split and is already at split-adjusted quantities.
//
// original_shares and the lot_shares of the lot's junctions are scaled in
// lock-step with shares, so the lot keeps shares = original_shares − Σ
// lot_shares, and a reversal of a sell made before the split gives the lot back
// the shares that sell took in post-split units. The junctions' shares and
// cost_per_share stay in the units of their transactions, so the realized gain
// of a sell made before the split does not change (CRIT-08). reverseSplit
// passes the inverse ratio, so a forward-then-reverse round-trips
// original_shares exactly. Keeping original_shares aligned also means the
// buy/reinvest edit guard (shares != original_shares ⇒ "already sold against")
// no longer mis-fires on a freshly-split lot. An open lot stays open, however
// few shares it has (storedShares).
func (s *CorporateActionService) adjustLots(ctx context.Context, securityID types.ID, splitDate types.Date, ratio SplitParams) error {
	lots, err := s.lotRepo.ListOpenOnBySecurity(ctx, securityID, splitDate)
	if err != nil {
		return err
	}

	for _, lot := range lots {
		if err := scaleLot(ctx, s.lotRepo, s.transactionLotRepo, lot, ratio); err != nil {
			return err
		}
	}
	return nil
}

// scaleLot applies one split to one lot: shares, original_shares and the
// lot_shares of its junctions are multiplied by the ratio (scaleLotShares),
// and cost_per_share is divided by it. adjustLots calls it for each open lot,
// SplitLot for one lot, and a reversal calls it for a closed lot that a split
// skipped, before the lot opens again (catchUpClosedLot), so all give the same
// lot.
func scaleLot(ctx context.Context, lotRepo *LotRepository, transactionLotRepo *TransactionLotRepository, lot *Lot, ratio SplitParams) error {
	if err := transactionLotRepo.RewriteLotShares(ctx, lot.ID, func(taken []types.Quantity) []types.Quantity {
		lot.OriginalShares, lot.Shares, taken = scaleLotShares(lot.OriginalShares, lot.Shares, taken, ratio)
		return taken
	}); err != nil {
		return fmt.Errorf("failed to scale the junctions of lot %s: %w", lot.ID.String(), err)
	}
	lot.CostPerShare = ratio.scalePerShare(lot.CostPerShare)
	if err := lotRepo.Update(ctx, lot); err != nil {
		return fmt.Errorf("failed to update lot %s: %w", lot.ID.String(), err)
	}
	return nil
}

// splitPositions brings the positions of the accounts that do not track lots
// in line with a split, or with its reversal (ratio is then the inverse
// of the split), around write: the create, or the delete, of the split's audit
// row.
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
func (s *CorporateActionService) splitPositions(ctx context.Context, securityID types.ID, splitDate types.Date, ratio SplitParams, write func() error) error {
	led := s.ledger()
	accounts, err := s.tradingAccounts(ctx, securityID)
	if err != nil {
		return err
	}
	var replayed []*account.Account
	for _, id := range accounts {
		acct, err := led.getInvestmentAccount(ctx, id)
		if err != nil {
			return err
		}
		if acct.TrackLots {
			continue
		}
		ok, err := led.replaysAverageCost(ctx, acct, securityID)
		if err != nil {
			return err
		}
		if ok {
			replayed = append(replayed, acct)
			continue
		}
		if err := s.scaleUnreplayablePosition(ctx, acct, securityID, splitDate, ratio); err != nil {
			return fmt.Errorf("failed to adjust positions: %w", err)
		}
	}
	if err := write(); err != nil {
		return err
	}
	for _, acct := range replayed {
		if err := led.replayKept(ctx, acct, securityID); err != nil {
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
// shares are multiplied by the ratio. The total cost stays: a split does not
// change what was paid. That is exact only when no row after the date removed
// shares, at an average that the split changes, so such a row refuses the
// split. An account with a row of the security is checked also when a later
// sale emptied its position: it has no stored position, but the split changes
// it.
func (s *CorporateActionService) scaleUnreplayablePosition(ctx context.Context, acct *account.Account, securityID types.ID, splitDate types.Date, ratio SplitParams) error {
	held, err := sharesHeldOn(ctx, s.invRepo, s.caRepo, acct.ID, securityID, splitDate)
	if err != nil {
		return err
	}
	if !held.IsPositive() {
		return nil // held nothing at the split date — nothing to adjust
	}
	if err := s.refuseRemovalAfter(ctx, acct.ID, securityID, splitDate); err != nil {
		return err
	}
	pos, err := s.positionRepo.GetByAccountAndSecurity(ctx, acct.ID, securityID)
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
	pos.Shares = storedShares(pos.Shares.Sub(held).Add(ratio.ScaleShares(held)))
	if !pos.Shares.IsPositive() {
		return fmt.Errorf("the split leaves account %q with %s shares: its position does not hold the %s shares that its ledger held on %s",
			acct.Name, pos.Shares, held, splitDate)
	}
	pos.AverageCostPerShare = cost.Quo(pos.Shares.Decimal())
	if err := s.positionRepo.CreateOrUpdate(ctx, pos); err != nil {
		return fmt.Errorf("failed to update position for account %q: %w", acct.Name, err)
	}
	return nil
}

// refuseRemovalAfter refuses a split of a position that no replay rebuilds
// when the account has a row dated after the split that removed shares.
func (s *CorporateActionService) refuseRemovalAfter(ctx context.Context, accountID, securityID types.ID, splitDate types.Date) error {
	txns, err := s.invRepo.ListByAccount(ctx, accountID, TransactionFilter{SecurityID: &securityID})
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
func (s *CorporateActionService) tradingAccounts(ctx context.Context, securityID types.ID) ([]types.ID, error) {
	return accountsWithRows(ctx, s.invRepo, securityID)
}

// adjustPrices adjusts all prices on or before the split date by dividing by the ratio.
// A price that rounds to $0 at the places that security_prices keeps
// (types.PerSharePlaces) is
// deleted: the table refuses it, which refused the whole split, and a trade
// written after the split stores no such price either (autoCreatePrice).
func (s *CorporateActionService) adjustPrices(ctx context.Context, securityID types.ID, splitDate types.Date, ratio SplitParams) error {
	prices, err := s.priceRepo.GetPriceHistory(ctx, securityID, nil, &splitDate)
	if err != nil {
		return err
	}

	for _, p := range prices {
		adjustedPrice := ratio.scalePerShare(p.Price)
		if !adjustedPrice.IsPositivePerShare() {
			if err := s.priceRepo.Delete(ctx, p.ID); err != nil {
				return fmt.Errorf("failed to delete the price for date %s: %w", p.Date.String(), err)
			}
			continue
		}
		updated := price.NewPrice(p.SecurityID, p.Date, adjustedPrice, p.Source)
		if err := s.priceRepo.CreateOrUpdate(ctx, updated); err != nil {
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
func (s *CorporateActionService) SplitLot(ctx context.Context, lotID types.ID, params SplitParams) (*Lot, error) {
	var lot *Lot
	if err := s.runInTx(ctx, func(b *CorporateActionService) error {
		var err error
		lot, err = b.splitLot(ctx, lotID, params)
		return err
	}); err != nil {
		return nil, err
	}
	return lot, nil
}

// splitLot is the body of SplitLot, on the service bound to its transaction.
func (s *CorporateActionService) splitLot(ctx context.Context, lotID types.ID, params SplitParams) (*Lot, error) {
	if errs := params.Validate(); errs.HasErrors() {
		return nil, fmt.Errorf("invalid split parameters: %s", errs.Error())
	}
	lot, err := s.lotRepo.GetByID(ctx, lotID)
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
	hasSplit, err := s.securityHasSplitAction(ctx, lot.SecurityID)
	if err != nil {
		return nil, err
	}
	if !hasSplit {
		return nil, fmt.Errorf("cannot split lot %s: security has no recorded split; a per-lot split is only durable alongside one — record it with `investment split` first, or enter the lot already split-adjusted", lotID)
	}

	if err := scaleLot(ctx, s.lotRepo, s.transactionLotRepo, lot, params); err != nil {
		return nil, err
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
func (s *CorporateActionService) CatchUpSplitsForLot(ctx context.Context, lotID types.ID) (int, error) {
	applied := 0
	if err := s.runInTx(ctx, func(b *CorporateActionService) error {
		var err error
		applied, err = b.catchUpSplitsForLot(ctx, lotID)
		return err
	}); err != nil {
		return 0, err
	}
	return applied, nil
}

// catchUpSplitsForLot is the body of CatchUpSplitsForLot, on the service bound
// to its transaction.
func (s *CorporateActionService) catchUpSplitsForLot(ctx context.Context, lotID types.ID) (int, error) {
	lot, err := s.lotRepo.GetByID(ctx, lotID)
	if err != nil {
		return 0, err
	}

	actions, err := s.caRepo.ListBySecurity(ctx, lot.SecurityID)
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
		if _, err := s.splitLot(ctx, lotID, *params); err != nil {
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
func (s *CorporateActionService) CatchUpSplitsForTransaction(ctx context.Context, txnID types.ID) (int, error) {
	lot, err := s.lotRepo.GetBySourceTransaction(ctx, txnID)
	if err != nil {
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok {
			return 0, nil // non-lot account, or no lot — nothing to catch up
		}
		return 0, err
	}
	return s.CatchUpSplitsForLot(ctx, lot.ID)
}

// securityHasSplitAction reports whether the security has any split or reverse
// split corporate action on record.
func (s *CorporateActionService) securityHasSplitAction(ctx context.Context, securityID types.ID) (bool, error) {
	return securityHasAction(ctx, s.caRepo, securityID, isSplitAction)
}
