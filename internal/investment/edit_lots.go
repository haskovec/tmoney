package investment

import (
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// errEditLotsRead ends the transaction of LotsForEdit. It is not an error for
// the caller: it makes db.WithTx roll back the reversal that the read needed.
var errEditLotsRead = errors.New("investment: the lots of an edit were read")

// LotsForEdit gives the lots that an edit of the row oldID can take shares of
// securityID from in accountID. These are the lots that are open after the
// edit reverses the row, oldest purchase first, with their shares and cost at
// that point. taken is what the row itself took from each lot, in the units of
// the row, so that a form can show the row's own allocation again. taken is
// empty when the row took no shares from lots of accountID in securityID.
//
// An edit reverses the old row before it takes shares for the new row
// (replaceRow, UpdateTransferShares). Thus a lot that the row closed is open
// again for the edit, and a lot that the row took shares from has them back.
// The lots that are open now do not show this. A form built from them could
// not enter the row's own allocation again, and refused an edit of a sale that
// closed its lots (HIGH-42).
//
// The read reverses the row in a transaction and then rolls the transaction
// back, so it writes nothing. It refuses what the edit refuses before its
// first write (editableLegs). It cannot join the transaction of a caller,
// because its rollback would undo the work of the caller.
func (s *EditService) LotsForEdit(oldID, accountID, securityID types.ID) (lots []*Lot, taken []SellLotAllocation, err error) {
	if s.core.tx != nil {
		return nil, nil, errors.New("LotsForEdit cannot run in the transaction of a caller")
	}
	err = s.core.db.WithTx(func(tx db.Queryer) error {
		b := s.core.InTx(tx)
		legs, err := b.editableLegs(oldID)
		if err != nil {
			return err
		}
		if taken, err = b.takenFromLots(legs[0], accountID, securityID); err != nil {
			return err
		}
		for _, leg := range legs {
			if err := b.reverseTxnEffects(leg); err != nil {
				return err
			}
		}
		if lots, err = b.lotRepo.ListByAccountAndSecurity(accountID, securityID, false); err != nil {
			return err
		}
		return errEditLotsRead
	})
	if errors.Is(err, errEditLotsRead) {
		return lots, taken, nil
	}
	return nil, nil, err
}

// editableLegs loads the row oldID and the rows that an edit of it reverses,
// with the checks that the edit runs before it reverses them. A share transfer
// gives its sending leg first and then its receiving leg, and is refused as
// UpdateTransferShares refuses it: from its receiving leg, when the pair is
// not whole, when a leg is reconciled, or when a leg is in a closed account.
// Any other row is refused as replaceRow refuses it (loadEditable).
func (s *Service) editableLegs(oldID types.ID) ([]*Transaction, error) {
	old, err := s.repo.GetByID(oldID)
	if err != nil {
		return nil, fmt.Errorf("failed to load transaction for edit: %w", err)
	}
	if old.Type != TransactionTypeTransferShares || !old.TransferID.Valid {
		old, err = s.loadEditable(oldID)
		if err != nil {
			return nil, err
		}
		return []*Transaction{old}, nil
	}
	dst, err := s.shareTransferCounterpart(old)
	if err != nil {
		return nil, err
	}
	legs := []*Transaction{old, dst}
	for _, leg := range legs {
		if err := refuseReconciled(leg); err != nil {
			return nil, err
		}
		if err := s.ensureAccountOpen(leg.AccountID); err != nil {
			return nil, err
		}
	}
	return legs, nil
}

// takenFromLots gives the shares that row took from each lot, in the units of
// row, when row is in accountID and moves shares of securityID; nil otherwise.
// Only a row that takes shares from lots has junction rows: a sell, a fee
// liquidation and the sending leg of a share transfer.
func (s *Service) takenFromLots(row *Transaction, accountID, securityID types.ID) ([]SellLotAllocation, error) {
	if row.AccountID != accountID || !row.SecurityID.Valid || row.SecurityID.ID != securityID {
		return nil, nil
	}
	junctions, err := s.transactionLotRepo.GetByTransaction(row.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to load the lots of transaction %s: %w", row.ID, err)
	}
	var taken []SellLotAllocation
	for _, j := range junctions {
		taken = append(taken, SellLotAllocation{LotID: j.LotID, Shares: j.Shares})
	}
	return taken, nil
}
