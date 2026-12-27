package investment

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// Editing an investment transaction.
//
// Every method here is the same shape: heal the stored position/lot state in its
// own committed transaction, then — inside ONE transaction — reverse and delete
// the old row, re-create it from the new values, replay the rows after it, and
// reconcile the auto-price of
// the old row. replaceRow has that shape for the nine edits of one row;
// UpdateTransferShares has it for a pair. Re-creating through the ordinary
// create path is what keeps an edited transaction indistinguishable from one
// entered correctly the first time. The re-created row keeps the old row's
// status (carryStatus), and its place among the rows of its kind on its date
// when the date, and the account and security of its shares, are unchanged
// (editPlace). An average-cost position is replayed
// from the ledger, not reversed in steps, and in an account that tracks lots
// the rows that took shares from an edited purchase's lot take them again from
// the edited lot (edit_replay.go). So an edit that a later sell cannot
// support is refused and the original is left intact.

// EditService owns the ten edit entry points. It is the third and last type
// extracted out of investment.Service, and the only one that must share a
// transaction with the core rather than merely joining a caller's.
//
// It holds the core service and nothing else, which is mechanism 1 from design
// section 2.1: A holds B and rebinds it. That mechanism needs an ACYCLIC A -> B,
// and here it is acyclic by measurement — every Update* re-creates by calling a
// create method on the bound core (b.buy, b.sell, b.cashOp, ...), and nothing
// in the create path calls an Update*. A cycle could not be expressed this way:
// two types holding each other is a construction-order cycle whose InTx would
// recurse.
//
// The reverse helpers these methods depend on stay on Service, in reverse.go,
// because DeleteTransaction needs them too. That is why the old update_edit.go
// was split by owner rather than by file.
type EditService struct {
	core *Service
}

// NewEditService creates the edit family over an existing investment service.
func NewEditService(core *Service) *EditService {
	return &EditService{core: core}
}

// InTx returns a copy bound to tx by rebinding the ONE field it holds. Every
// write an edit performs goes through that core, so rebinding it is sufficient
// and is checkable at a glance — which is the point of holding one field.
//
// Binding matters here in a way it did not for the other two extractions: the
// core's runInTx JOINS when the core is already bound, so an edit invoked on a
// bound EditService runs inside the caller's transaction instead of opening a
// second one. Opening a second one would deadlock db.WithTx's mutex.
func (s *EditService) InTx(tx db.Queryer) *EditService {
	c := *s
	c.core = s.core.InTx(tx)
	return &c
}

// replaceRow is the body of each edit of one row. In one transaction it
// reverses what the old row did to the shares, deletes it, and writes the new
// row with create, so the edit either fully lands or the original is left
// intact. create gets the new row's place on its date (editPlace).
//
// The old row can be of any type that an edit can change: the TUI's type
// selector turns a buy that was entered by mistake into a dividend. The cash
// edits used to delete the old row without its reversal, which left a buy's
// shares and lot with no row behind them (HIGH-18). So every edit comes
// through here, and the reversal goes by the old row's own type.
//
// newType is the type of the row that create writes.
//
// securityID is the security whose shares the new row moves, and NilID for a
// row that moves none. create also gets taken, what the old row took from the
// lots of accountID and securityID (takenFromLots), so that a sell or a fee
// liquidation that names no lots can keep them (keptLotAllocations).
func (s *EditService) replaceRow(ctx context.Context,
	newType TransactionType,
	oldID, accountID, securityID types.ID,
	date types.Date,
	create func(b *Service, placedAt types.Timestamp, taken []SellLotAllocation) (*Transaction, error),
) (*Transaction, error) {
	// The heals below commit on their own, so the checks of the row and of the
	// account run before them: an edit that these refuse writes nothing.
	old, err := s.core.loadEditable(ctx, oldID)
	if err != nil {
		return nil, err
	}
	if err := s.core.requireInvestmentAccount(ctx, accountID); err != nil {
		return nil, err
	}
	var pairs [][2]types.ID
	if securityID != types.NilID {
		pairs = append(pairs, [2]types.ID{accountID, securityID})
	}
	if old.movesShares() {
		pairs = append(pairs, [2]types.ID{old.AccountID, old.SecurityID.ID})
	}
	if err := s.core.healForEdit(ctx, pairs); err != nil {
		return nil, err
	}
	if s.core.tx == nil {
		return inOwnTx(ctx, s.core, func(b *Service) (*Transaction, error) {
			return NewEditService(b).replaceRow(ctx, newType, oldID, accountID, securityID, date, create)
		})
	}

	b := s.core
	var newTxn *Transaction
	if err := b.keepSentBases(ctx, pairs, func() error {
		// The reversal deletes the old row's lot and the record of what it
		// took from its lots, so read them first.
		oldLot, err := b.lotOpenedBy(ctx, old)
		if err != nil {
			return err
		}
		keepsLot := oldLot != nil && buysShares(old.Type) && buysShares(newType) &&
			old.AccountID == accountID && old.SecurityID.ID == securityID
		taken, err := b.takenFromLots(ctx, old, accountID, securityID)
		if err != nil {
			return err
		}
		var kept []*Lot
		if keepsLot {
			if kept, err = b.lotsToReplayOnto(ctx, old); err == nil {
				oldLot = kept[0]
			}
		} else {
			err = b.reverseTxnEffects(ctx, old)
		}
		if err != nil {
			return err
		}
		if err := b.repo.Delete(ctx, oldID); err != nil {
			return fmt.Errorf("failed to delete transaction for edit: %w", err)
		}
		if newTxn, err = create(b, editPlace(old, date, accountID, securityID), taken); err != nil {
			return err
		}
		if err := b.carrySplits(ctx, old, oldLot, newTxn); err != nil {
			return err
		}
		if keepsLot {
			if err := b.replayOntoLots(ctx, kept, newTxn); err != nil {
				return err
			}
		}
		if err := b.carryStatus(ctx, old, newTxn); err != nil {
			return err
		}
		return b.resyncEditedFrom(ctx, old, newTxn)
	}); err != nil {
		return nil, err
	}
	if err := b.cleanupAutoPriceOf(ctx, old); err != nil {
		return nil, err
	}
	return newTxn, nil
}

