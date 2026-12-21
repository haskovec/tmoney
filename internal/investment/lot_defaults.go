package investment

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// The lots that a sell, a fee liquidation or a share transfer takes its
// shares from, in an account that tracks lots, when the caller names none.
// The rules are here, in the service, so that the CLI and the TUI share them
// (HIGH-42, from the owner's decision). A caller that names lots gets those
// lots (allocatedLots checks them).

// lotsOrFIFO gives lotAllocations when the caller names lots or acct does not
// track lots. Otherwise it gives the shares first in, first out from the lots
// of the security that are open on date: the lot with the oldest purchase
// first. A new row takes its shares this way; a sell and a share transfer
// with no lot used to be refused ("lot allocations required"). It gives an
// *InsufficientSharesError when those lots hold fewer shares.
//
// A bound service reads the lots in its transaction, so an edit, which
// reverses the old row before it writes the new row, sees the shares that the
// old row took given back.
func (s *Service) lotsOrFIFO(acct *account.Account, securityID types.ID, date types.Date, shares types.Quantity, lotAllocations []SellLotAllocation) ([]SellLotAllocation, error) {
	if !acct.TrackLots || len(lotAllocations) > 0 {
		return lotAllocations, nil
	}
	open, err := s.lotRepo.ListOpenOn(acct.ID, securityID, date)
	if err != nil {
		return nil, fmt.Errorf("failed to load the open lots for a FIFO allocation: %w", err)
	}
	return fifoLotAllocations(securityID, open, shares)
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
// security, or a buy that the TUI turns into a sell) gets nil, and the write
// takes its shares FIFO (lotsOrFIFO). It must run on a service bound to the
// edit's transaction, after the reversal of the old row, so that the lots
// have the shares that the old row took back.
func (s *Service) keptLotAllocations(taken []SellLotAllocation, accountID, securityID types.ID, date types.Date, shares types.Quantity) ([]SellLotAllocation, error) {
	if len(taken) == 0 {
		return nil, nil
	}
	tookFrom := make(map[types.ID]types.Quantity, len(taken))
	for _, t := range taken {
		sum, ok := tookFrom[t.LotID]
		if !ok {
			sum = types.ZeroQuantity
		}
		tookFrom[t.LotID] = sum.Add(t.Shares)
	}
	open, err := s.lotRepo.ListOpenOn(accountID, securityID, date)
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

// editAllocations gives the lot allocations of an edited sell, fee
// liquidation or share transfer: lotAllocations when the caller names lots,
// else the old row's own lots as far as they go (keptLotAllocations). nil
// lets the write take the shares FIFO (lotsOrFIFO).
func (s *Service) editAllocations(lotAllocations, taken []SellLotAllocation, accountID, securityID types.ID, date types.Date, shares types.Quantity) ([]SellLotAllocation, error) {
	if len(lotAllocations) > 0 {
		return lotAllocations, nil
	}
	return s.keptLotAllocations(taken, accountID, securityID, date, shares)
}
