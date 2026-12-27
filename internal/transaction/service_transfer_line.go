package transaction

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// Transfer-line counterparts.
//
// A split line pointing at another account mints a paired counter-transaction in
// that account. This file owns the whole contract: creating the counterpart,
// routing it to the bank or investment ledger, mirroring later edits onto it,
// refusing the verbs it must not accept, and cascade-deleting it. Every write
// of a counterpart is a write of a row of its own account, so it follows that
// account's rules: a new row is not dated before the account opened, and a
// closed account, a reconciled row or a void row refuses the write (see
// guardCounterpartWrite).
//
// It is also the only cluster with a private dependency of its own —
// investmentCounterpart, used by these methods and nothing else in the package.

// SplitLineParent is the split transaction that owns a transfer line, as seen
// from the account that holds the line's counterpart.
type SplitLineParent struct {
	TransactionID types.ID
	AccountID     types.ID
	AccountName   string
	Date          types.Date
}

// SplitLineParents returns the parent of every split transfer line whose
// counterpart lives in accountID, keyed by the line's transfer_id.
//
// A register uses it to refuse a void or a delete of such a counterpart
// before it asks the user. The verbs refuse the row anyway: VoidTransaction
// and Delete with SplitLineCounterpartError, and transfer.Service with
// SplitLineError.
func (s *Service) SplitLineParents(ctx context.Context, accountID types.ID) (map[types.ID]SplitLineParent, error) {
	return s.splitRepo.ListLineParentsByTarget(ctx, accountID)
}

// LineCounterpart is the counterpart of a split's transfer line as it was
// before a write removed or changed it. TransferLineCounterparts reads it, and
// an undo that writes the line back (RecreateWithSplits, RevertWithSplits,
// RestoreVoidedTransactionWithSplits) gives it back, so that the counterpart
// comes back as it was: under its own row ID, so that another command on the
// undo or redo stack that names the row still finds it, and with the values
// that a user can change on it (a bank counterpart's memo, payee, category,
// status, date; an investment counterpart's status). Its date also comes back
// when the line stays: a date edit of the parent moves every counterpart to
// the new date, and the undo of the edit (Revert, RevertWithSplits) gives each
// one back its own date. So does a bank counterpart's category: an edit of the
// line can write over it (see mirrorToPairedCounterpart). The zero value is no counterpart: the line gets a
// new one.
type LineCounterpart struct {
	// Bank is the counterpart on the transactions table, every column of it.
	Bank *Transaction
	// Investment is the counterpart on investment_transactions.
	Investment *InvestmentCounterpart
}

// date returns the date of the counterpart c, and ok=false for the zero value.
// An investment counterpart with no date gets parentDate, as
// createTransferLineCounterpart gives it.
func (c LineCounterpart) date(parentDate types.Date) (types.Date, bool) {
	switch {
	case c.Bank != nil:
		return c.Bank.Date, true
	case c.Investment != nil && c.Investment.Date.IsZero():
		return parentDate, true
	case c.Investment != nil:
		return c.Investment.Date, true
	default:
		return types.Date{}, false
	}
}

// InvestmentCounterpart is what the transfer line does not give of an
// investment-side counterpart: its row ID, date, memo and status. A zero Date
// gives the parent's date, and an empty Status a new row's status.
type InvestmentCounterpart struct {
	ID     types.ID
	Date   types.Date
	Memo   string
	Status string
}