// UpdateBuy replaces the row oldID with a buy (replaceRow).
func (s *EditService) UpdateBuy(ctx context.Context,
	oldID types.ID,
	accountID, securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
) (*Transaction, error) {
	return s.replaceRow(ctx, TransactionTypeBuy, oldID, accountID, securityID, date, func(b *Service, placedAt types.Timestamp, _ []SellLotAllocation) (*Transaction, error) {
		return b.buy(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, placedAt)
	})
}

// UpdateSell replaces the row oldID with a sell (replaceRow). With no
// lotAllocations, on an account that tracks lots, the sell keeps the lots
// that the old row took from as far as they go and takes any other shares
// FIFO (lotsOrFIFO).
func (s *EditService) UpdateSell(ctx context.Context,
	oldID types.ID,
	accountID, securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
	lotAllocations []SellLotAllocation,
) (*Transaction, error) {
	return s.replaceRow(ctx, TransactionTypeSell, oldID, accountID, securityID, date, func(b *Service, placedAt types.Timestamp, taken []SellLotAllocation) (*Transaction, error) {
		return b.sell(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, lotAllocations, taken, placedAt)
	})
}

// UpdateFeeLiquidation replaces the row oldID with a fee liquidation
// (replaceRow). With no lotAllocations, on an account that tracks lots, it
// keeps the old row's lots as a sell does (lotsOrFIFO). The allocation
// comes from the post-reverse lot state: on the bound service its lookups see
// the uncommitted reverse, so growing the share count past the pre-reverse
// remaining works.
func (s *EditService) UpdateFeeLiquidation(ctx context.Context,
	oldID types.ID,
	accountID, securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	commission types.Money,
	memo string,
	lotAllocations []SellLotAllocation,
) (*Transaction, error) {
	return s.replaceRow(ctx, TransactionTypeFeeLiquidation, oldID, accountID, securityID, date, func(b *Service, placedAt types.Timestamp, taken []SellLotAllocation) (*Transaction, error) {
		return b.feeLiquidation(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, commission, memo, lotAllocations, taken, placedAt)
	})
}

// UpdateReinvestDividend replaces the row oldID with a reinvested dividend
// (replaceRow).
func (s *EditService) UpdateReinvestDividend(ctx context.Context,
	oldID types.ID,
	accountID, securityID types.ID,
	date types.Date,
	shares types.Quantity,
	totalAmount *types.Money,
	pricePerShare *types.Money,
	memo string,
) (*Transaction, error) {
	return s.replaceRow(ctx, TransactionTypeReinvestDividend, oldID, accountID, securityID, date, func(b *Service, placedAt types.Timestamp, _ []SellLotAllocation) (*Transaction, error) {
		return b.reinvestDividend(ctx, accountID, securityID, date, shares, totalAmount, pricePerShare, memo, placedAt)
	})
}

