package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// The lots that a sell, a fee liquidation or a share transfer takes its
// shares from, in an account that tracks lots, when the caller names none.
// The rules are here, in the service, so that the CLI and the TUI share them
// (HIGH-42, from the owner's decision). A caller that names lots gets those
// lots (allocatedLots checks them).

// lotsOrFIFO gives the lots of a sell, a fee liquidation or a share transfer
// (txnType) of shares on date. It gives lotAllocations when the caller names
// lots or acct does not track lots. Otherwise:
//
//   - A new row (taken is empty) takes the shares first in, first out from
//     the lots of the security that are open on date: the lot with the
//     oldest purchase first. A sell and a share transfer with no lot used to
//     be refused ("lot allocations required").
//   - An edit (taken is what the old row took, takenFromLots) keeps the row's
//     own lots as far as they go (keptLotAllocations).
//
// It gives an *InsufficientSharesError when those lots hold fewer shares.
// The callers run it after their checks of the input (the amounts, the
// account's opening date, a merger or spin-off that blocks the row), so that
// this error cannot hide the error of a bad input (HIGH-42, from the PR
// review). For the same reason it checks a split or spin-off that the row is
// dated before (refuseLotSaleBeforeAction) before it chooses lots, as
// allocatedLots does for named lots.
//
// A bound service reads the lots in its transaction, so an edit, which
// reverses the old row before it writes the new row, sees the shares that the
// old row took given back.
func (s *Service) lotsOrFIFO(ctx context.Context, txnType TransactionType, acct *account.Account, securityID types.ID, date types.Date, shares types.Quantity, lotAllocations, taken []SellLotAllocation) ([]SellLotAllocation, error) {
	if !acct.TrackLots {
		return lotAllocations, nil
	}
	if len(lotAllocations) > 0 {
		return storableAllocations(lotAllocations)
	}
	if err := refuseLotSaleBeforeAction(ctx, s.corporateActionRepo, txnType, securityID, date); err != nil {
		return nil, err
	}
	if len(taken) > 0 {
		return s.keptLotAllocations(ctx, taken, acct.ID, securityID, date, shares)
	}
	open, err := s.lotRepo.ListOpenOn(ctx, acct.ID, securityID, date)
	if err != nil {
		return nil, fmt.Errorf("failed to load the open lots for a FIFO allocation: %w", err)
	}
	return fifoLotAllocations(securityID, open, shares)
}

// storableAllocations returns the allocations with their shares as the columns
// keep them. allocatedLots then checks that these add up to the row's shares:
// 0.123456785 and 0.376543215 add up to 0.5, but would be stored as
// 0.50000001. It refuses one that rounds to 0 shares, because a transfer
// opened a lot of 0 shares for it.
func storableAllocations(allocs []SellLotAllocation) ([]SellLotAllocation, error) {
	out := make([]SellLotAllocation, len(allocs))
	for i, a := range allocs {
		if err := checkStorableShares(a.Shares); err != nil {
			return nil, fmt.Errorf("lot %s allocation: %w", a.LotID, err)
		}
		out[i] = SellLotAllocation{LotID: a.LotID, Shares: roundShares(a.Shares)}
	}
	return out, nil
}

// keptLotAllocations gives the lots of an edit that names no lots. taken is
// what the old row took from its lots (takenFromLots, read before the
// reversal). The edit keeps the row's own lots as far as they go:
//
//   - It takes from each lot that the row took from, up to what the row took
//     from it, the lot with the oldest purchase first, until it has the
//     shares. So an edit that keeps the shares keeps the row's allocation,
//     and an edit to fewer shares gives back the newest lots first.
//   - With more shares than the row took, it takes the rest first in, first
//     out from the lots that are open on date, as a new row does.
//
// Only lots that are open on date count, so an edit that moves the row before
// one of its lots was bought takes those shares from other lots. An edit of a
// row that took from no lot of the account and security (an edit to another
// security, or a buy that the TUI turns into a sell) has no taken, and
// lotsOrFIFO takes its shares FIFO. It must run on a service bound to the
// edit's transaction, after the reversal of the old row, so that the lots
// have the shares that the old row took back. taken has one entry for each
// lot (takenFromLots).
func (s *Service) keptLotAllocations(ctx context.Context, taken []SellLotAllocation, accountID, securityID types.ID, date types.Date, shares types.Quantity) ([]SellLotAllocation, error) {
	tookFrom := make(map[types.ID]types.Quantity, len(taken))
	for _, t := range taken {
		tookFrom[t.LotID] = t.Shares
	}
	open, err := s.lotRepo.ListOpenOn(ctx, accountID, securityID, date)
	if err != nil {
		return nil, fmt.Errorf("failed to load the open lots for a FIFO allocation: %w", err)
	}

	use := make([]types.Quantity, len(open))
	remaining := shares
	takeFrom := func(i int, limit types.Quantity) {
		take := limit
		if take.Cmp(remaining) > 0 {
			take = remaining
		}
		if !take.IsPositive() {
			return
		}
		use[i] = use[i].Add(take)
		remaining = remaining.Sub(take)
	}
	for i, lot := range open {
		use[i] = types.ZeroQuantity
		if own, ok := tookFrom[lot.ID]; ok {
			if own.Cmp(lot.Shares) > 0 {
				own = lot.Shares
			}
			takeFrom(i, own)
		}
	}
	for i, lot := range open {
		takeFrom(i, lot.Shares.Sub(use[i]))
	}
	if remaining.IsPositive() {
		return nil, &InsufficientSharesError{
			SecurityID: securityID.String(),
			Available:  shares.Sub(remaining),
			Requested:  shares,
		}
	}

	var allocs []SellLotAllocation
	for i, lot := range open {
		if use[i].IsPositive() {
			allocs = append(allocs, SellLotAllocation{LotID: lot.ID, Shares: use[i]})
		}
	}
	return allocs, nil
}
