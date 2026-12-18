package investment

import (
	"fmt"
	"strings"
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
//   - A row of a security dated on or before a spin-off or a merger of it
//     (appliesToRow). A sale from lots before a spin-off is refused by
//     refuseLotSaleBeforeAction, with its own error.
//   - A row of the source of a merger dated after the merger: the merger
//     exchanged every share of the source, so it has none after its date.
//   - In an account that does not track lots, when no replay can rebuild the
//     position (the security has a merger or spin-off): a row dated on or
//     before a split of the security, and a row dated on or before a merger
//     or spin-off that gave the account shares of the security. The position
//     is changed in steps, and it already has the split, or the shares, that
//     came after the row (as refuseStepBeforeAction refuses to undo such a
//     row).

// refuseRowBlockedByAction refuses a new row that moves shares when a
// corporate action that is already recorded cannot be given to it. It reads
// through the service it is called on, so an edit sees its own transaction.
func (s *Service) refuseRowBlockedByAction(txn *Transaction) error {
	if !txn.movesShares() || txn.Type == TransactionTypeExchange {
		return nil // only Merger and SpinOff write an exchange row
	}
	securityID := txn.SecurityID.ID
	actions, err := s.corporateActionRepo.ListBySecurity(securityID)
	if err != nil {
		return fmt.Errorf("failed to list corporate actions: %w", err)
	}
	if len(actions) == 0 {
		return nil
	}
	acct, err := s.getInvestmentAccount(txn.AccountID)
	if err != nil {
		return err
	}

	// The actions of the security itself, by date.
	for _, ca := range actions {
		if ca.SecurityID != securityID {
			continue // the security is this action's target, not its subject
		}
		switch {
		case ca.ActionType == ActionTypeMerger && !appliesToRow(ca, txn):
			return rowBlocked(txn, ca,
				"exchanged every share of this security for its target, so the security has no shares after that date",
				"enter the row for the target security")
		case ca.ActionType == ActionTypeMerger:
			return rowBlocked(txn, ca,
				"exchanged the shares held on its date and has already run, so tmoney cannot give it to this row",
				"tmoney cannot reverse a merger")
		case ca.ActionType == ActionTypeSpinOff && appliesToRow(ca, txn):
			if acct.TrackLots && txn.removesShares() {
				continue // refuseLotSaleBeforeAction refuses it
			}
			return rowBlocked(txn, ca,
				"applies to the shares held on its date and has already run, so tmoney cannot give it to this row",
				laterActionRemedy(ca))
		}
	}

	if acct.TrackLots {
		return nil
	}
	replayed, err := s.replaysAverageCost(acct, securityID)
	if err != nil || replayed {
		return err
	}
	for _, ca := range actions {
		if isSplitAction(ca.ActionType) {
			if ca.SecurityID == securityID && onOrAfter(ca, txn.Date) {
				return rowBlocked(txn, ca,
					"has already changed this position, which tmoney changes in steps because the security has a merger or spin-off",
					laterActionRemedy(ca))
			}
			continue
		}
		if ca.SecurityID == securityID || !appliesToRow(ca, txn) {
			continue
		}
		gave, err := s.gaveSharesTo(ca, actions, txn.AccountID)
		if err != nil {
			return err
		}
		if gave {
			return rowBlocked(txn, ca,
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

func rowBlocked(txn *Transaction, ca *CorporateAction, reason, remedy string) *RowBlockedByCorporateActionError {
	return &RowBlockedByCorporateActionError{
		TxnType:    txn.Type,
		Date:       txn.Date,
		ActionType: ca.ActionType,
		ActionDate: ca.ActionDate,
		Reason:     reason,
		Remedy:     remedy,
	}
}
