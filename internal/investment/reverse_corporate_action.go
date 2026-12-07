package investment

import (
	"fmt"
	"slices"
	"strings"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/types"
)

// Undoing a row that a corporate action ran after (CRIT-17).
//
// A delete, and an edit, which reverses its row first, undo a row's effect on
// the lots or the position. A split, a spin-off or a merger of the security
// that ran after the row changed them too, so the reversal must agree with
// it:
//
//   - A split scales only the open lots. A lot that was closed when a split
//     ran keeps the units of before it, so before a reversal opens it again,
//     the lot gets each split it missed (catchUpClosedLot). The lot is then
//     what the splits would have made of it if it had been open.
//   - A spin-off and a merger cannot be given to one lot later: a spin-off
//     gives the account shares of the new security for the shares it held,
//     and a merger closes the lots and opens lots of the target. A row of a
//     lot-tracked account that one of them applies to cannot be undone alone,
//     and is refused (refuseLotRowBeforeAction).
//   - A position that does not track lots and that no replay can rebuild is
//     changed in steps, in the units and at the cost of the row. A row dated
//     on or before a split, a spin-off or a merger of the security, or a
//     merger or a spin-off that gave the security shares, cannot be undone
//     that way, and is refused (refuseStepBeforeAction). The lots that such
//     an action gives a target are new lots, so a lot-tracked target is not
//     refused.

// actionsOn returns the corporate actions whose subject is the security, in
// the order that ListBySecurity gives: by action date. A spin-off's new
// security and a merger's target are not their subject.
func (s *Service) actionsOn(securityID types.ID) ([]*CorporateAction, error) {
	actions, err := s.corporateActionRepo.ListBySecurity(securityID)
	if err != nil {
		return nil, fmt.Errorf("failed to list corporate actions: %w", err)
	}
	return slices.DeleteFunc(actions, func(ca *CorporateAction) bool { return ca.SecurityID != securityID }), nil
}

// onOrAfter reports whether the action is dated on or after the row. A row on
// the action's date comes before the action, as in a replay.
func onOrAfter(ca *CorporateAction, date types.Date) bool {
	return !ca.ActionDate.Time().Before(date.Time())
}

// refuseLotRowBeforeAction refuses to undo a row of a lot-tracked account
// that is dated on or before a spin-off or a merger of its security. The
// action changed the lots after the row, and that change cannot be undone
// with the row alone. A split is not refused: an open lot is in its units,
// and a closed lot gets it before it opens again.
func (s *Service) refuseLotRowBeforeAction(txn *Transaction) error {
	actions, err := s.actionsOn(txn.SecurityID.ID)
	if err != nil {
		return err
	}
	for _, ca := range actions {
		if (ca.ActionType == ActionTypeSpinOff || ca.ActionType == ActionTypeMerger) && onOrAfter(ca, txn.Date) {
			return lotRowBeforeActionError(txn, ca)
		}
	}
	return nil
}

func lotRowBeforeActionError(txn *Transaction, ca *CorporateAction) *LotRowBeforeCorporateActionError {
	return &LotRowBeforeCorporateActionError{
		TxnID:      txn.ID.String(),
		TxnType:    txn.Type,
		Date:       txn.Date,
		ActionType: ca.ActionType,
		ActionDate: ca.ActionDate,
	}
}

// refuseStepBeforeAction refuses to undo, in steps on the stored position, a
// row dated on or before a split, a spin-off or a merger of its security, or
// a merger or a spin-off that gave shares to it (its target, or its new
// security). A step adds or removes the row's shares at the row's cost, but
// the action changed the shares or the cost of the position after the row:
// shares that a merger or a spin-off added at their own cost changed the
// average that a sale's shares would come back at.
func (s *Service) refuseStepBeforeAction(txn *Transaction) error {
	actions, err := s.corporateActionRepo.ListBySecurity(txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("failed to list corporate actions: %w", err)
	}
	for _, ca := range actions {
		if onOrAfter(ca, txn.Date) {
			return &UnreplayableReversalError{
				TxnID: txn.ID.String(),
				Type:  txn.Type,
				Reason: fmt.Sprintf("the %s on %s changed the position after it",
					strings.ToLower(ca.ActionType.DisplayName()), ca.ActionDate),
			}
		}
	}
	return nil
}

// catchUpClosedLot gives a closed lot each split of its security that ran
// while the lot was closed, before a reversal of txn opens the lot again. A
// split dated before the lot's purchase does not apply to it, as in
// adjustLots. The splits are applied in the order they ran, with the same
// arithmetic as adjustLots, and they scale the lot_shares of every junction
// on the lot, txn's too. A spin-off or a merger that ran while the lot was
// closed cannot be given to it, so the reversal is refused. scaled reports
// whether the lot changed.
func (s *Service) catchUpClosedLot(lot *Lot, txn *Transaction) (scaled bool, err error) {
	closedAt, ok, err := s.transactionLotRepo.LastTakenAt(lot.ID)
	if err != nil || !ok {
		return false, err
	}
	actions, err := s.actionsOn(lot.SecurityID)
	if err != nil {
		return false, err
	}
	var missed []*CorporateAction
	for _, ca := range actions {
		if !ca.CreatedAt.Time().After(closedAt.Time()) || ca.ActionDate.Time().Before(lot.PurchaseDate.Time()) {
			continue // it ran while the lot was open, or it does not apply to the lot
		}
		if !isSplitAction(ca.ActionType) {
			return false, lotRowBeforeActionError(txn, ca)
		}
		missed = append(missed, ca)
	}
	slices.SortStableFunc(missed, func(a, b *CorporateAction) int {
		return a.CreatedAt.Time().Compare(b.CreatedAt.Time())
	})
	for _, ca := range missed {
		params, err := ParseSplitParams(ca.Parameters)
		if err != nil {
			return false, fmt.Errorf("failed to parse split params for action %s: %w", ca.ID, err)
		}
		ratio := params.Ratio()
		if err := scaleLot(s.lotRepo, s.transactionLotRepo, lot,
			alpacadecimal.NewFromFloat(ratio), alpacadecimal.NewFromFloat(1.0/ratio)); err != nil {
			return false, err
		}
	}
	return len(missed) > 0, nil
}
