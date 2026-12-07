package transaction

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/types"
)

// IsTransferError is returned when a whole-transaction transfer leg is handed to
// a plain-transaction verb (Update, Delete, VoidTransaction).
//
// Those verbs address ONE row. A transfer is two rows, and its counterpart may
// live in investment_transactions, so acting on one leg here would silently
// orphan the other. transfer.Service owns the pair.
//
// A transfer LINE's counterpart inside a multi-line split is NOT this error: the
// split lifecycle owns those, and Update and Delete keep their reverse-cascade
// path. VoidTransaction refuses one with SplitLineCounterpartError.
type IsTransferError struct {
	ID string
}

func (e *IsTransferError) Error() string {
	return fmt.Sprintf(
		"transaction %s is a leg of a transfer; edit, void or delete the transfer itself",
		e.ID,
	)
}

// SplitLineCounterpartError is returned when VoidTransaction is given the
// counterpart of a transfer line in a multi-line split (e.g. the 401k deposit
// of a paycheck).
//
// A void zeroes one row. The parent's split line would still move the old
// amount to this account, so the pair would no longer balance, and a later
// edit of the parent would write the amount back onto the void row. Void the
// parent transaction, or remove the line from its splits.
type SplitLineCounterpartError struct {
	ID       string
	ParentID string
}

func (e *SplitLineCounterpartError) Error() string {
	return fmt.Sprintf(
		"transaction %s is the other side of a transfer line in split transaction %s; "+
			"void the parent transaction or edit its splits",
		e.ID, e.ParentID,
	)
}

// HasSplitsError is returned when a transaction with splits has a category set.
type HasSplitsError struct {
	ID string
}

func (e *HasSplitsError) Error() string {
	return fmt.Sprintf("transaction %s has splits and cannot have a category set", e.ID)
}

// TransferCannotHaveSplitsError is returned when trying to add splits to a transfer.
type TransferCannotHaveSplitsError struct {
	ID string
}

func (e *TransferCannotHaveSplitsError) Error() string {
	return fmt.Sprintf("transfer transaction %s cannot have splits", e.ID)
}

// SplitTotalMismatchError is returned when splits don't sum to the transaction amount.
type SplitTotalMismatchError struct {
	TransactionID     string
	TransactionAmount types.Money
	SplitTotal        types.Money
}

func (e *SplitTotalMismatchError) Error() string {
	return fmt.Sprintf("split total (%s) does not match transaction amount (%s) for transaction %s",
		e.SplitTotal.String(), e.TransactionAmount.String(), e.TransactionID)
}

// InvalidTransferAmountError lived here. Its twin lived in internal/investment,
// so no caller could match "this transfer amount is invalid" with one errors.As.
// transfer.InvalidAmountError is now the single owner; this package no longer
// creates transfers, so it no longer needs the type.

// CannotDuplicateTransferError and CannotDuplicateSplitTransferError lived here.
// Both were built only by Service.Duplicate, which no surface ever wired up. The
// method and its two guards went with the tier-2 dead surface.

// IsVoidError is returned when trying to edit or void a void transaction.
type IsVoidError struct {
	ID string
}

func (e *IsVoidError) Error() string {
	return fmt.Sprintf("transaction %s is void and cannot be modified", e.ID)
}

// IsReconciledError is returned when trying to edit, delete, or void a reconciled transaction.
type IsReconciledError struct {
	ID string
}

func (e *IsReconciledError) Error() string {
	return fmt.Sprintf("transaction %s is reconciled; un-reconcile it first", e.ID)
}

// NotReconciledError lived here. Only Service.UnReconcileTransaction built it,
// and reconciliation.Service un-reconciles through Repository.UpdateStatus
// instead, so the guard it reported never ran in production.

// IsNotTransferError is returned when a transfer operation is attempted on a non-transfer transaction.
type IsNotTransferError struct {
	ID string
}

func (e *IsNotTransferError) Error() string {
	return fmt.Sprintf("transaction %s is not a transfer", e.ID)
}

// SelfTransferError is returned when a transfer-line's target account equals
// the parent transaction's account.
type SelfTransferError struct {
	AccountID string
}

func (e *SelfTransferError) Error() string {
	return fmt.Sprintf("transfer-line target account %s equals parent account; self-transfer is not allowed", e.AccountID)
}

// NotRegularAccountError is returned when CreateTransfer / UpdateTransfer is
// invoked with an investment-type account on either leg. Linked cash
// transfers that touch an investment account must go through
// investment.Service (TransferCash / DepositFromAccount /
// TransferCashBetweenInvestments) so the investment-side row is created as
// an investment.Transaction.
type NotRegularAccountError struct {
	AccountID string
	Type      string
}

func (e *NotRegularAccountError) Error() string {
	return fmt.Sprintf("account %s is an investment-type account (%s); use investment.Service for linked cash transfers", e.AccountID, e.Type)
}