// createTransferLineCounterpart mints the paired counter-transaction for
// a transfer-line split. If the target account is investment-type, the
// row is created on the investment_transactions table via the configured
// InvestmentCounterpartPort; otherwise a regular transaction is
// created on the transactions table.
//
// A category on the split (a "categorized transfer", e.g. a loan payment's
// principal line labeled Loan:Principal) is mirrored onto a regular-side
// counterpart. The investment adapter row has no category column, so an
// investment-side counterpart carries none — the split line holds it alone.
//
// The split must already carry a valid TransferID (CreateWithSplits and
// planSplitReplacement mint it before calling here).
//
// saved is the counterpart that a write removed, and the zero value mints a
// new row on the parent's date. An undo passes the counterpart it kept, so the
// row comes back as it was. The line still gives the account, the amount and
// the link: they are the same unless the row is wrong, and then the pair still
// balances. A void bank counterpart keeps its zero amount: a void of one row
// before CRIT-10 made it, and the line's amount on a void row is a void row
// that moves money.
//
// The counterpart is a row of the target account, so a new one must not be
// dated before that account opened (account.DateBeforeOpeningError), on the
// bank side as on the investment side (CreateCounterpart). A row that an undo
// writes back is not checked against the opening date (see validateRestored).
func (s *Service) createTransferLineCounterpart(ctx context.Context,
	parentAcctID types.ID,
	parentDate types.Date,
	split *Split,
	saved LineCounterpart,
) error {
	targetAcctID := split.TransferAccountID.ID
	counterAmount := split.Amount.Neg()
	transferID := split.TransferID.ID

	// Guard the target account: it must be open, and an investment target
	// requires the counterpart adapter. Guards CreateWithSplits and
	// ReplaceSplits (whose added lines include a line moved to a new target).
	isInv, err := s.ensureTransferTargetRoutable(ctx, targetAcctID)
	if err != nil {
		return err
	}

	if isInv {
		date, memo, status, rowID := parentDate, "", "", types.NilID
		if inv := saved.Investment; inv != nil {
			memo, status, rowID = inv.Memo, inv.Status, inv.ID
			if !inv.Date.IsZero() {
				date = inv.Date
			}
		}
		if _, err := s.investmentCounterpart.CreateCounterpart(ctx,
			s.q(),
			targetAcctID, parentAcctID, date, counterAmount, memo, status, transferID, rowID,
		); err != nil {
			return investmentCounterpartError(err)
		}
		return nil
	}

	var paired *Transaction
	validate := s.validateTransaction
	if saved.Bank != nil {
		row := *saved.Bank
		paired = &row
		paired.AccountID = targetAcctID
		if !paired.IsVoid() {
			paired.Amount = counterAmount
		}
		validate = validateRestored
	} else {
		paired = newLineCounterpart(parentAcctID, parentDate, split)
	}
	paired.SetTransfer(transferID, parentAcctID)
	if err := validate(ctx, paired); err != nil {
		return err
	}
	if err := s.txnRepo.Create(ctx, paired); err != nil {
		return fmt.Errorf("failed to create paired transfer transaction: %w", err)
	}
	return nil
}

// newLineCounterpart makes the new bank-side counterpart of a transfer line
// whose parent is in parentAcctID on parentDate.
func newLineCounterpart(parentAcctID types.ID, parentDate types.Date, split *Split) *Transaction {
	paired := NewTransaction(split.TransferAccountID.ID, parentDate, split.Amount.Neg())
	if !split.CategoryID.IsNil() {
		paired.SetCategory(split.CategoryID)
	}
	paired.SetTransfer(split.TransferID.ID, parentAcctID)
	return paired
}

// checkNewLineCounterpart returns the error that createTransferLineCounterpart
// gives for a new counterpart (one that no undo writes back), or nil. It only
// reads.
func (s *Service) checkNewLineCounterpart(ctx context.Context, parentAcctID types.ID, parentDate types.Date, split *Split) error {
	isInv, err := s.ensureTransferTargetRoutable(ctx, split.TransferAccountID.ID)
	if err != nil {
		return err
	}
	if !isInv {
		return s.validateTransaction(ctx, newLineCounterpart(parentAcctID, parentDate, split))
	}
	if err := s.investmentCounterpart.CheckCounterpart(ctx,
		s.accountRepo, split.TransferAccountID.ID, parentAcctID, parentDate, split.Amount.Neg(),
	); err != nil {
		return investmentCounterpartError(err)
	}
	return nil
}

func investmentCounterpartError(err error) error {
	return fmt.Errorf("failed to create investment-side paired transfer transaction: %w", err)
}

// targetIsInvestment reports whether the given account is an investment-
// type account (TypeInvestment or TypeHSAInvestment).
func (s *Service) targetIsInvestment(ctx context.Context, acctID types.ID) (bool, error) {
	acct, err := s.accountRepo.GetByID(ctx, acctID)
	if err != nil {
		return false, fmt.Errorf("failed to load target account: %w", err)
	}
	return acct.Type.IsInvestmentType(), nil
}

