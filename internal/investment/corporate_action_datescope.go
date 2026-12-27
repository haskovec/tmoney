package investment

import (
	"context"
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
//     a row of the target dated on or after the date that removed shares.
//     The action adds the shares to the stored position, after that row, but
//     in the ledger order they came before it (its exchange row adds shares
//     on the date) and changed the average cost that the row removed shares
//     at. When a spin-off also sells a fraction of a share
//     from that position for cash, a row that added shares refuses it too:
//     the sale would take the fraction at the average cost after the row.
//
// A row that a later merger or spin-off wrote (an exchange row or a
// cash-in-lieu sale) cannot be deleted and entered again, so such a refusal
// names that action and tells the user to reverse it (rowBlockError).

// actionLabel is the name of an action type in the text of an error.
func actionLabel(t ActionType) string {
	return strings.ToLower(t.DisplayName())
}

// checkActionSecurities refuses a merger or a spin-off that names one security
// on both sides (SameSecurityError), and one whose source or target is not on
// file. It writes nothing.
func (s *CorporateActionService) checkActionSecurities(ctx context.Context, actionType ActionType, sourceID, targetID types.ID) error {
	if sourceID == targetID {
		return &SameSecurityError{ActionType: actionType}
	}
	for _, id := range []types.ID{sourceID, targetID} {
		if _, err := s.secRepo.GetByID(ctx, id); err != nil {
			return fmt.Errorf("failed to read security %s: %w", id, err)
		}
	}
	return nil
}

// ticker returns the ticker of a security for the text of an error, or a
// generic name when it cannot be read.
func (s *CorporateActionService) ticker(ctx context.Context, securityID types.ID) string {
	if sec, err := s.secRepo.GetByID(ctx, securityID); err == nil && sec != nil {
		return sec.Ticker
	}
	return "the security"
}

// refuseActionBeforeLaterAction refuses a merger or a spin-off dated before a
// corporate action of its source, or on or before one of its target.
func (s *CorporateActionService) refuseActionBeforeLaterAction(ctx context.Context, actionType ActionType, sourceID, targetID types.ID, date types.Date) error {
	sides := []struct {
		id     types.ID
		onDate bool // an action on the date blocks too
		reason string
	}{
		{sourceID, false, "is already recorded, and the " + actionLabel(actionType) + " applies to the shares held before it"},
		{targetID, true, "is already recorded, and the shares that the " + actionLabel(actionType) + " gives on " + date.String() + " would not get it"},
	}
	for _, side := range sides {
		actions, err := s.caRepo.ListBySecurity(ctx, side.id)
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
			return s.laterActionError(ctx, actionType, date, ca, side.reason)
		}
	}
	return nil
}

// refuseSplitBeforeAction refuses a split of securityID dated splitDate when a
// merger or a spin-off of the security dated after it is already recorded.
// That action applied to the shares held on its date: it gave the shares of
// its target or its new security for them, and the split would change those
// shares after it ran. This is refuseActionBeforeLaterAction in the other
// order. An action on the split date ran before the split, so it does not
// refuse it.
func (s *CorporateActionService) refuseSplitBeforeAction(ctx context.Context, actionType ActionType, securityID types.ID, splitDate types.Date) error {
	actions, err := s.caRepo.ListBySecurity(ctx, securityID)
	if err != nil {
		return fmt.Errorf("failed to list corporate actions: %w", err)
	}
	// ListBySecurity orders by date, so the first match is the earliest.
	for _, ca := range actions {
		if ca.SecurityID != securityID || isSplitAction(ca.ActionType) || !ca.ActionDate.Time().After(splitDate.Time()) {
			continue
		}
		return s.laterActionError(ctx, actionType, splitDate, ca,
			"is already recorded, and applies to the shares held on its date, which the "+actionLabel(actionType)+" changes")
	}
	return nil
}

