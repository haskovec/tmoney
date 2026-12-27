package account

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// Balance holds the calculated balance information for an account.
type Balance struct {
	AccountID      types.ID
	CurrentBalance types.Money
	ClearedBalance types.Money
}

// Service provides business logic for account operations.
type Service struct {
	repo      *Repository
	db        *db.DB
	invLedger InvestmentLedger
	// tx is the caller's transaction of a copy that InTx made, and nil for
	// the service that NewService made.
	tx db.Queryer
}

// InvestmentLedger reports what an investment account still holds on the
// investment ledger. Close needs it because an investment account's cash and
// shares are rows this package cannot read without importing investment, which
// imports account. The register balance (account_balances) does not stand in
// for them: it is the opening balance plus register rows, and the investment
// cash already counts the opening balance.
//
// cash is the investment ledger's cash balance, the figure valuation reports
// as CashBalance. hasHoldings is true while any open lot or position still has
// shares, priced or not.
//
// q is the transaction to read in, and nil reads on the connection. Close
// gives it the transaction that writes the close, so the ledger read sees the
// rows that a caller wrote earlier in that transaction.
type InvestmentLedger interface {
	LedgerState(ctx context.Context, q db.Queryer, accountID types.ID) (cash types.Money, hasHoldings bool, err error)
}

// ServiceOption configures optional dependencies for the Service.
type ServiceOption func(*Service)

// WithInvestmentLedger lets Close judge an investment account by its
// investment ledger. Without it, Close refuses every investment account.
func WithInvestmentLedger(l InvestmentLedger) ServiceOption {
	return func(s *Service) {
		s.invLedger = l
	}
}

// NewService creates a new Service.
func NewService(repo *Repository, database *db.DB, opts ...ServiceOption) *Service {
	s := &Service{
		repo: repo,
		db:   database,
	}
	for _, opt := range opts {
		opt(s)
	}
	return s
}

// InTx returns a copy of the service bound to tx: its repository runs on tx, so
// Create, Update, Revert, Delete, Close, Reopen and the reads join the caller's
// transaction. A loan that a dialog or the CLI creates or
// edits writes its account in the transaction of its schedule and of the payee
// and categories that it creates (undo.PrepareCommand). The original service is
// unchanged. Close reads the investment ledger in tx too (InvestmentLedger).
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.repo = s.repo.WithTx(tx)
	return &c
}

// RunInTx runs fn on a copy of the service bound to one transaction: the
// caller's transaction on a copy that InTx made, else a new one. Each write
// runs its reads and its write in it, so no other write can come between the
// checks and the write. An undo command uses it to read the state that its
// undo writes back in the transaction of the write.
func (s *Service) RunInTx(ctx context.Context, fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s) // already bound: join the caller's transaction
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// errBoundDelete is the refusal of Delete on a copy that InTx made, for an
// account that has completed reconciliation sessions.
var errBoundDelete = errors.New("the delete of an account with completed reconciliations cannot join a caller's transaction")

// Create validates and creates a new account.
func (s *Service) Create(ctx context.Context, account *Account) error {
	if err := s.validateAccount(account); err != nil {
		return err
	}
	return s.RunInTx(ctx, func(b *Service) error {
		return b.repo.Create(ctx, account)
	})
}

// GetByID retrieves an account by its ID.
func (s *Service) GetByID(ctx context.Context, id types.ID) (*Account, error) {
	return s.repo.GetByID(ctx, id)
}

// GetByName retrieves an account by its name.
func (s *Service) GetByName(ctx context.Context, name string) (*Account, error) {
	return s.repo.GetByName(ctx, name)
}

// Update validates and updates an existing account.
//
// A type change that crosses ledgers (regular ⇄ investment) is refused with a
// LedgerChangeError while the ledger the account is leaving still holds rows
// for it. Same-ledger changes (checking → savings, investment →
// hsa_investment) pass through unchanged.
//
// A currency change is refused with a CurrencyChangeError while a transfer, or
// a schedule of one, joins the account to an account in another currency
// (Repository.CheckCurrencyChange): the transfer would then move one amount
// between two currencies.
//
// An edit cannot change a field that another operation owns (CheckEdit): it
// cannot close or reopen the account or change its close date, change the
// type, the opening balance or the opening date of a closed account, or turn
// lot tracking on or off while the account stays on one ledger.
//
// The checks read the stored account and the ledger in the transaction that
// writes the edit.
func (s *Service) Update(ctx context.Context, account *Account) error {
	return s.update(ctx, account, true)
}

// Revert writes back an account as it was before an edit: the undo of Update.
// It runs every check of Update but the currency check. The edit could not
// change a field that CheckEdit guards, so neither can its undo: an undo that
// finds the account closed or reopened since the edit is refused, as the
// undo of a register row of a closed account is. In a file saved
// before that check existed, a USD account can have a transfer with a EUR
// account; a change of the USD side to EUR makes it right and is allowed,
// and the undo of that change must write back what was there, or the undo
// stays on top of the undo stack and stops every undo under it.
func (s *Service) Revert(ctx context.Context, account *Account) error {
	return s.update(ctx, account, false)
}

