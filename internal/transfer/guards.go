package transfer

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// resolveAccounts loads both leg accounts, or reports which one is missing.
func (s *Service) resolveAccounts(ctx context.Context, fromID, toID types.ID) (from, to *account.Account, err error) {
	from, err = s.accountRepo.GetByID(ctx, fromID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load from-account: %w", err)
	}
	to, err = s.accountRepo.GetByID(ctx, toID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load to-account: %w", err)
	}
	return from, to, nil
}

// guardSpec runs every precondition for writing a transfer, in a FIXED order.
//
// The order is part of the contract. Today the error a user sees for, say, a
// same-account transfer between closed investment accounts depends entirely on
// which of the four paths they happened to take: transaction.CreateTransfer
// raises a ServiceValidationError wrapped in "failed to create transfer:", while
// the three investment paths raise a bare "cannot transfer between the same
// account" — and each checks the rules in a different sequence.
//
//  1. amount strictly positive     -> *InvalidAmountError
//  2. from != to                   -> *SameAccountError
//  3. both accounts exist          -> dberrors.NotFoundError (via resolveAccounts)
//  4. neither account closed       -> account.AccountClosedError
//  5. both accounts one currency   -> *account.CurrencyMismatchError
//  6. date >= both opening dates   -> account.ValidateTransactionDate's error
//  7. category exists + non-system -> dberrors.NotFoundError /
//     *transaction.SystemCategoryTransferError
//  8. category storable for Kind   -> *CategoryNotSupportedError
//  9. status cleared or uncleared  -> *LegStatusError
//
// Steps 7 and 8 are NEW ENFORCEMENT for the three investment paths:
// internal/investment performs no category validation whatsoever, and its
// comments explicitly delegate it to the caller. Inputs the investment paths
// accept today are rejected here. That is the point.
//
// Steps 5 and 6 and the system-category half of step 7 are left out for
// guardRestore, and only there: see guardMode.
func (s *Service) guardSpec(ctx context.Context, spec Spec, mode guardMode) (from, to *account.Account, err error) {
	if !spec.Amount.IsPositive() {
		return nil, nil, &InvalidAmountError{Amount: spec.Amount}
	}
	if spec.FromAccountID == spec.ToAccountID {
		return nil, nil, &SameAccountError{AccountID: spec.FromAccountID}
	}

	from, to, err = s.resolveAccounts(ctx, spec.FromAccountID, spec.ToAccountID)
	if err != nil {
		return nil, nil, err
	}

	if err := checkOpen(from, to); err != nil {
		return nil, nil, err
	}

	// A transfer writes one amount on both legs. Between two currencies that
	// moved 100 USD out and 100 JPY in, at a rate of 1 that nobody gave.
	if mode != guardRestore {
		if err := account.CheckTransferCurrency(from, to); err != nil {
			return nil, nil, err
		}
	}

	// Both legs are date-guarded against their OWN account's opening date. The
	// old paths guarded only the regular leg explicitly and relied on the
	// investment service's validateTransaction for the other, so a date guard
	// existed for every shape but through two different mechanisms.
	if mode != guardRestore {
		for _, acct := range []*account.Account{from, to} {
			if err := acct.ValidateTransactionDate(spec.Date); err != nil {
				return nil, nil, err
			}
		}
	}

	kind := ClassifyKind(from.Type, to.Type)
	err = s.guardCategory(ctx, kind, spec.CategoryID)
	if _, system := errors.AsType[*transaction.SystemCategoryTransferError](err); system && mode == guardRestore {
		err = nil
	}
	if err != nil {
		return nil, nil, err
	}

	// A transfer is voided through Void, not by writing void legs: the
	// investment ledger has no void status, and Void's contract is to preserve
	// the pre-void amounts for Restore. A reconciliation sets reconciled; a
	// transfer written as reconciled could not be edited back, because
	// checkMutable refuses a reconciled leg.
	if err := checkLegStatus(spec.Status); err != nil {
		return nil, nil, err
	}

	return from, to, nil
}

// guardMode tells guardSpec which kind of write it checks.
type guardMode int

const (
	// guardWrite checks a transfer that a verb writes now: a new transfer, or
	// an edit of one.
	guardWrite guardMode = iota
	// guardRestore checks a transfer that an undo writes back as it was:
	// Recreate (the undo of Delete) and Revert (the undo of Update). It leaves
	// out the checks that a transfer in the file can fail: the currency and the
	// system-category checks (a transfer saved before they existed), and the
	// opening-date check (LinkExisting links rows that are dated before their
	// account opened). Such a transfer can be deleted or edited, and the undo
	// must write it back, or it stays on top of the stack and stops every undo
	// under it. Every other step still applies.
	guardRestore
)

