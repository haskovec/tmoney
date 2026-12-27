package investment

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// The investment side of a bank-to-investment transfer.
//
// internal/transaction owns the bank side and calls in through the
// InvestmentCounterpartPort interface it declares itself; the six methods here
// are what satisfy it.
//
// CounterpartService is the smallest possible extracted type, and deliberately
// so: it holds two repositories and NOTHING ELSE — no *db.DB, no bound-tx field,
// no reference to Service. That is not an accident of this cluster, it is the
// property that makes the cluster extractable at all. Every method takes the
// caller's db.Queryer as a parameter and binds per call, so this type can never
// open a transaction, and therefore can never nest one (which DuckDB has no
// savepoints for, and which would deadlock db.WithTx's mutex).
//
// It also makes the section 4 exit criterion trivial to check by eye: InTx must
// rebind every field the type holds, and there are two.
type CounterpartService struct {
	repo        *Repository
	accountRepo *account.Repository
}

// NewCounterpartService creates the investment-side counterpart port.
func NewCounterpartService(repo *Repository, accountRepo *account.Repository) *CounterpartService {
	return &CounterpartService{repo: repo, accountRepo: accountRepo}
}

// InTx returns a copy bound to tx, with BOTH fields rebound so every read and
// write joins the caller's transaction. There is no tx field to set, because
// this type never opens one.
func (s *CounterpartService) InTx(tx db.Queryer) *CounterpartService {
	c := *s
	c.repo = s.repo.WithTx(tx)
	c.accountRepo = s.accountRepo.WithTx(tx)
	return &c
}

// CreateCounterpart mints a one-sided investment.Transaction of type
// TransferCash on invAcctID, linked by the caller-supplied transferID to
// otherAcctID. The signed amount controls direction (positive = cash arriving,
// negative = cash leaving), matching the sign of the destination leg of
// TransferCash / DepositFromAccount.
//
// Used by transaction.Service to mint the investment-side counterpart of a
// transfer-LINE split (e.g. a paycheck → 401k contribution line) whose target is
// an investment account. Satisfies transaction.InvestmentCounterpartPort.
//
// status is the row's status, and "" leaves a new row's status. rowID is the
// ID of the new row; zero mints one. An undo that writes back a removed
// counterpart passes its old status and ID, so the row comes back as itself,
// and its date is not checked against the account's opening date (see
// validateRestoredInvestmentTransaction).
//
// Every write runs on q, the caller's transaction, so the counterpart commits
// with the split row that owns it. Reads go through the bound copy too: an
// unbound read would miss the caller's own uncommitted writes.
func (s *CounterpartService) CreateCounterpart(ctx context.Context,
	q db.Queryer,
	invAcctID, otherAcctID types.ID,
	date types.Date,
	amount types.Money,
	memo, status string,
	transferID types.ID,
	rowID types.ID,
) (types.ID, error) {
	b := s.InTx(q)
	if err := requireOpenInvestmentAccount(ctx, b.accountRepo, invAcctID); err != nil {
		return types.ID{}, err
	}

	txn := newCounterpart(invAcctID, otherAcctID, date, amount, transferID)
	if !rowID.IsNil() {
		txn.ID = rowID
	}
	if memo != "" {
		txn.SetMemo(memo)
	}
	if status != "" {
		parsed, err := ParseTransactionStatus(status)
		if err != nil {
			return types.ID{}, err
		}
		txn.Status = parsed
	}

	validate := validateInvestmentTransaction
	if !rowID.IsNil() {
		validate = validateRestoredInvestmentTransaction
	}
	if err := validate(ctx, b.accountRepo, txn); err != nil {
		return types.ID{}, err
	}

	if err := b.repo.Create(ctx, txn); err != nil {
		return types.ID{}, fmt.Errorf("failed to create investment-side counterpart: %w", err)
	}

	return txn.ID, nil
}

// newCounterpart makes the row of a transfer line in the account invAcctID.
func newCounterpart(invAcctID, otherAcctID types.ID, date types.Date, amount types.Money, transferID types.ID) *Transaction {
	txn := NewTransaction(invAcctID, date, TransactionTypeTransferCash, amount)
	txn.SetTransfer(transferID, otherAcctID)
	return txn
}

// CheckCounterpart returns the error that CreateCounterpart gives for a new
// row with these values, or nil. It reads only the account, from accounts.
func (s *CounterpartService) CheckCounterpart(ctx context.Context, accounts *account.Repository, invAcctID, otherAcctID types.ID, date types.Date, amount types.Money) error {
	if err := requireOpenInvestmentAccount(ctx, accounts, invAcctID); err != nil {
		return err
	}
	return validateInvestmentTransaction(ctx, accounts, newCounterpart(invAcctID, otherAcctID, date, amount, types.NewID()))
}