// update is Update; checkCurrency runs Repository.CheckCurrencyChange.
func (s *Service) update(ctx context.Context, account *Account, checkCurrency bool) error {
	if err := s.validateAccount(account); err != nil {
		return err
	}
	return s.RunInTx(ctx, func(b *Service) error {
		before, err := b.repo.GetByID(ctx, account.ID)
		if err != nil {
			return err
		}
		if err := CheckEdit(before, account); err != nil {
			return err
		}
		if err := b.guardLedgerChange(ctx, before, account); err != nil {
			return err
		}
		if checkCurrency {
			if err := b.repo.CheckCurrencyChange(ctx, before, account.Currency); err != nil {
				return err
			}
		}
		return b.repo.Update(ctx, account)
	})
}

// guardLedgerChange compares the stored type's ledger with the requested one
// and refuses when the departing ledger is not empty.
func (s *Service) guardLedgerChange(ctx context.Context, before, account *Account) error {
	fromInv := before.Type.IsInvestmentType()
	if fromInv == account.Type.IsInvestmentType() {
		return nil
	}
	rows, err := s.repo.CountLedgerRows(ctx, account.ID, fromInv)
	if err != nil {
		return err
	}
	if rows > 0 {
		return &LedgerChangeError{
			AccountID: account.ID.String(),
			From:      before.Type,
			To:        account.Type,
			Rows:      rows,
		}
	}
	return nil
}

// Delete removes an account. It refuses with a HasDependentsError while any
// row still refers to the account (Repository.DeleteBlocker lists them), and
// it deletes the account's completed reconciliation sessions with it.
//
// The two deletes commit separately. DuckDB checks a foreign key against rows
// deleted earlier in the same transaction, so deleting the sessions and then
// the account in one transaction always fails on the sessions just removed.
// Each step checks the blockers first, so a refused delete writes nothing. If
// the second step fails anyway, the account stays and its completed sessions
// are gone; they described a ledger that was already empty.
//
// A copy that InTx made has the caller's transaction only, so it refuses an
// account that has completed sessions, before it writes.
func (s *Service) Delete(ctx context.Context, id types.ID) error {
	_, err := s.DeleteUndoable(ctx, id)
	return err
}

// DeleteUndoable is Delete, and it also returns the account that it deleted,
// for the undo of the delete. It reads the account in the transaction that
// deletes it, so an edit that came just before the delete is in it.
func (s *Service) DeleteUndoable(ctx context.Context, id types.ID) (*Account, error) {
	if s.tx != nil {
		sessions, err := s.repo.CountCompletedSessions(ctx, id)
		if err != nil {
			return nil, err
		}
		if sessions > 0 {
			return nil, errBoundDelete
		}
	} else if err := s.db.WithTx(ctx, func(tx db.Queryer) error {
		return s.repo.WithTx(tx).DeleteCompletedSessions(ctx, id)
	}); err != nil {
		return nil, err
	}

	// The first step is saved, so a cancel must not stop the second.
	ctx = context.WithoutCancel(ctx)
	var deleted *Account
	if err := s.RunInTx(ctx, func(b *Service) error {
		var err error
		if deleted, err = b.repo.GetByID(ctx, id); err != nil {
			return err
		}
		return b.repo.Delete(ctx, id)
	}); err != nil {
		return nil, err
	}
	return deleted, nil
}

// DeleteBlocker returns the HasDependentsError that Delete would return, or
// nil when the account can be deleted. It writes nothing, so a preview can
// warn before the user confirms.
func (s *Service) DeleteBlocker(ctx context.Context, id types.ID) error {
	blocker, err := s.repo.DeleteBlocker(ctx, id)
	if err != nil {
		return err
	}
	if blocker != nil {
		return blocker
	}
	return nil
}

// List returns all accounts, optionally filtered to active accounts only.
func (s *Service) List(ctx context.Context, activeOnly bool) ([]*Account, error) {
	return s.repo.List(ctx, activeOnly)
}

// BalanceAsOf returns the account's signed balance as of the given date
// (opening balance + non-void transactions dated on or before asOf, parent
// amounts only). Liabilities are negative. It is the single-account form of the
// net-worth as-of formula; the loan wizard's Edit-as-loan flow uses it to read
// the loan's live balance when it rebuilds the month-one snapshot.
func (s *Service) BalanceAsOf(ctx context.Context, id types.ID, asOf types.Date) (types.Money, error) {
	return s.repo.BalanceAsOf(ctx, id, asOf)
}