// guardCategory enforces both halves of the category rule: the category must
// exist and be non-system, and the transfer's Kind must have somewhere to store
// it.
//
// The second half is the domain home for a refusal currently implemented in five
// presentation-layer sites and nowhere in the domain — which is why
// investment.UpdateTransferCash can silently drop a category on its inv↔inv
// branch today.
func (s *Service) guardCategory(ctx context.Context, kind Kind, categoryID types.NullableID) error {
	if !categoryID.Valid {
		return nil
	}
	if !kind.StoresCategory() {
		return &CategoryNotSupportedError{Kind: kind}
	}

	cat, err := s.categoryRepo.GetByID(ctx, categoryID.ID)
	if err != nil {
		if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok {
			return err
		}
		return fmt.Errorf("failed to load transfer category: %w", err)
	}
	// Reuses the single existing owner of the non-system rule rather than
	// restating it.
	return transaction.ValidateTransferCategory(cat)
}

// guardLink runs every precondition for LinkExisting, in the order that
// LinkExisting's comment gives, and returns the category that the pair is to
// carry on both legs.
func (s *Service) guardLink(ctx context.Context, fromRow, toRow *transaction.Transaction) (types.NullableID, error) {
	fromAcct, err := s.checkLinkableRow(ctx, fromRow)
	if err != nil {
		return types.NullableID{}, err
	}
	toAcct, err := s.checkLinkableRow(ctx, toRow)
	if err != nil {
		return types.NullableID{}, err
	}
	if fromRow.AccountID == toRow.AccountID {
		return types.NullableID{}, &SameAccountError{AccountID: fromRow.AccountID}
	}
	if err := account.CheckTransferCurrency(fromAcct, toAcct); err != nil {
		return types.NullableID{}, err
	}
	if fromRow.Amount.IsZero() {
		return types.NullableID{}, &InvalidAmountError{Amount: fromRow.Amount}
	}
	if !fromRow.Amount.Neg().Equal(toRow.Amount) {
		return types.NullableID{}, &UnmatchedAmountsError{FromAmount: fromRow.Amount, ToAmount: toRow.Amount}
	}
	return linkCategory(fromRow, toRow), nil
}

// checkLinkableRow refuses a row that cannot become one leg of a transfer.
//
// A row that already has a transfer_id is a leg of another transfer, or the
// counterpart of a split's transfer line: a new transfer_id orphaned its old
// partner, or left the parent's line pointing at nothing. A void row is a
// record of a transaction that did not happen. A row with splits is not a
// transfer leg: no verb of this package writes one, and a whole transfer has
// no splits. A row with a system category (a Value Adjustment) is not half of
// a transfer, and no transfer may carry that category. A regular row in an
// investment account is not where that account's transfer legs live, and a
// closed account is frozen. It returns the row's account, so guardLink can
// compare the two accounts' currencies.
func (s *Service) checkLinkableRow(ctx context.Context, row *transaction.Transaction) (*account.Account, error) {
	if row.TransferID.Valid || row.TransferAccountID.Valid {
		return nil, &NotLinkableError{RowID: row.ID, Reason: reasonAlreadyTransfer}
	}
	if row.IsVoid() {
		return nil, &NotLinkableError{RowID: row.ID, Reason: reasonVoid}
	}
	splits, err := s.splitRepo.CountByTransaction(ctx, row.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to count the splits of transaction %s: %w", row.ID.String(), err)
	}
	if splits > 0 {
		return nil, &NotLinkableError{RowID: row.ID, Reason: reasonHasSplits}
	}
	// A linked pair is bank↔bank (the account check below refuses any other
	// kind), so both legs can store a category, and this checks only that the
	// category exists and is not a system one.
	if err := s.guardCategory(ctx, KindRegToReg, row.CategoryID); err != nil {
		return nil, err
	}
	acct, err := s.accountRepo.GetByID(ctx, row.AccountID)
	if err != nil {
		return nil, fmt.Errorf("failed to load the account of transaction %s: %w", row.ID.String(), err)
	}
	if acct.Type.IsInvestmentType() {
		return nil, &NotLinkableError{RowID: row.ID, Reason: reasonInvestmentAccount}
	}
	if err := checkOpen(acct); err != nil {
		return nil, err
	}
	return acct, nil
}

