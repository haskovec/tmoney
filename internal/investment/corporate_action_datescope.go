package investment

import (
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// Dating a merger or a spin-off (HIGH-17).
//
// A merger and a spin-off apply to the shares held on their date, as a split
// does: a row on the date comes before the action, and a row after it is in
// the state after it. They used to change each lot and position that was
// there when they ran, whatever their date. A spin-off recorded after a
// later buy cut the cost of the bought lot and gave it shares of the new
// security, and an account that bought its first shares after the spin-off
// date got the same.
//
// The holdings on the date are, in an account that tracks lots, the lots that
// were open on the date (ListOpenOnBySecurity: a lot that a row dated after
// the date opened is left alone), and in an account that does not track
// lots, the stored position when the ledger held shares on the date
// (sharesHeldOn).
//
// What tmoney cannot give the action is refused before any write
// (ActionBeforeLaterEventError):
//
//   - A corporate action of the source dated after the date. A split put the
//     lots and positions in other units, a spin-off moved part of their
//     cost, and a merger exchanged them.
//   - A corporate action of the target dated on or after the date. The rows
//     that the action writes for the target are dated on the date, and a row
//     on an action's date comes before it, but the lots and the positions
//     that those rows open would not get it.
//   - For a merger, a row of the source dated after the date that adds or
//     removes shares. The source is gone after the merger, so such a row has
//     no place after it, and the merger would leave the shares it added.
//   - For a spin-off, a row dated after the date that took shares from a lot
//     that was open on the date: the spin-off would lower the cost of the lot
//     after the row took shares at the cost before it. And, in an account
//     that does not track lots and held shares on the date, a row dated after
//     the date that adds or removes shares: the stored position is then not
//     the one held on the date.
//   - In an account that does not track lots and gets shares of the target,
//     a row of the target dated after the date that removed shares. The
//     action adds the shares to the stored position, after that row, but on
//     its date they came before it and changed the average cost that the row
//     removed shares at.

// actionLabel is the name of an action type in the text of an error.
func actionLabel(t ActionType) string {
	return strings.ToLower(t.DisplayName())
}

// checkActionSecurities refuses a merger or a spin-off that names one security
// on both sides (SameSecurityError), and one whose source or target is not on
// file. It writes nothing.
func (s *CorporateActionService) checkActionSecurities(actionType ActionType, sourceID, targetID types.ID) error {
	if sourceID == targetID {
		return &SameSecurityError{ActionType: actionType}
	}
	for _, id := range []types.ID{sourceID, targetID} {
		if _, err := s.secRepo.GetByID(id); err != nil {
			return fmt.Errorf("failed to read security %s: %w", id, err)
		}
	}
	return nil
}

// ticker returns the ticker of a security for the text of an error, or a
// generic name when it cannot be read.
func (s *CorporateActionService) ticker(securityID types.ID) string {
	if sec, err := s.secRepo.GetByID(securityID); err == nil && sec != nil {
		return sec.Ticker
	}
	return "the security"
}

// refuseActionBeforeLaterAction refuses a merger or a spin-off dated before a
// corporate action of its source, or on or before one of its target.
func (s *CorporateActionService) refuseActionBeforeLaterAction(actionType ActionType, sourceID, targetID types.ID, date types.Date) error {
	sides := []struct {
		id     types.ID
		onDate bool // an action on the date blocks too
		reason string
	}{
		{sourceID, false, "is already recorded, and the " + actionLabel(actionType) + " applies to the shares held before it"},
		{targetID, true, "is already recorded, and the shares that the " + actionLabel(actionType) + " gives on " + date.String() + " would not get it"},
	}
	for _, side := range sides {
		actions, err := s.caRepo.ListBySecurity(side.id)
		if err != nil {
			return fmt.Errorf("failed to list corporate actions: %w", err)
		}
		// ListBySecurity orders by date, so the first match is the earliest.
		for _, ca := range actions {
			if ca.SecurityID != side.id {
				continue // the security is this action's target, not its subject
			}
			blocks := ca.ActionDate.Time().After(date.Time()) || (side.onDate && ca.ActionDate.Equal(date))
			if !blocks {
				continue
			}
			remedy := fmt.Sprintf("reverse the %s, record the %s, then record the %s again",
				actionLabel(ca.ActionType), actionLabel(actionType), actionLabel(ca.ActionType))
			if ca.ActionType == ActionTypeMerger {
				remedy = "tmoney cannot reverse a merger, so date the " + actionLabel(actionType) + " after it"
			}
			return &ActionBeforeLaterEventError{
				ActionType: actionType,
				ActionDate: date,
				Event:      actionLabel(ca.ActionType) + " of " + s.ticker(side.id),
				EventDate:  ca.ActionDate,
				Reason:     side.reason,
				Remedy:     remedy,
			}
		}
	}
	return nil
}

// rowBlockError is the refusal of a merger or a spin-off dated before a row of
// a security.
func (s *CorporateActionService) rowBlockError(actionType ActionType, date types.Date, securityID types.ID, txnType TransactionType, txnDate types.Date, reason string) *ActionBeforeLaterEventError {
	row := strings.ToLower(txnType.DisplayName())
	return &ActionBeforeLaterEventError{
		ActionType: actionType,
		ActionDate: date,
		Event:      row + " of " + s.ticker(securityID),
		EventDate:  txnDate,
		Reason:     reason,
		Remedy:     fmt.Sprintf("delete the %s, record the %s, then enter the %s again", row, actionLabel(actionType), row),
	}
}

// firstRowAfter returns the first row, in the ledger order, of rows dated after
// date that match, or nil. It sorts rows.
func firstRowAfter(rows []*Transaction, date types.Date, match func(*Transaction) bool) *Transaction {
	sortLedger(rows)
	for _, t := range rows {
		if t.Date.Time().After(date.Time()) && match(t) {
			return t
		}
	}
	return nil
}

// refuseMergerBeforeLaterRow refuses a merger dated before a row of its source
// that adds or removes shares, in any account.
func (s *CorporateActionService) refuseMergerBeforeLaterRow(sourceID types.ID, date types.Date) error {
	rows, err := s.invRepo.ListBySecurity(sourceID)
	if err != nil {
		return fmt.Errorf("failed to list the rows of the source: %w", err)
	}
	if t := firstRowAfter(rows, date, (*Transaction).movesShares); t != nil {
		return s.rowBlockError(ActionTypeMerger, date, sourceID, t.Type, t.Date,
			"changed the shares of the source, which the merger exchanges for the target on its date")
	}
	return nil
}

// refuseSpinOffBeforeLotRow refuses a spin-off dated before a row that took
// shares from a lot that was open on the spin-off date.
func (s *CorporateActionService) refuseSpinOffBeforeLotRow(parentID types.ID, date types.Date) error {
	txnType, txnDate, ok, err := s.transactionLotRepo.FirstTakenAfter(parentID, date)
	if err != nil || !ok {
		return err
	}
	return s.rowBlockError(ActionTypeSpinOff, date, parentID, txnType, txnDate,
		"took shares from a lot at its cost before the spin-off, which lowers that cost")
}

// refuseRowAfterInAccount refuses an action in an account that does not track
// lots when the account has a row of the security dated after the action date
// that matches.
func (s *CorporateActionService) refuseRowAfterInAccount(actionType ActionType, date types.Date, accountID, securityID types.ID, match func(*Transaction) bool, reason string) error {
	rows, err := s.invRepo.ListByAccount(accountID, TransactionFilter{SecurityID: &securityID})
	if err != nil {
		return fmt.Errorf("failed to list the rows of the account: %w", err)
	}
	if t := firstRowAfter(rows, date, match); t != nil {
		return s.rowBlockError(actionType, date, securityID, t.Type, t.Date, reason)
	}
	return nil
}

// refuseTargetRemovalAfter refuses an action that adds shares of the target to
// the stored position of an account that does not track lots, when the
// account removed shares of the target after the action date.
func (s *CorporateActionService) refuseTargetRemovalAfter(actionType ActionType, date types.Date, accountID, targetID types.ID) error {
	return s.refuseRowAfterInAccount(actionType, date, accountID, targetID, (*Transaction).removesShares,
		"removed shares at an average cost that the shares the "+actionLabel(actionType)+" gives on its date change")
}