// ensureTransferTargetRoutable verifies a transfer-line's target account can
// receive a paired counter-transaction: it must be open, and an investment
// target requires the investment-counterpart adapter to be wired. It returns
// whether the target is an investment account so the caller can route the
// counterpart to the right table without re-loading it. Reused by
// createTransferLineCounterpart and ReplaceSplits' pre-flight so a rewrite of
// the split rows can't strand a would-be counterpart.
func (s *Service) ensureTransferTargetRoutable(ctx context.Context, targetAcctID types.ID) (bool, error) {
	if err := s.ensureAccountOpen(ctx, targetAcctID); err != nil {
		return false, err
	}
	isInv, err := s.targetIsInvestment(ctx, targetAcctID)
	if err != nil {
		return false, err
	}
	if isInv && s.investmentCounterpart == nil {
		return false, &NoInvestmentCounterpartError{AccountID: targetAcctID.String()}
	}
	return isInv, nil
}

// investmentPort returns the investment-counterpart adapter, to look for the
// counterpart of a transfer line to targetAcctID that is not on the
// transactions table. With no adapter, it gives nil for a bank target (the
// line has no counterpart there) and refuses an investment target with
// NoInvestmentCounterpartError: the counterpart can be there, and a write
// that skipped it would leave it behind (a delete of the parent), or lose it
// (an undo that did not keep it), or leave it on its old date.
func (s *Service) investmentPort(ctx context.Context, targetAcctID types.ID) (InvestmentCounterpartPort, error) {
	if s.investmentCounterpart != nil {
		return s.investmentCounterpart, nil
	}
	isInv, err := s.targetIsInvestment(ctx, targetAcctID)
	if err != nil || !isInv {
		return nil, err
	}
	return nil, &NoInvestmentCounterpartError{AccountID: targetAcctID.String()}
}

// ensureLineCurrencies refuses a transfer line among splits whose target
// account keeps another currency than the parent's account, parentAcctID,
// with a *account.CurrencyMismatchError. The line's counterpart gets the
// line's amount, negated, so the two accounts must keep one currency: tmoney
// has no exchange rates. The parent's account is the From side of the error.
func (s *Service) ensureLineCurrencies(ctx context.Context, parentAcctID types.ID, splits []*Split) error {
	var parent *account.Account
	for _, split := range splits {
		if !split.TransferAccountID.Valid {
			continue
		}
		if parent == nil {
			acct, err := s.accountRepo.GetByID(ctx, parentAcctID)
			if err != nil {
				return fmt.Errorf("failed to load the account of the split transaction: %w", err)
			}
			parent = acct
		}
		target, err := s.accountRepo.GetByID(ctx, split.TransferAccountID.ID)
		if err != nil {
			return fmt.Errorf("failed to load target account: %w", err)
		}
		if err := account.CheckTransferCurrency(parent, target); err != nil {
			return err
		}
	}
	return nil
}

// ensureTransferLineCategories refuses a transfer line among splits whose
// category is a system category (Transfer, Value Adjustment), with a
// *SystemCategoryTransferError: a transfer line is a transfer, and
// ValidateTransferCategory is the rule of every transfer. A line without a
// category, and a categorized line that moves no money, are not checked.
func (s *Service) ensureTransferLineCategories(ctx context.Context, splits []*Split) error {
	for _, split := range splits {
		if !split.TransferAccountID.Valid || split.CategoryID.IsNil() {
			continue
		}
		if err := s.ensureTransferCategory(ctx, split.CategoryID); err != nil {
			return err
		}
	}
	return nil
}

// ensureTransferCategory refuses the category id as the label of a transfer
// line when it is a system category (see ensureTransferLineCategories).
func (s *Service) ensureTransferCategory(ctx context.Context, id types.ID) error {
	cat, err := s.splitRepo.lineCategory(ctx, id)
	if err != nil {
		return err
	}
	return ValidateTransferCategory(cat)
}

