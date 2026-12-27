package investment

import (
	"context"
	"fmt"
	"slices"
	"strings"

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
//   - A position that does not track lots and that a replay rebuilds
//     (replay_actions.go) gets each action again from the ledger. But a
//     spin-off or a merger of the security already gave the shares of its
//     new security, or of its target, for the shares held on its date, so a
//     row dated on or before one is refused (refuseRowBeforeReplayedAction).
//   - A position that does not track lots and that no replay can rebuild is
//     changed in steps, in the units and at the cost of the row. A row dated
//     on or before a split of the security, or a row that a spin-off or a
//     merger of the security applies to, or one that gave the row's account
//     shares of the security, cannot be undone that way, and is refused
//     (refuseStepBeforeAction). The lots that such an action gives a target
//     are new lots, so a lot-tracked target is not refused.
//
// A split applies to the shares held on its date, and so do a spin-off and a
// merger recorded since HIGH-17. One recorded before that changed each lot
// and position there when it ran, whatever its date, so it also applies to a
// row that was recorded before it ran, even if the row is dated after it. The
// data does not tell the two apart, so every spin-off and merger is taken to
// apply to such a row (appliesToRow). That refuses more than a new one needs,
// but never too little. A position that a replay rebuilds has no such row: its
// ledger agrees with each action (actionsMatchLedger), so the date alone
// tells.

// actionsOn returns the corporate actions whose subject is the security, in
// the order that ListBySecurity gives: by action date. A spin-off's new
// security and a merger's target are not their subject.
func (s *Service) actionsOn(ctx context.Context, securityID types.ID) ([]*CorporateAction, error) {
	actions, err := s.corporateActionRepo.ListBySecurity(ctx, securityID)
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

// appliesToRow reports whether a spin-off or a merger applies to the shares
// of the row. It does when it is dated on or after the row, and also when it
// ran after the row was recorded: before HIGH-17, a spin-off and a merger
// changed each lot and position that was there when they ran, whatever its
// date, so one dated before the row but recorded after it can have changed
// what the row left (it lowered the cost of the lot and gave shares of the new
// security for it, or closed it).
func appliesToRow(ca *CorporateAction, txn *Transaction) bool {
	return onOrAfter(ca, txn.Date) || ca.CreatedAt.Time().After(txn.CreatedAt.Time())
}

// refuseLotRowBeforeAction refuses to undo a row of a lot-tracked account
// that a spin-off or a merger of its security applies to (appliesToRow). The
// action changed the lots after the row, and that change cannot be undone
// with the row alone. A split is not refused: an open lot is in its units,
// and a closed lot gets it before it opens again.
func (s *Service) refuseLotRowBeforeAction(ctx context.Context, txn *Transaction) error {
	actions, err := s.actionsOn(ctx, txn.SecurityID.ID)
	if err != nil {
		return err
	}
	for _, ca := range actions {
		if !isSplitAction(ca.ActionType) && appliesToRow(ca, txn) {
			return rowBeforeActionError(txn, ca)
		}
	}
	return nil
}

// refuseRowBeforeReplayedAction refuses to undo a row of an average-cost
// position that a replay rebuilds when a spin-off or a merger of its security
// is dated on or after the row. The replay would give the action the shares
// held without the row, but the action gave the shares of its new security,
// or of its target, for the shares held with it. This is so in each account:
// one that held no shares on the date would hold some without a sale that the
// reversal undoes. A split is not refused: the replay gives it again.
func (s *Service) refuseRowBeforeReplayedAction(ctx context.Context, txn *Transaction) error {
	actions, err := s.actionsOn(ctx, txn.SecurityID.ID)
	if err != nil {
		return err
	}
	for _, ca := range actions {
		if !isSplitAction(ca.ActionType) && onOrAfter(ca, txn.Date) {
			return rowBeforeActionError(txn, ca)
		}
	}
	return nil
}

func rowBeforeActionError(txn *Transaction, ca *CorporateAction) *RowBeforeCorporateActionError {
	return &RowBeforeCorporateActionError{
		TxnID:      txn.ID.String(),
		TxnType:    txn.Type,
		Date:       txn.Date,
		ActionType: ca.ActionType,
		ActionDate: ca.ActionDate,
	}
}

// refuseStepBeforeAction refuses to undo, in steps on the stored position, a
// row dated on or before a split of its security, or a row that a spin-off or
// a merger applies to (appliesToRow): one of its security, or one that gave
// the row's account shares of it (its target, or its new security). A step
// adds or removes the row's shares at the row's cost, but the action changed
// the shares or the cost of the position after the row: shares that a merger
// or a spin-off added at their own cost changed the average that a sale's
// shares would come back at. A split splits only the shares held on its date,
// so its date alone tells whether it came after the row.
//
// An action that gave shares of the row's security to other accounts only
// did not change this account's position, and a row of this account cannot
// change which accounts it gave them to, so it is not refused. An action of
// the row's own security is refused in each account: an account that held no
// shares when it ran would have held some without a sale that the reversal
// undoes.
func (s *Service) refuseStepBeforeAction(ctx context.Context, txn *Transaction) error {
	actions, err := s.corporateActionRepo.ListBySecurity(ctx, txn.SecurityID.ID)
	if err != nil {
		return fmt.Errorf("failed to list corporate actions: %w", err)
	}
	for _, ca := range actions {
		if ca.SecurityID != txn.SecurityID.ID {
			gave, err := s.gaveSharesTo(ctx, ca, actions, txn.AccountID)
			if err != nil {
				return err
			}
			if !gave {
				continue
			}
		}
		after := onOrAfter(ca, txn.Date)
		if !isSplitAction(ca.ActionType) {
			after = appliesToRow(ca, txn)
		}
		if after {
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

// gaveSharesTo reports whether a merger or a spin-off gave the account shares
// of its target or new security. Merger and SpinOff write an exchange row of
// that security, dated the action date, into each account they give shares
// to, also when the account gets less than one share.
//
// Another action into the same security on the same date writes the same
// rows, so a row is the action's only if it was created while the action ran:
// at or after the action's CreatedAt, which it gets before it runs, and
// before the CreatedAt of the next such action. actions are the corporate
// actions of the security, as ListBySecurity gives them.
func (s *Service) gaveSharesTo(ctx context.Context, ca *CorporateAction, actions []*CorporateAction, accountID types.ID) (bool, error) {
	if !ca.TargetSecurityID.Valid {
		return false, nil
	}
	var next *CorporateAction
	for _, o := range actions {
		if o.ID == ca.ID || o.TargetSecurityID != ca.TargetSecurityID ||
			!o.ActionDate.Time().Equal(ca.ActionDate.Time()) || !o.CreatedAt.Time().After(ca.CreatedAt.Time()) {
			continue
		}
		if next == nil || o.CreatedAt.Time().Before(next.CreatedAt.Time()) {
			next = o
		}
	}
	exchange := TransactionTypeExchange
	rows, err := s.repo.ListByAccount(ctx, accountID, TransactionFilter{
		Type:       &exchange,
		SecurityID: &ca.TargetSecurityID.ID,
		FromDate:   &ca.ActionDate,
		ToDate:     &ca.ActionDate,
	})
	if err != nil {
		return false, fmt.Errorf("failed to list the exchange rows of the %s on %s: %w",
			strings.ToLower(ca.ActionType.DisplayName()), ca.ActionDate, err)
	}
	for _, row := range rows {
		if row.CreatedAt.Time().Before(ca.CreatedAt.Time()) ||
			(next != nil && !row.CreatedAt.Time().Before(next.CreatedAt.Time())) {
			continue // another action, or the user, wrote it
		}
		return true, nil
	}
	return false, nil
}

// catchUpClosedLot gives a closed lot each split of its security that ran
// while the lot was closed, before a reversal of txn opens the lot again. A
// split dated before the lot's purchase does not apply to it, as in
// adjustLots. The splits are applied in the order they ran, with the same
// arithmetic as adjustLots, and they scale the lot_shares of every junction
// on the lot, txn's too. adjustLots reads each lot again for each split, so
// it starts each split from the values the columns keep (8 places for
// shares, 4 for a cost); the lot is read again after each split here too, or
// a ratio such as 1:3 would leave it with other values than an open lot. A
// spin-off or a merger that ran while the lot was closed cannot be given to
// it, so the reversal is refused, whatever its date: it changes each lot that
// is open when it runs. scaled reports whether the lot changed.
func (s *Service) catchUpClosedLot(ctx context.Context, lot *Lot, txn *Transaction) (scaled bool, err error) {
	closedAt, ok, err := s.transactionLotRepo.LastTakenAt(ctx, lot.ID)
	if err != nil || !ok {
		return false, err
	}
	actions, err := s.actionsOn(ctx, lot.SecurityID)
	if err != nil {
		return false, err
	}
	var missed []*CorporateAction
	for _, ca := range actions {
		if !ca.CreatedAt.Time().After(closedAt.Time()) {
			continue // it ran while the lot was open
		}
		if !isSplitAction(ca.ActionType) {
			return false, rowBeforeActionError(txn, ca)
		}
		if ca.ActionDate.Time().Before(lot.PurchaseDate.Time()) {
			continue // the split does not apply to the lot
		}
		missed = append(missed, ca)
	}
	slices.SortFunc(missed, byRun)
	for _, ca := range missed {
		params, err := ParseSplitParams(ca.Parameters)
		if err != nil {
			return false, fmt.Errorf("failed to parse split params for action %s: %w", ca.ID, err)
		}
		if err := scaleLot(ctx, s.lotRepo, s.transactionLotRepo, lot, *params); err != nil {
			return false, err
		}
		id := lot.ID
		if lot, err = s.lotRepo.GetByID(ctx, id); err != nil {
			return false, fmt.Errorf("failed to read lot %s again after a split: %w", id, err)
		}
	}
	return len(missed) > 0, nil
}