// UpdateDividend replaces the row oldID with a cash dividend (replaceRow).
func (s *EditService) UpdateDividend(ctx context.Context,
	oldID types.ID,
	accountID, securityID types.ID,
	date types.Date,
	amount types.Money,
	memo string,
) (*Transaction, error) {
	return s.updateCash(ctx, TransactionTypeDividend, oldID, accountID, types.NullableID{ID: securityID, Valid: true}, date, amount, memo)
}

// UpdateDeposit replaces the row oldID with a deposit (replaceRow).
func (s *EditService) UpdateDeposit(ctx context.Context, oldID types.ID, accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.updateCash(ctx, TransactionTypeDeposit, oldID, accountID, types.NullableID{}, date, amount, memo)
}

// UpdateWithdrawal replaces the row oldID with a withdrawal (replaceRow).
func (s *EditService) UpdateWithdrawal(ctx context.Context, oldID types.ID, accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.updateCash(ctx, TransactionTypeWithdrawal, oldID, accountID, types.NullableID{}, date, amount, memo)
}

// UpdateFee replaces the row oldID with a fee (replaceRow).
func (s *EditService) UpdateFee(ctx context.Context, oldID types.ID, accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.updateCash(ctx, TransactionTypeFee, oldID, accountID, types.NullableID{}, date, amount, memo)
}

// UpdateInterest replaces the row oldID with an interest row (replaceRow).
func (s *EditService) UpdateInterest(ctx context.Context, oldID types.ID, accountID types.ID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.updateCash(ctx, TransactionTypeInterest, oldID, accountID, types.NullableID{}, date, amount, memo)
}

// updateCash replaces the row oldID with a cash-only row of the given type.
func (s *EditService) updateCash(ctx context.Context, txnType TransactionType, oldID, accountID types.ID, securityID types.NullableID, date types.Date, amount types.Money, memo string) (*Transaction, error) {
	return s.replaceRow(ctx, txnType, oldID, accountID, types.NilID, date, func(b *Service, placedAt types.Timestamp, _ []SellLotAllocation) (*Transaction, error) {
		return b.cashOp(ctx, txnType, accountID, securityID, date, amount, memo, placedAt)
	})
}