// TransferLineCounterparts returns the counterpart of each transfer line in
// splits as it is now, keyed by the line's transfer_id. The counterpart can be
// in either ledger. A line whose counterpart is missing has no entry.
//
// A command that removes split lines (a delete, a void, an edit) keeps the
// result before it writes, and the write that puts the lines back gets it, so
// that each counterpart comes back as it was (see LineCounterpart).
func (s *Service) TransferLineCounterparts(ctx context.Context, splits []*Split) (map[types.ID]LineCounterpart, error) {
	saved := make(map[types.ID]LineCounterpart)
	for _, split := range splits {
		if !split.TransferAccountID.Valid || !split.TransferID.Valid {
			continue
		}
		transferID := split.TransferID.ID
		paired, err := s.findPairedByTransferID(ctx, transferID)
		if err != nil {
			return nil, err
		}
		if paired != nil {
			saved[transferID] = LineCounterpart{Bank: paired}
			continue
		}
		port, err := s.investmentPort(ctx, split.TransferAccountID.ID)
		if err != nil {
			return nil, err
		}
		if port == nil {
			continue
		}
		rowID, _, found, err := port.FindCounterpart(ctx, s.q(), transferID)
		if err != nil {
			return nil, err
		}
		if !found {
			continue
		}
		date, memo, status, err := port.ReadCounterpart(ctx, s.q(), rowID)
		if err != nil {
			return nil, err
		}
		saved[transferID] = LineCounterpart{Investment: &InvestmentCounterpart{ID: rowID, Date: date, Memo: memo, Status: status}}
	}
	return saved, nil
}

// findPairedByTransferID returns the paired single-line counter-transaction
// for a transfer-line's transfer_id, or nil if none exists. The parent
// (multi-line) transaction is not marked as a transfer, so only the paired
// counterpart lives on the transactions table with that transfer_id.
func (s *Service) findPairedByTransferID(ctx context.Context, transferID types.ID) (*Transaction, error) {
	matches, err := s.txnRepo.ListByTransferID(ctx, transferID)
	if err != nil {
		return nil, err
	}
	if len(matches) == 0 {
		return nil, nil
	}
	return matches[0], nil
}

// counterpartWrite is what a write of a split does to the counterpart of one
// of its transfer lines (see guardCounterpartWrite).
type counterpartWrite int

const (
	// deleteCounterpart removes the counterpart with its line: a delete or a
	// void of the parent, or an edit that removes or moves the line.
	deleteCounterpart counterpartWrite = iota
	// mirrorAmount writes the line's new amount onto the counterpart, and on
	// the bank side the line's new category too, when that changed.
	mirrorAmount
	// mirrorCategory writes only the line's new category. A bank counterpart
	// takes it. An investment counterpart has no category column, so it is not
	// written.
	mirrorCategory
)

// foundCounterpart is the counterpart of a transfer line as
// guardCounterpartWrite finds it: a row on the transactions table (bank), a
// row on investment_transactions (invID), or none (found is false).
type foundCounterpart struct {
	bank  *Transaction
	invID types.ID
	found bool
}

// guardCounterpartWrite finds the counterpart of the transfer line transferID,
// whose target account is targetAcctID, and refuses write when the
// counterpart is not open to it. A write of the counterpart is a write of a
// row of the target account, so it follows the rules of an edit or a delete
// of that row:
//
//   - a reconciled counterpart refuses with IsReconciledError;
//   - a counterpart in a closed account refuses with
//     account.AccountClosedError: a closed account is frozen, and the write
//     changes its balance;
//   - a void bank counterpart refuses a mirror with IsVoidError: the line's
//     amount on a void row makes a void row that moves money.
//
// A delete of a void counterpart is allowed. Only a void of the one row,
// before CRIT-10 refused it, made one, and its pair does not balance. A
// refusal would leave the parent with no delete, no void and no edit of the
// line, and the delete removes the bad pair. The undo writes the void row back
// as it was (see createTransferLineCounterpart).
//
// mirrorCategory does not touch an investment counterpart, so it does not
// look one up. found is false when there is no counterpart to write.
func (s *Service) guardCounterpartWrite(ctx context.Context, transferID, targetAcctID types.ID, write counterpartWrite) (foundCounterpart, error) {
	paired, err := s.findPairedByTransferID(ctx, transferID)
	if err != nil {
		return foundCounterpart{}, err
	}
	if paired != nil {
		row := foundCounterpart{bank: paired, found: true}
		switch {
		case write != deleteCounterpart && paired.IsVoid():
			return row, &IsVoidError{ID: paired.ID.String()}
		case paired.IsReconciled():
			return row, &IsReconciledError{ID: paired.ID.String()}
		}
		return row, s.ensureAccountOpen(ctx, paired.AccountID)
	}
	if write == mirrorCategory {
		return foundCounterpart{}, nil
	}
	port, err := s.investmentPort(ctx, targetAcctID)
	if err != nil || port == nil {
		return foundCounterpart{}, err
	}
	rowID, reconciled, found, err := port.FindCounterpart(ctx, s.q(), transferID)
	if err != nil || !found {
		return foundCounterpart{}, err
	}
	row := foundCounterpart{invID: rowID, found: true}
	if reconciled {
		return row, &IsReconciledError{ID: rowID.String()}
	}
	return row, s.ensureAccountOpen(ctx, targetAcctID)
}