// GetBalance calculates and returns the balance information for an account.
// An ID with no account gives a *dberrors.NotFoundError, as GetByID does.
func (s *Service) GetBalance(ctx context.Context, id types.ID) (*Balance, error) {
	return s.repo.GetBalance(ctx, id)
}

// Close closes an account after validating it can be closed.
// An account can only be closed if it is empty — a zero register balance, or
// for an investment account zero cash and no shares on the investment ledger —
// and closedDate must fall within [max(opening_date, latest transaction date on
// either ledger), today].
//
// The checks, the read of the investment ledger (InvestmentLedger) too, run
// in the transaction that writes the close, so no row can come between them
// and the close, and a close in a caller's transaction sees the rows that the
// caller wrote in it.
func (s *Service) Close(ctx context.Context, id types.ID, closedDate types.Date) error {
	return s.RunInTx(ctx, func(b *Service) error {
		account, err := b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}

		if !account.Active {
			return &AlreadyClosedError{ID: id.String()}
		}

		if err := b.requireEmpty(ctx, account); err != nil {
			return err
		}

		if err := b.validateCloseDate(ctx, account, closedDate); err != nil {
			return err
		}

		account.Close(closedDate)
		return b.repo.Update(ctx, account)
	})
}

// requireEmpty returns a HasBalanceError unless the account holds nothing.
// A closed account is frozen, so closing one that still holds cash or shares
// strands them until it is reopened.
func (s *Service) requireEmpty(ctx context.Context, account *Account) error {
	if !account.Type.IsInvestmentType() {
		balance, err := s.GetBalance(ctx, account.ID)
		if err != nil {
			return err
		}
		if !balance.CurrentBalance.IsZero() {
			return &HasBalanceError{ID: account.ID.String(), Balance: balance.CurrentBalance}
		}
		return nil
	}

	// A file saved before HIGH-23 can hold register rows on an investment
	// account (a manual add, an import or a posted schedule wrote them;
	// transaction.Service refuses such a row now), and a close would freeze
	// them. Their total excludes the opening balance, which the investment
	// cash below counts.
	registerRows, err := s.repo.RegisterRowsTotal(ctx, account.ID)
	if err != nil {
		return err
	}
	if !registerRows.IsZero() {
		return &HasBalanceError{ID: account.ID.String(), Balance: registerRows, RegisterRows: true}
	}

	if s.invLedger == nil {
		return fmt.Errorf("cannot close investment account %s: %w", account.ID, ErrNoInvestmentLedger)
	}
	cash, held, err := s.invLedger.LedgerState(ctx, s.tx, account.ID)
	if err != nil {
		return fmt.Errorf("failed to read investment ledger for close: %w", err)
	}
	if !cash.IsZero() || held {
		return &HasBalanceError{ID: account.ID.String(), Balance: cash, HoldsShares: held, InvestmentCash: true}
	}
	return nil
}

// validateCloseDate enforces max(opening_date, latest_txn_date) <= closedDate <= today.
func (s *Service) validateCloseDate(ctx context.Context, account *Account, closedDate types.Date) error {
	today := types.Today()
	earliest := account.OpeningDate

	latest, err := s.repo.LatestTransactionDate(ctx, account.ID)
	if err != nil {
		return err
	}
	if latest.Valid && latest.Date.After(earliest) {
		earliest = latest.Date
	}

	if closedDate.Before(earliest) || closedDate.After(today) {
		return &InvalidCloseDateError{
			ID:       account.ID.String(),
			Date:     closedDate,
			Earliest: earliest,
			Today:    today,
		}
	}
	return nil
}

// Reopen reopens a closed account, clearing its close date. It reads and
// writes the account in one transaction.
func (s *Service) Reopen(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		account, err := b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}

		if account.Active {
			return &NotClosedError{ID: id.String()}
		}

		account.Reopen()
		return b.repo.Update(ctx, account)
	})
}

// RestoreClosed re-closes an account to an exact prior state, bypassing the
// zero-balance and close-date validation that Close enforces. It exists so undo
// can faithfully restore a previously-closed account (including one whose close
// date is NULL, e.g. a pre-existing closed account backfilled by migration 025)
// without a backfilled-NULL date or a since-changed balance tripping validation.
//
// It reads and writes the account in one transaction, so it writes back the
// other fields as they are stored when it writes.
func (s *Service) RestoreClosed(ctx context.Context, id types.ID, closedDate types.NullableDate) error {
	return s.RunInTx(ctx, func(b *Service) error {
		account, err := b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		account.Active = false
		account.ClosedDate = closedDate
		return b.repo.Update(ctx, account)
	})
}

// validateAccount validates an account and returns any validation errors.
func (s *Service) validateAccount(account *Account) error {
	errors := account.Validate()
	if errors.HasErrors() {
		return &types.ServiceValidationError{Errors: errors}
	}
	return nil
}
