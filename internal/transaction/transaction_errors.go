package transaction

import (
	"fmt"
)

// IsTransferError is returned when a whole-transaction transfer leg is handed to
// a plain-transaction verb (Update, Delete, VoidTransaction), or given splits
// (CreateWithSplits, ReplaceSplits): the other leg moves the whole amount, so
// the row cannot also be a split.
//
// Those verbs address ONE row. A transfer is two rows, and its counterpart may
// live in investment_transactions, so acting on one leg here would silently
// orphan the other. transfer.Service owns the pair.
//
// A transfer LINE's counterpart inside a multi-line split is NOT this error: the
// split lifecycle owns those. Update edits one, but not its amount or its
// account (CounterpartChangeError); VoidTransaction and Delete refuse one with
// SplitLineCounterpartError.
type IsTransferError struct {
	ID string
}

func (e *IsTransferError) Error() string {
	return fmt.Sprintf(
		"transaction %s is a leg of a transfer; edit, void or delete the transfer itself",
		e.ID,
	)
}

// SplitLineCounterpartError is returned when VoidTransaction or Delete is
// given the counterpart of a transfer line in a multi-line split (e.g. the 401k
// deposit of a paycheck), or when ReplaceSplits is asked to give it splits: the
// parent's line gives its whole amount.
//
// A void zeroes one row. The parent's split line would still move the old
// amount to this account, so the pair would no longer balance, and a later
// edit of the parent would write the amount back onto the void row. A delete
// would have to remove the parent's line too, which leaves the parent's splits
// short of its amount. Void or delete the parent transaction, or remove the
// line from its splits.
type SplitLineCounterpartError struct {
	ID       string
	ParentID string
}

func (e *SplitLineCounterpartError) Error() string {
	return fmt.Sprintf(
		"transaction %s is the other side of a transfer line in split transaction %s; "+
			"void or delete the parent transaction, or edit its splits",
		e.ID, e.ParentID,
	)
}

// NoInvestmentCounterpartError is returned when a transfer line's counterpart
// is, or would be, in the investment account AccountID, and the service was
// built with no investment-counterpart adapter (see NewService). Without the
// adapter the service cannot find, write or delete that row, so it refuses
// rather than leave the counterpart behind.
type NoInvestmentCounterpartError struct {
	AccountID string
}

func (e *NoInvestmentCounterpartError) Error() string {
	return fmt.Sprintf(
		"a transfer line's counterpart is in investment account %s, but transaction.Service has no investment-counterpart adapter",
		e.AccountID,
	)
}

// CounterpartChangeError is returned when Update is asked to change the amount
// or the account of the counterpart of a transfer line in a multi-line split
// (e.g. the 401k deposit of a paycheck). The parent's line gives both: the
// amount is the line's amount, negated, and the account is the line's target.
//
// An amount change used to go onto the parent's line, which left the parent's
// splits short of its amount: no line takes up a difference by itself (see
// "Hard Validation" in specs/multiline-splits-and-paycheck.md). An account
// change left the line pointing at an account that holds no counterpart. Edit
// the line in the parent's splits.
type CounterpartChangeError struct {
	ID       string
	ParentID string
	// Field is "amount" or "account".
	Field string
}

func (e *CounterpartChangeError) Error() string {
	return fmt.Sprintf(
		"the %s of transaction %s comes from a transfer line in split transaction %s; edit the line in the parent's splits",
		e.Field, e.ID, e.ParentID,
	)
}

// SplitAccountChangeError is returned when Update is asked to move a split
// transaction that has a transfer line to another account. The counterpart of
// each line names the parent's account as its other side, and the new account
// can keep another currency, or be the target of a line. Delete the
// transaction and enter it again in the other account.
type SplitAccountChangeError struct {
	ID string
}

func (e *SplitAccountChangeError) Error() string {
	return fmt.Sprintf(
		"transaction %s has a transfer line in its splits and cannot move to another account; delete it and enter it again there",
		e.ID,
	)
}

// TransferLinkChangeError is returned when Update is asked to change the
// transfer_id or the transfer_account_id of a row. Update writes one row, so a
// change of its link makes a half-linked transfer, or leaves the other side of
// a transfer, or a split's transfer line, with no row. transfer.Service makes,
// links and removes transfers, and a split's lines change with its splits.
type TransferLinkChangeError struct {
	ID string
}

func (e *TransferLinkChangeError) Error() string {
	return fmt.Sprintf(
		"transaction %s: an edit cannot change its transfer link; edit the transfer, or the lines of the split transaction",
		e.ID,
	)
}

// EditStatusError is returned when Update or RestoreVoidedTransaction is asked
// to write a status other than cleared or uncleared. VoidTransaction voids a
// row: it zeroes the row and removes its splits and their counterparts, and an
// edit to void did none of that. A reconciliation reconciles a row. A restore
// writes back the status that the void found, and a void refuses a void row
// and a reconciled row.
type EditStatusError struct {
	ID     string
	Status Status
}

func (e *EditStatusError) Error() string {
	switch e.Status {
	case StatusVoid:
		return fmt.Sprintf("transaction %s cannot be set to void by an edit; void it", e.ID)
	case StatusReconciled:
		return fmt.Sprintf("transaction %s cannot be set to reconciled by an edit; a reconciliation sets that status", e.ID)
	default:
		return fmt.Sprintf("transaction %s: invalid status %q (want cleared or uncleared)", e.ID, e.Status)
	}
}

// HasSplitsError is returned when a transaction with splits has a category set.
type HasSplitsError struct {
	ID string
}

func (e *HasSplitsError) Error() string {
	return fmt.Sprintf("transaction %s has splits and cannot have a category set", e.ID)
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

// NotRegularAccountError is returned when a register row (a row of the
// transactions table) is written in an account that keeps its rows on the
// investment ledger (account.Type.IsInvestmentType). The investment register
// and every balance of such an account read investment_transactions only, so
// the row would not show anywhere, and a type change of the account could no
// longer empty its ledger. See CheckRegisterAccount.
type NotRegularAccountError struct {
	AccountID   string
	AccountName string
	Type        string
}

func (e *NotRegularAccountError) Error() string {
	return fmt.Sprintf("the %q account is an investment account (%s): its rows go in the investment register, not in a register of the regular ledger",
		e.AccountName, e.Type)
}