// refuseReversalBeforeAction refuses the reversal of a split or a spin-off
// when a merger or a spin-off that came after it, by its date or in the order
// they ran, applied to the shares or the cost that ca gave: one of the
// security of ca or, when ca is a spin-off, of its new security. That action
// moved shares or cost to its own target, and the reversal would not change
// them there. Neither one writes a row of the security that it applied to, so
// checkNoDownstreamEvents does not find it.
//
// A later split does not refuse a reversal. It multiplies shares and divides
// costs and prices, so the result is the same without ca as if ca had never
// run.
//
// The reversal of a spin-off deletes the exchange rows of its new security on
// its date. Another merger or spin-off into that security on that date wrote
// rows of the same kind, so it refuses the reversal too, whichever ran first.
func (s *CorporateActionService) refuseReversalBeforeAction(ctx context.Context, ca *CorporateAction) error {
	name := actionLabel(ca.ActionType)
	sides := []types.ID{ca.SecurityID}
	if ca.TargetSecurityID.Valid {
		sides = append(sides, ca.TargetSecurityID.ID)
	}
	for _, id := range sides {
		actions, err := s.caRepo.ListBySecurity(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to list corporate actions: %w", err)
		}
		// ListBySecurity orders by date, so the first match is the earliest.
		for _, other := range actions {
			if other.ID == ca.ID || isSplitAction(other.ActionType) {
				continue
			}
			event := actionLabel(other.ActionType) + " of " + s.ticker(ctx, other.SecurityID)
			refusal := &ActionBeforeLaterEventError{
				ActionType: ca.ActionType,
				ActionDate: ca.ActionDate,
				Reverse:    true,
				Event:      event,
				EventDate:  other.ActionDate,
			}
			if ca.TargetSecurityID.Valid && other.TargetSecurityID == ca.TargetSecurityID && other.ActionDate.Equal(ca.ActionDate) {
				// First: no reversal of other can remove this refusal.
				refusal.Reason = "gave shares of " + s.ticker(ctx, ca.TargetSecurityID.ID) + " on the same date"
				refusal.Remedy = "tmoney cannot remove the shares of only one of the two, so the " + name + " stays"
				return refusal
			}
			if other.SecurityID != id {
				continue
			}
			applied, err := s.appliedAfter(ctx, other, ca)
			if err != nil {
				return err
			}
			if !applied {
				continue
			}
			refusal.Reason = "is already recorded, and applied to the shares held on its date, which the " + name + " changed"
			refusal.Remedy = fmt.Sprintf("reverse the %s first, then the %s, then record the %s again", event, name, event)
			if other.ActionType == ActionTypeMerger {
				refusal.Remedy = "tmoney cannot reverse a merger, so the " + name + " stays"
			}
			return refusal
		}
	}
	return nil
}

// appliedAfter reports whether other, a merger or a spin-off, applied to what ca
// gave: it is dated after ca, or it ran after ca on the same date. One dated
// before ca that ran after it applies to the shares held before ca, so ca gave
// it nothing. But before HIGH-17 such an action changed each lot and position
// that was there when it ran. So it counts when it gave shares to an account:
// today it can give none when the rows of ca are the only ones (the guards of
// the reversal refuse other rows first).
func (s *CorporateActionService) appliedAfter(ctx context.Context, other, ca *CorporateAction) (bool, error) {
	if other.ActionDate.Time().After(ca.ActionDate.Time()) {
		return true, nil
	}
	if byRun(other, ca) < 0 {
		return false, nil
	}
	if other.ActionDate.Equal(ca.ActionDate) {
		return true, nil
	}
	actions, err := s.caRepo.ListBySecurity(ctx, other.TargetSecurityID.ID)
	if err != nil {
		return false, fmt.Errorf("failed to list corporate actions: %w", err)
	}
	accounts, err := s.tradingAccounts(ctx, other.TargetSecurityID.ID)
	if err != nil {
		return false, err
	}
	for _, id := range accounts {
		if gave, err := s.ledger().gaveSharesTo(ctx, other, actions, id); err != nil || gave {
			return gave, err
		}
	}
	return false, nil
}

// laterActionError is the refusal of a merger or a spin-off dated before the
// corporate action later. The remedy names later by its type and the ticker of
// its subject, because it can be of the same type as the action refused.
func (s *CorporateActionService) laterActionError(ctx context.Context, actionType ActionType, date types.Date, later *CorporateAction, reason string) *ActionBeforeLaterEventError {
	event := actionLabel(later.ActionType) + " of " + s.ticker(ctx, later.SecurityID)
	remedy := fmt.Sprintf("reverse the %s, record the %s, then record the %s again", event, actionLabel(actionType), event)
	if later.ActionType == ActionTypeMerger {
		remedy = "tmoney cannot reverse a merger, so date the " + actionLabel(actionType) + " after it"
	}
	return &ActionBeforeLaterEventError{
		ActionType: actionType,
		ActionDate: date,
		Event:      event,
		EventDate:  later.ActionDate,
		Reason:     reason,
		Remedy:     remedy,
	}
}

// rowBlockError is the refusal of a merger or a spin-off dated before row t of
// a security. A row that a later merger or spin-off wrote, an exchange row or
// a cash-in-lieu sale, cannot be deleted and entered again: tmoney refuses to
// delete an exchange row (IsExchangeRowError), and a delete of the sale leaves
// the action without it. For such a row, the refusal names the action that
// wrote it, as for a later action of the security (laterActionError).
func (s *CorporateActionService) rowBlockError(ctx context.Context, actionType ActionType, date types.Date, t *Transaction, reason string) error {
	later, err := s.actionThatWrote(ctx, t)
	if err != nil {
		return err
	}
	if later != nil {
		return s.laterActionError(ctx, actionType, date, later, reason)
	}
	return s.userRowError(ctx, actionType, date, t.SecurityID.ID, t.Type, t.Date, reason)
}