// UpdateTransferShares edits an existing share transfer between two
// investment accounts. Both sides are reversed before creating the new pair.
// With no lotAllocations, from a source that tracks lots, the new pair keeps
// the lots that the old sending leg took from as far as they go and takes
// any other shares FIFO (lotsOrFIFO).
//
// oldSourceTxnID must be the sending leg of an intact pair. The receiving leg
// is refused with a ShareTransferDestinationLegError: callers pass the
// account the edit starts from as the new source, so an edit begun on the
// destination would reverse the transfer's direction. A pair that is not
// intact — no other account on the row, no other leg, or a leg in another
// account — is refused with a BrokenShareTransferError before anything is
// reversed, so a missing leg can no longer leave its shares behind.
func (s *EditService) UpdateTransferShares(ctx context.Context,
	oldSourceTxnID types.ID,
	sourceAccountID, destAccountID types.ID,
	date types.Date,
	securityID types.ID,
	shares types.Quantity,
	memo string,
	lotAllocations []SellLotAllocation,
) (*ShareTransferResult, error) {
	srcOld, err := s.core.repo.GetByID(ctx, oldSourceTxnID)
	if err != nil {
		return nil, fmt.Errorf("failed to load source transfer for edit: %w", err)
	}
	if !srcOld.TransferID.Valid || srcOld.Type != TransactionTypeTransferShares {
		return nil, fmt.Errorf("UpdateTransferShares: txn %s is not a share transfer", oldSourceTxnID)
	}
	dstOld, err := s.core.shareTransferCounterpart(ctx, srcOld)
	if err != nil {
		return nil, err
	}
	for _, leg := range []*Transaction{srcOld, dstOld} {
		if err := refuseReconciled(leg); err != nil {
			return nil, err
		}
	}

	// A closed account is frozen — refuse before any destructive reverse/delete.
	// Guard both legs of the existing transfer and both new target accounts,
	// mirroring the transfer owner's checkTransferEditable. A share-only
	// account can be closed (the balance check is cash-only), so the old
	// destination must be checked or its leg would be silently reversed/deleted
	// below.
	for _, id := range []types.ID{srcOld.AccountID, dstOld.AccountID, sourceAccountID, destAccountID} {
		if err := s.core.ensureAccountOpen(ctx, id); err != nil {
			return nil, err
		}
	}

	// The new pair must join two accounts of one currency. transferShares
	// checks that too, but only inside the edit's transaction, after the heals
	// below have committed on their own: a refused edit wrote them.
	srcAcct, err := s.core.getInvestmentAccount(ctx, sourceAccountID)
	if err != nil {
		return nil, err
	}
	dstAcct, err := s.core.getInvestmentAccount(ctx, destAccountID)
	if err != nil {
		return nil, err
	}
	if err := account.CheckTransferCurrency(srcAcct, dstAcct); err != nil {
		return nil, err
	}

	// Heal every account/security pair the edit touches, old and new, each in
	// its own committed tx before the edit tx, mirroring what TransferShares
	// does when called standalone. Reverse must run on repaired lots of the
	// OLD accounts; the bound TransferShares inside the tx skips its re-heal,
	// so the NEW accounts are repaired here too.
	oldSecurityID := srcOld.SecurityID.ID
	pairs := [][2]types.ID{
		{srcOld.AccountID, oldSecurityID},
		{dstOld.AccountID, oldSecurityID},
		{sourceAccountID, securityID},
		{destAccountID, securityID},
	}
	if err := s.core.healForEdit(ctx, pairs); err != nil {
		return nil, err
	}
	if s.core.tx == nil {
		return inOwnTx(ctx, s.core, func(b *Service) (*ShareTransferResult, error) {
			return NewEditService(b).UpdateTransferShares(ctx, oldSourceTxnID, sourceAccountID, destAccountID, date, securityID, shares, memo, lotAllocations)
		})
	}

	placedAt := editPlace(srcOld, date, sourceAccountID, securityID)
	if dstOld.AccountID != destAccountID {
		// The receiving leg is new to its account (editPlace).
		placedAt = types.Now()
	}

	// Reverse both legs, delete both old rows, and create the new pair in one
	// transaction — the edit fully lands or the original pair is left intact.
	b := s.core
	var result *ShareTransferResult
	if err := b.keepSentBases(ctx, pairs, func() error {
		oldLot, err := b.lotOpenedBy(ctx, dstOld)
		if err != nil {
			return err
		}
		taken, err := b.takenFromLots(ctx, srcOld, sourceAccountID, securityID)
		if err != nil {
			return err
		}
		if err := b.reverseTxnEffects(ctx, srcOld); err != nil {
			return err
		}
		// The lots that the old receiving leg opened stay when the new one
		// opens lots of the security in the same account: later rows can
		// have taken shares from them.
		keepsLots := dstAcct.TrackLots && dstOld.AccountID == destAccountID && oldSecurityID == securityID
		var kept []*Lot
		if keepsLots {
			if kept, err = b.lotsToReplayOnto(ctx, dstOld); err == nil && len(kept) == 1 {
				oldLot = kept[0]
			}
		} else {
			err = b.reverseTxnEffects(ctx, dstOld)
		}
		if err != nil {
			return err
		}
		if err := b.repo.Delete(ctx, dstOld.ID); err != nil {
			return fmt.Errorf("failed to delete destination transfer for edit: %w", err)
		}
		if err := b.repo.Delete(ctx, oldSourceTxnID); err != nil {
			return fmt.Errorf("failed to delete source transfer for edit: %w", err)
		}
		var terr error
		result, terr = b.transferShares(ctx, sourceAccountID, destAccountID, securityID, date, shares, memo, lotAllocations, taken, placedAt, dstOld, oldLot)
		if terr != nil {
			return terr
		}
		if keepsLots {
			if err := b.replayOntoLots(ctx, kept, result.DestinationTransaction); err != nil {
				return err
			}
		}
		// Each side clears on its own, so each leg keeps its own status.
		if err := b.carryStatus(ctx, srcOld, result.SourceTransaction); err != nil {
			return err
		}
		if err := b.carryStatus(ctx, dstOld, result.DestinationTransaction); err != nil {
			return err
		}
		// TransferShares replays the new pairs; an edit that moves the
		// transfer to another account or security leaves the old pairs too.
		return b.resyncAverageCostPositions(ctx,
			[2]types.ID{srcOld.AccountID, oldSecurityID},
			[2]types.ID{dstOld.AccountID, oldSecurityID},
		)
	}); err != nil {
		return nil, err
	}
	return result, nil
}

