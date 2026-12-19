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
