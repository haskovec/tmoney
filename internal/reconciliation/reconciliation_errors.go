package reconciliation

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// NoActiveError is returned when trying to finish or cancel with no active session.
type NoActiveError struct {
	AccountID string
}

func (e *NoActiveError) Error() string {
	return fmt.Sprintf("no active reconciliation session for account %s", e.AccountID)
}

// DifferenceError is returned when trying to finish with a non-zero difference.
type DifferenceError struct {
	Difference types.Money
}

func (e *DifferenceError) Error() string {
	return fmt.Sprintf("cannot complete reconciliation: difference is %s (must be $0.00; use force to override)", e.Difference.String())
}

// StatementDateFutureError is returned when the statement date is in the future.
type StatementDateFutureError struct{}

func (e *StatementDateFutureError) Error() string {
	return "statement date must not be in the future"
}

// InvestmentAccountError is returned when a reconciliation is started on an
// investment account. Reconcile compares a statement with the register ledger;
// an investment account keeps its cash and shares on the investment ledger,
// which reconcile does not read, so a finished session would claim a match it
// never checked.
type InvestmentAccountError struct {
	AccountID string
}

func (e *InvestmentAccountError) Error() string {
	return fmt.Sprintf("account %s is an investment account; reconcile applies to the register ledger only", e.AccountID)
}

// RowInOtherAccountError is returned when a row given to CalculateClearedTotal
// or FinishReconciliation is not in the account that the session reconciles.
// The total would count a row that the statement does not hold, and the finish
// would mark a row of another account reconciled, which freezes it there.
type RowInOtherAccountError struct {
	TxnID     string
	AccountID string
}

func (e *RowInOtherAccountError) Error() string {
	return fmt.Sprintf("transaction %s is not in account %s; reconcile marks only the rows of the account it reconciles", e.TxnID, e.AccountID)
}

// RowAfterStatementError is returned when a row given to CalculateClearedTotal
// or FinishReconciliation is dated after the session's statement date. The
// statement ends on that date, so it cannot hold the row; the session does
// not offer it as a candidate either.
type RowAfterStatementError struct {
	TxnID         string
	Date          types.Date
	StatementDate types.Date
}

func (e *RowAfterStatementError) Error() string {
	return fmt.Sprintf("transaction %s is dated %s, after the statement date %s; the statement cannot hold it", e.TxnID, e.Date.String(), e.StatementDate.String())
}

// SessionInProgressError is returned when a completed session would be
// reopened (the undo of a finish) while another session of the account is in
// progress. An account has at most one session in progress.
type SessionInProgressError struct {
	AccountID string
	// SessionID is the session that is in progress.
	SessionID string
}

func (e *SessionInProgressError) Error() string {
	return fmt.Sprintf("account %s has a reconciliation in progress (session %s); finish or cancel it, then try again", e.AccountID, e.SessionID)
}

// SessionNotActiveError is returned when the redo of a finish would finish a
// session that is not the active session of the account. The undo of the
// finish reopened that session; when the user then cancelled it (and maybe
// started another), the checked rows of the finish do not belong to the
// session that is active now.
type SessionNotActiveError struct {
	AccountID string
	// SessionID is the session that the redo would finish.
	SessionID string
	// ActiveSessionID is the session in progress, or "" when there is none.
	ActiveSessionID string
}

func (e *SessionNotActiveError) Error() string {
	if e.ActiveSessionID == "" {
		return fmt.Sprintf("reconciliation session %s of account %s is not in progress; a redo finishes only the session that its undo reopened", e.SessionID, e.AccountID)
	}
	return fmt.Sprintf("reconciliation session %s of account %s is not in progress (session %s is); a redo finishes only the session that its undo reopened", e.SessionID, e.AccountID, e.ActiveSessionID)
}