// editPlace is the CreatedAt of the row an edit writes, which orders it among
// the rows of its kind on its date (sortLedger). An edit that keeps the date
// keeps the old row's place, so the register and a lot backfill keep the
// order the rows were entered in. An edit that moves the row goes after the
// rows of its kind already on its new date. The ledger order puts additions
// before removals, so neither place can put a buy after a same-day sell
// (HIGH-14).
//
// accountID and securityID are the account of the new row and the security
// whose shares it moves (NilID for a row that moves none). A row that moves
// shares keeps the old place only when the old row moved shares of the same
// security in the same account. Otherwise the row is new to that ledger, and
// its CreatedAt is also when it got there: a replay reads a CreatedAt before
// a merger or a spin-off as a row that was there when the action ran
// (actionsMatchLedger), so a dividend dated after a spin-off and edited into
// a sale must not keep the place of the dividend.
func editPlace(old *Transaction, date types.Date, accountID, securityID types.ID) types.Timestamp {
	if !date.Time().Equal(old.Date.Time()) {
		return types.Now()
	}
	if securityID != types.NilID && (!old.movesShares() || old.AccountID != accountID || old.SecurityID.ID != securityID) {
		return types.Now()
	}
	return old.CreatedAt
}

// carryStatus gives row, which an edit wrote in place of old, the status that
// old had. A cleared row is one that the account's statement shows, and an
// edit of its memo does not change that. An account clears its rows against
// its own statement, so a row that the edit moved to another account starts
// pending there.
func (s *Service) carryStatus(ctx context.Context, old, row *Transaction) error {
	if row.AccountID != old.AccountID || row.Status == old.Status {
		return nil
	}
	if err := s.repo.UpdateStatus(ctx, row.ID, old.Status); err != nil {
		return fmt.Errorf("failed to keep the status of the edited row: %w", err)
	}
	row.Status = old.Status
	return nil
}

// healForEdit heals each (account, security) pair that an edit touches, old
// and new, before the edit's transaction opens. The reversal reads the old
// pair's lots, and the create methods skip their own heal on a bound service.
//
// A ledger that is short of shares cannot heal. The edit can be what repairs
// it, so that does not stop the edit. An account that does not track lots
// replays the ledger after the edit's writes, which refuses an edit that leaves
// it short; in one that does, each removal is checked against its lots.
func (s *Service) healForEdit(ctx context.Context, pairs [][2]types.ID) error {
	healed := make(map[[2]types.ID]bool, len(pairs))
	for _, p := range pairs {
		if healed[p] {
			continue
		}
		healed[p] = true
		err := s.healInOwnTx(ctx, p[0], p[1])
		if _, short := errors.AsType[*LedgerShortOfSharesError](err); short {
			continue
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// resyncEditedFrom replays the old row's average-cost position after an edit
// that took its shares away: the row moved to another account or security, or
// its new type moves no shares. The create step replays the new row's pair.
func (s *Service) resyncEditedFrom(ctx context.Context, old, row *Transaction) error {
	if !old.movesShares() {
		return nil
	}
	if row.movesShares() && row.AccountID == old.AccountID && row.SecurityID.ID == old.SecurityID.ID {
		return nil
	}
	return s.resyncAverageCostPositions(ctx, [2]types.ID{old.AccountID, old.SecurityID.ID})
}

// shareTransferCounterpart checks that src is the sending leg of an intact
// share transfer and returns the receiving leg. The pair is found by
// transfer_id, not by listing the other account's rows.
func (s *Service) shareTransferCounterpart(ctx context.Context, src *Transaction) (*Transaction, error) {
	broken := func(reason string) error {
		return &BrokenShareTransferError{ID: src.ID.String(), TransferID: src.TransferID.ID.String(), Reason: reason}
	}
	if !src.TransferAccountID.Valid {
		return nil, broken("the row names no other account")
	}
	if !src.SecurityID.Valid {
		return nil, broken("the row names no security")
	}
	switch {
	case src.IsShareTransferDestination():
		return nil, &ShareTransferDestinationLegError{
			ID:              src.ID.String(),
			TransferID:      src.TransferID.ID.String(),
			SourceAccountID: src.TransferAccountID.ID,
		}
	case !src.IsShareTransferSource():
		return nil, broken("it has no cost basis, so its direction is unknown")
	}

	legs, err := s.repo.ListByTransferID(ctx, src.TransferID.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to load share transfer legs: %w", err)
	}
	var others []*Transaction
	for _, t := range legs {
		if t.ID != src.ID {
			others = append(others, t)
		}
	}
	if len(others) != 1 {
		return nil, broken(fmt.Sprintf("it has %d other legs, want 1", len(others)))
	}
	dst := others[0]
	if dst.AccountID != src.TransferAccountID.ID || !dst.IsShareTransferDestination() {
		return nil, broken("the other leg is not the receiving side in the named account")
	}
	return dst, nil
}