// linkCategory gives the category that a linked pair carries on both legs: a
// transfer carries one category. It is the outflow row's category when that
// row has one, else the inflow row's, so a pair where one side was categorized
// gets that category, and the outflow side wins when the two disagree. The
// amounts are equal and opposite and not zero, so one row is the outflow.
//
// LinkExisting decides this from the rows as they are in its transaction. A
// caller that decided it from an earlier read wrote its stale choice over a
// row that was re-categorized after that read.
func linkCategory(fromRow, toRow *transaction.Transaction) types.NullableID {
	out, in := fromRow, toRow
	if toRow.Amount.IsNegative() {
		out, in = toRow, fromRow
	}
	if out.CategoryID.Valid {
		return out.CategoryID
	}
	return in.CategoryID
}

// checkOpen refuses a write that touches a closed account. A closed account is
// frozen: no new rows, edits, deletes, voids or status changes, the rule
// transaction.Service enforces on every one of its own writes.
//
// This is the one closed-account guard of this package, so a new verb gets it
// by calling one function, not by restating the loop.
func checkOpen(accts ...*account.Account) error {
	for _, acct := range accts {
		if acct.IsClosed() {
			return &account.AccountClosedError{ID: acct.ID.String()}
		}
	}
	return nil
}

// CheckEditable returns the error that Update would give for t as it is, or
// nil. A caller that shows a form first asks it, so the user does not fill in
// a form that can only fail on save. Update makes the same checks again, in
// its transaction.
func CheckEditable(t *Transfer) error { return checkMutable(t) }

// checkMutable reports whether an existing transfer may be edited, voided or
// deleted. The checks run in a fixed order: split line, share transfer, a
// reconciled leg, a closed account on either side, then a void leg.
//
// internal/investment owns the rows that are not cash-transfer legs. Its
// writes have their own checks (investment.ReconciledRowError).
//
// Both legs are inspected, so a HALF-reconciled pair is refused — which is the
// case that matters, since reconciliation reconciles one leg at a time and never
// touches investment_transactions.
//
// Both accounts are inspected too. Each verb that comes here writes both legs,
// so a transfer to a closed account cannot be deleted or voided from the open
// side: that would change the closed account's balance. The TUI freezes only
// the register it shows, so the open side's register used to reach that write.
func checkMutable(t *Transfer) error {
	if t.Shape == ShapeSplitLine {
		return &SplitLineError{TransferID: t.TransferID, ParentID: t.ParentTransactionID}
	}
	if t.Movement == MovementShares {
		return &ShareTransferError{TransferID: t.TransferID}
	}
	for _, leg := range t.Legs() {
		if leg.Status == transaction.StatusReconciled {
			return &ReconciledLegError{TransferID: t.TransferID, RowID: leg.RowID}
		}
	}
	if err := checkOpen(t.FromAccount, t.ToAccount); err != nil {
		return err
	}
	// A void transfer is a record of a transfer that did not happen: only
	// Restore writes it. Delete refuses it too, as transaction.Service.Delete
	// refuses a void row: its $0 legs are not a transfer that Recreate (the
	// undo of Delete) can write back.
	return checkNoVoidLeg(t)
}

// checkNoVoidLeg refuses a transfer with a voided leg. A void is a state of the
// whole pair, so one void leg is enough to refuse.
func checkNoVoidLeg(t *Transfer) error {
	for _, leg := range t.Legs() {
		if leg.Status == transaction.StatusVoid {
			return &VoidLegError{TransferID: t.TransferID, RowID: leg.RowID}
		}
	}
	return nil
}

// checkLegStatus refuses a leg status that a status write may not set.
//
// Only the two states of the cleared toggle are settable. Void belongs to Void
// and Restore, which move the amounts together with the status: a status write
// alone gave a voided $0 pair a live status (or one leg of it, which left the
// pair half void). Reconciled belongs to internal/reconciliation, which sets it
// when a reconciliation finishes; a leg reconciled here could not be toggled
// back, because the guards refuse a reconciled leg.
func checkLegStatus(status transaction.Status) error {
	switch status {
	case transaction.StatusCleared, transaction.StatusUncleared:
		return nil
	default:
		return &LegStatusError{Status: status}
	}
}
