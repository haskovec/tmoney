package investment

import (
	"context"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// A new row dated before a corporate action that has already run (HIGH-50).
//
// HIGH-17 made a merger and a spin-off apply to the shares held on their
// date, and refuse a date before rows that they cannot be given to. This is
// the other order: the action is recorded, and then a row is entered with a
// date on or before it. A split gives such a row the split (split_units.go),
// but a merger and a spin-off cannot be given to one row later: a spin-off
// gives the account shares of the new security for the shares it held, and
// moves part of their cost to them, and a merger closes the lots and the
// position of its source. A buy dated before a recorded spin-off kept its
// full cost and got no shares of the new security, and a buy of a merged
// source opened a lot or a position of a security that the merger hid.
//
// So the row is refused (RowBlockedByCorporateActionError), as a delete or an
// edit of a row that such an action applies to is refused
// (reverse_corporate_action.go). These are the same rules, for a new row:
//
//   - A row of a security dated on or before a spin-off or a merger of it.
//     A sale from lots before a spin-off is refused by
//     refuseLotSaleBeforeAction, with its own error.
//   - A row of the source of a merger dated after the merger: the merger
//     exchanged every share of the source, so it has none after its date.
//   - In an account that does not track lots, when no replay can rebuild the
//     position (its rows do not agree with a merger or spin-off of the
//     security, replay_actions.go): a row dated on or before a split of the
//     security, and a row dated on or before a merger or spin-off that gave
//     the account shares of the security. The position is changed in steps,
//     and it already has the split, or the shares, that came after the row
//     (as refuseStepBeforeAction refuses to undo such a row). A position that
//     a replay rebuilds gets the split, and the shares, in the ledger order.
//
// Only the date decides (onOrAfter), not appliesToRow: the action ran before
// the row was written, so it did not change the row. An edit that keeps its
// row's date, account and security keeps the old row's CreatedAt (editPlace),
// which can be before the action was recorded.

// refuseRowBlockedByAction refuses a new row that moves shares when a
// corporate action that is already recorded cannot be given to it. It reads
// through the service it is called on, so an edit sees its own transaction.
func (s *Service) refuseRowBlockedByAction(ctx context.Context, txn *Transaction) error {
	if !txn.movesShares() || txn.Type == TransactionTypeExchange {
		return nil // only Merger and SpinOff write an exchange row
	}
	return s.refuseRowBlocked(ctx, txn.Type, txn.AccountID, txn.SecurityID.ID, txn.Date, txn.removesShares())
}

// refuseRowBlocked is refuseRowBlockedByAction for a row of txnType that
// adds shares of securityID to accountID on date or, when removes is true,
// takes them out. A share transfer calls it before it reads the lots and the
// position that its source leg takes shares from.
func (s *Service) refuseRowBlocked(ctx context.Context, txnType TransactionType, accountID, securityID types.ID, date types.Date, removes bool) error {
	actions, err := s.corporateActionRepo.ListBySecurity(ctx, securityID)
	if err != nil {
		return fmt.Errorf("failed to list corporate actions: %w", err)
	}
	if len(actions) == 0 {
		return nil
	}
	acct, err := s.getInvestmentAccount(ctx, accountID)
	if err != nil {
		return err
	}

	// The actions of the security itself, by date.
	for _, ca := range actions {
		if ca.SecurityID != securityID {
			continue // the security is this action's target, not its subject
		}
		switch {
		case ca.ActionType == ActionTypeMerger && !onOrAfter(ca, date):
			return rowBlocked(txnType, date, ca,
				"exchanged every share of this security for its target, so the security has no shares after that date",
				"enter the row for the target security")
		case ca.ActionType == ActionTypeMerger:
			return rowBlocked(txnType, date, ca,
				"exchanged the shares held on its date and has already run, so tmoney cannot give it to this row",
				"tmoney cannot reverse a merger")
		case ca.ActionType == ActionTypeSpinOff && onOrAfter(ca, date):
			if acct.TrackLots && removes {
				continue // refuseLotSaleBeforeAction refuses it
			}
			return rowBlocked(txnType, date, ca,
				"applies to the shares held on its date and has already run, so tmoney cannot give it to this row",
				laterActionRemedy(ca))
		}
	}

	if acct.TrackLots {
		return nil
	}
	replayed, err := s.replaysAverageCost(ctx, acct, securityID)
	if err != nil || replayed {
		return err
	}
	for _, ca := range actions {
		if isSplitAction(ca.ActionType) {
			if ca.SecurityID == securityID && onOrAfter(ca, date) {
				return rowBlocked(txnType, date, ca,
					"has already changed this position, which tmoney changes in steps because its rows do not agree with a merger or spin-off of this security",
					laterActionRemedy(ca))
			}
			continue
		}
		if ca.SecurityID == securityID || !onOrAfter(ca, date) {
			continue
		}
		gave, err := s.gaveSharesTo(ctx, ca, actions, accountID)
		if err != nil {
			return err
		}
		if gave {
			return rowBlocked(txnType, date, ca,
				"gave this account shares of this security after the row, and tmoney changes this position in steps because of it",
				laterActionRemedy(ca))
		}
	}
	return nil
}

// laterActionRemedy is the remedy of a row refused by the recorded action ca,
// which is dated on or after the row.
func laterActionRemedy(ca *CorporateAction) string {
	action := strings.ToLower(ca.ActionType.DisplayName())
	if ca.ActionType == ActionTypeMerger {
		return fmt.Sprintf("date the row after %s; tmoney cannot reverse a merger", ca.ActionDate)
	}
	return fmt.Sprintf("date the row after %s, or reverse the %s, enter the row, then record the %s again",
		ca.ActionDate, action, action)
}

func rowBlocked(txnType TransactionType, date types.Date, ca *CorporateAction, reason, remedy string) *RowBlockedByCorporateActionError {
	return &RowBlockedByCorporateActionError{
		TxnType:    txnType,
		Date:       date,
		ActionType: ca.ActionType,
		ActionDate: ca.ActionDate,
		Reason:     reason,
		Remedy:     remedy,
	}
}