// mirrorToPairedCounterpart syncs the counterpart of a retained transfer line
// to the line's new amount and category, after guardCounterpartWrite lets it.
// Its amount is the line's amount, negated.
//
// A bank counterpart takes the line's category (an unset one clears it) only
// when the line's category changed. A counterpart can have a category of its
// own, from an edit of that row, and a change of the line's amount does not
// write over it. An investment counterpart has no category column, so it takes
// only an amount change.
//
// saved is the counterpart as an undo kept it, and the zero value for an edit.
// A bank counterpart gets back the category that saved has, which can be
// another than the line's.
func (s *Service) mirrorToPairedCounterpart(ctx context.Context, change retainedTransferChange, saved LineCounterpart) error {
	row, err := s.guardCounterpartWrite(ctx, change.transferID, change.targetAcctID, change.write())
	if err != nil || !row.found {
		return err
	}
	newAmount := change.newAmount.Neg()
	if row.bank != nil {
		row.bank.Amount = newAmount
		switch {
		case saved.Bank != nil:
			row.bank.CategoryID = saved.Bank.CategoryID
		case change.categoryChanged:
			row.bank.CategoryID = change.newCategory
		}
		return s.txnRepo.Update(ctx, row.bank)
	}
	return s.investmentCounterpart.UpdateCounterpartAmount(ctx, s.q(), row.invID, newAmount)
}

// redateLineCounterparts moves the counterpart of each transfer line in splits
// to the date that dateOf gives for the line's transfer_id. ok=false, or a
// counterpart that is on that date already, leaves the counterpart as it is,
// and so does a line with no counterpart.
//
// A counterpart that moves must be open to an edit: a reconciled or void one
// refuses with IsReconciledError or IsVoidError, one in a closed account with
// account.AccountClosedError, and a date before its account's opening date
// with account.DateBeforeOpeningError. The caller's transaction then writes
// nothing.
//
// restore is an undo that writes back each counterpart's own date: that date
// is not checked against the account's opening date (see validateRestored).
func (s *Service) redateLineCounterparts(ctx context.Context, splits []*Split, dateOf func(transferID types.ID) (types.Date, bool), restore bool) error {
	for _, split := range splits {
		if !split.TransferAccountID.Valid || !split.TransferID.Valid {
			continue
		}
		date, ok := dateOf(split.TransferID.ID)
		if !ok {
			continue
		}
		if err := s.redateLineCounterpart(ctx, split.TransferID.ID, split.TransferAccountID.ID, date, restore); err != nil {
			return err
		}
	}
	return nil
}

// keptDates gives redateLineCounterparts the date of each counterpart as an
// undo kept it: counterparts holds them by transfer_id, and parentDate is the
// date of the row that the undo writes back (see LineCounterpart.date). A line
// with no kept counterpart is left as it is.
func keptDates(counterparts map[types.ID]LineCounterpart, parentDate types.Date) func(types.ID) (types.Date, bool) {
	return func(transferID types.ID) (types.Date, bool) {
		return counterparts[transferID].date(parentDate)
	}
}