// userRowError is the refusal of a merger or a spin-off dated before a row of
// a security that the user entered.
func (s *CorporateActionService) userRowError(ctx context.Context, actionType ActionType, date types.Date, securityID types.ID, txnType TransactionType, txnDate types.Date, reason string) *ActionBeforeLaterEventError {
	row := strings.ToLower(txnType.DisplayName())
	return &ActionBeforeLaterEventError{
		ActionType: actionType,
		ActionDate: date,
		Event:      row + " of " + s.ticker(ctx, securityID),
		EventDate:  txnDate,
		Reason:     reason,
		Remedy:     fmt.Sprintf("delete the %s, record the %s, then enter the %s again", row, actionLabel(actionType), row),
	}
}

// actionThatWrote returns the merger or the spin-off that wrote row t, or nil
// when no action wrote it. A merger writes exchange rows of its target on its
// date, and a spin-off writes exchange rows and cash-in-lieu sales of its new
// security on its date (isSpinOffRow).
func (s *CorporateActionService) actionThatWrote(ctx context.Context, t *Transaction) (*CorporateAction, error) {
	if !t.SecurityID.Valid || !isSpinOffRow(t, t.Date) {
		return nil, nil // neither an exchange row nor a cash-in-lieu sale
	}
	actions, err := s.caRepo.ListBySecurity(ctx, t.SecurityID.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to list corporate actions: %w", err)
	}
	for _, ca := range actions {
		if !ca.TargetSecurityID.Valid || ca.TargetSecurityID.ID != t.SecurityID.ID || !ca.ActionDate.Equal(t.Date) {
			continue
		}
		if ca.ActionType == ActionTypeSpinOff || t.Type == TransactionTypeExchange {
			return ca, nil
		}
	}
	return nil, nil
}

// firstRowAfter returns the first row, in the ledger order, of rows dated after
// date, or on it when onDate, that match, or nil. It sorts rows.
func firstRowAfter(rows []*Transaction, date types.Date, onDate bool, match func(*Transaction) bool) *Transaction {
	sortLedger(rows)
	for _, t := range rows {
		after := t.Date.Time().After(date.Time()) || (onDate && t.Date.Equal(date))
		if after && match(t) {
			return t
		}
	}
	return nil
}

// refuseMergerBeforeLaterRow refuses a merger dated before a row of its source
// that adds or removes shares, in any account.
func (s *CorporateActionService) refuseMergerBeforeLaterRow(ctx context.Context, sourceID types.ID, date types.Date) error {
	rows, err := s.invRepo.ListBySecurity(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("failed to list the rows of the source: %w", err)
	}
	if t := firstRowAfter(rows, date, false, (*Transaction).movesShares); t != nil {
		return s.rowBlockError(ctx, ActionTypeMerger, date, t,
			"changed the shares of the source, which the merger exchanges for the target on its date")
	}
	return nil
}

// refuseSpinOffBeforeLotRow refuses a spin-off dated before a row that took
// shares from a lot that was open on the spin-off date. No action wrote that
// row: a cash-in-lieu sale takes shares from the lots that its spin-off
// opened, which a row on the spin-off date opened, and a merger closes the
// lots of its source without a row of them.
func (s *CorporateActionService) refuseSpinOffBeforeLotRow(ctx context.Context, parentID types.ID, date types.Date) error {
	txnType, txnDate, ok, err := s.transactionLotRepo.FirstTakenAfter(ctx, parentID, date)
	if err != nil || !ok {
		return err
	}
	return s.userRowError(ctx, ActionTypeSpinOff, date, parentID, txnType, txnDate,
		"took shares from a lot at its cost before the spin-off, which lowers that cost")
}

// refuseRowAfterInAccount refuses an action in an account that does not track
// lots when the account has a row of the security dated after the action date,
// or on it when onDate, that matches.
func (s *CorporateActionService) refuseRowAfterInAccount(ctx context.Context, actionType ActionType, date types.Date, onDate bool, accountID, securityID types.ID, match func(*Transaction) bool, reason string) error {
	rows, err := s.invRepo.ListByAccount(ctx, accountID, TransactionFilter{SecurityID: &securityID})
	if err != nil {
		return fmt.Errorf("failed to list the rows of the account: %w", err)
	}
	if t := firstRowAfter(rows, date, onDate, match); t != nil {
		return s.rowBlockError(ctx, actionType, date, t, reason)
	}
	return nil
}

// refuseTargetRemovalAfter refuses an action that adds shares of the target to
// the stored position of an account that does not track lots, when the
// account removed shares of the target on or after the action date. A
// removal on the date counts: the action writes its exchange row on the date,
// and the ledger order puts a row that adds shares before the rows of its
// date that remove shares, so the removal comes after the shares that the
// action gives (HIGH-50).
func (s *CorporateActionService) refuseTargetRemovalAfter(ctx context.Context, actionType ActionType, date types.Date, accountID, targetID types.ID) error {
	return s.refuseRowAfterInAccount(ctx, actionType, date, true, accountID, targetID, (*Transaction).removesShares,
		"removed shares at an average cost that the shares the "+actionLabel(actionType)+" gives on its date change")
}