// FindCounterpart returns the investment row linked to the given transferID,
// reading on q so it sees the caller's uncommitted writes. Returns found=false
// (no error) if no investment-side row exists. reconciled reports whether the row
// is fully reconciled, which callers use to block cascading deletes/edits.
func (s *CounterpartService) FindCounterpart(ctx context.Context, q db.Queryer, transferID types.ID) (rowID types.ID, reconciled bool, found bool, err error) {
	rows, err := s.InTx(q).repo.ListByTransferID(ctx, transferID)
	if err != nil {
		return types.ID{}, false, false, fmt.Errorf("failed to look up investment-side counterpart: %w", err)
	}
	if len(rows) == 0 {
		return types.ID{}, false, false, nil
	}
	row := rows[0]
	return row.ID, row.IsReconciled(), true, nil
}

// ReadCounterpart returns the date, the memo and the status of the investment
// row rowID, read on q. A transfer line gives the row's other values, so an
// undo that keeps these three can write back the row that a delete, a void or
// an edit removed.
func (s *CounterpartService) ReadCounterpart(ctx context.Context, q db.Queryer, rowID types.ID) (types.Date, string, string, error) {
	row, err := s.InTx(q).repo.GetByID(ctx, rowID)
	if err != nil {
		return types.Date{}, "", "", fmt.Errorf("failed to read investment-side counterpart: %w", err)
	}
	return row.Date, row.Memo.String, row.Status.String(), nil
}

// DeleteCounterpart removes the investment row identified by rowID, on q. The
// account must be open (account.AccountClosedError): a closed account is
// frozen, and the delete changes its balance. The caller is responsible for
// the regular-side parent or counterpart cleanup; no cascade is performed
// here.
func (s *CounterpartService) DeleteCounterpart(ctx context.Context, q db.Queryer, rowID types.ID) error {
	b := s.InTx(q)
	row, err := b.repo.GetByID(ctx, rowID)
	if err != nil {
		return fmt.Errorf("failed to load investment-side counterpart: %w", err)
	}
	if err := requireOpenInvestmentAccount(ctx, b.accountRepo, row.AccountID); err != nil {
		return err
	}
	if err := b.repo.Delete(ctx, rowID); err != nil {
		return fmt.Errorf("failed to delete investment-side counterpart: %w", err)
	}
	return nil
}

// UpdateCounterpartAmount mirrors a transfer-line amount edit onto the
// investment-side counterpart row. The caller supplies the new signed amount in
// the destination's frame of reference (positive = cash arriving, negative =
// cash leaving) — i.e. the inverse of the parent split's amount.
//
// The account must be open (account.AccountClosedError), as for
// UpdateCounterpartDate. The caller is responsible for checking that the row is
// not reconciled before invoking this (use FindCounterpart's reconciled
// return). A no-op if the new amount already matches.
func (s *CounterpartService) UpdateCounterpartAmount(ctx context.Context, q db.Queryer, rowID types.ID, newAmount types.Money) error {
	b := s.InTx(q)
	row, err := b.repo.GetByID(ctx, rowID)
	if err != nil {
		return fmt.Errorf("failed to load investment-side counterpart: %w", err)
	}
	if row.TotalAmount.Equal(newAmount) {
		return nil
	}
	if err := requireOpenInvestmentAccount(ctx, b.accountRepo, row.AccountID); err != nil {
		return err
	}
	row.TotalAmount = newAmount
	if err := b.repo.Update(ctx, row); err != nil {
		return fmt.Errorf("failed to update investment-side counterpart amount: %w", err)
	}
	return nil
}

// UpdateCounterpartDate moves the investment-side counterpart row rowID to
// date, on q: the parent of its transfer line moved to that date, or, with
// restore, an undo writes back the row's own date. The account must be open
// (account.AccountClosedError), and the date must pass the checks of a new
// row, so it is not before the account's opening date
// (account.DateBeforeOpeningError). A date that an undo writes back is not
// checked against the opening date (validateRestoredInvestmentTransaction).
//
// The caller is responsible for checking that the row is not reconciled
// (FindCounterpart). A no-op if the row is on that date already.
func (s *CounterpartService) UpdateCounterpartDate(ctx context.Context, q db.Queryer, rowID types.ID, date types.Date, restore bool) error {
	b := s.InTx(q)
	row, err := b.repo.GetByID(ctx, rowID)
	if err != nil {
		return fmt.Errorf("failed to load investment-side counterpart: %w", err)
	}
	if row.Date.Equal(date) {
		return nil
	}
	if err := requireOpenInvestmentAccount(ctx, b.accountRepo, row.AccountID); err != nil {
		return err
	}
	row.Date = date
	validate := validateInvestmentTransaction
	if restore {
		validate = validateRestoredInvestmentTransaction
	}
	if err := validate(ctx, b.accountRepo, row); err != nil {
		return err
	}
	if err := b.repo.Update(ctx, row); err != nil {
		return fmt.Errorf("failed to update investment-side counterpart date: %w", err)
	}
	return nil
}