// redateLineCounterpart moves the counterpart linked to transferID, in either
// ledger, to date. targetAcctID is the account of the line's target. See
// redateLineCounterparts.
func (s *Service) redateLineCounterpart(ctx context.Context, transferID, targetAcctID types.ID, date types.Date, restore bool) error {
	paired, err := s.findPairedByTransferID(ctx, transferID)
	if err != nil {
		return err
	}
	if paired != nil {
		if paired.Date.Equal(date) {
			return nil
		}
		if paired.IsVoid() {
			return &IsVoidError{ID: paired.ID.String()}
		}
		if paired.IsReconciled() {
			return &IsReconciledError{ID: paired.ID.String()}
		}
		if err := s.ensureAccountOpen(ctx, paired.AccountID); err != nil {
			return err
		}
		paired.Date = date
		validate := s.validateTransaction
		if restore {
			validate = validateRestored
		}
		if err := validate(ctx, paired); err != nil {
			return err
		}
		if err := s.txnRepo.Update(ctx, paired); err != nil {
			return fmt.Errorf("failed to move the counterpart of a transfer line: %w", err)
		}
		return nil
	}
	port, err := s.investmentPort(ctx, targetAcctID)
	if err != nil || port == nil {
		return err
	}
	rowID, reconciled, found, err := port.FindCounterpart(ctx, s.q(), transferID)
	if err != nil || !found {
		return err
	}
	current, _, _, err := port.ReadCounterpart(ctx, s.q(), rowID)
	if err != nil {
		return err
	}
	if current.Equal(date) {
		return nil
	}
	if reconciled {
		return &IsReconciledError{ID: rowID.String()}
	}
	if err := port.UpdateCounterpartDate(ctx, s.q(), rowID, date, restore); err != nil {
		return fmt.Errorf("failed to move the investment-side counterpart of a transfer line: %w", err)
	}
	return nil
}

// transferRowError returns the refusal for a verb that writes one row
// (VoidTransaction, Delete, ReplaceSplits) when it is given a transfer-linked
// row: a leg of a whole transfer gets IsTransferError, and the counterpart of
// a split's transfer line gets SplitLineCounterpartError, which names the
// parent.
func (s *Service) transferRowError(ctx context.Context, txn *Transaction) error {
	parentSplit, err := s.splitRepo.GetByTransferID(ctx, txn.TransferID.ID)
	if err != nil {
		return err
	}
	if parentSplit == nil {
		return &IsTransferError{ID: txn.ID.String()}
	}
	return &SplitLineCounterpartError{ID: txn.ID.String(), ParentID: parentSplit.TransactionID.String()}
}

// deleteTransferLinePairs deletes the counterpart of every transfer line of the
// parent transaction parentID. A counterpart that guardCounterpartWrite does
// not let go (reconciled, or in a closed account) refuses the cascade, so the
// parent and its other splits stay as they are.
func (s *Service) deleteTransferLinePairs(ctx context.Context, parentID types.ID) error {
	splits, err := s.splitRepo.ListByTransaction(ctx, parentID)
	if err != nil {
		return fmt.Errorf("failed to list splits for delete cascade: %w", err)
	}
	for _, split := range splits {
		if !split.TransferAccountID.Valid || !split.TransferID.Valid {
			continue
		}
		if err := s.deletePairedCounterTransaction(ctx, split.TransferID.ID, split.TransferAccountID.ID); err != nil {
			return err
		}
	}
	return nil
}

// deletePairedCounterTransaction removes the counterpart of the transfer line
// transferID, whose target account is targetAcctID, from either ledger, after
// guardCounterpartWrite lets it. A line with no counterpart is a no-op.
func (s *Service) deletePairedCounterTransaction(ctx context.Context, transferID, targetAcctID types.ID) error {
	row, err := s.guardCounterpartWrite(ctx, transferID, targetAcctID, deleteCounterpart)
	if err != nil || !row.found {
		return err
	}
	if row.bank != nil {
		if err := s.txnRepo.Delete(ctx, row.bank.ID); err != nil {
			return fmt.Errorf("failed to delete paired transfer transaction: %w", err)
		}
		return nil
	}
	if err := s.investmentCounterpart.DeleteCounterpart(ctx, s.q(), row.invID); err != nil {
		return fmt.Errorf("failed to delete investment-side paired transfer transaction: %w", err)
	}
	return nil
}
