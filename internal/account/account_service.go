package account

import (
	"database/sql"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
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
	LedgerState(q db.Queryer, accountID types.ID) (cash types.Money, hasHoldings bool, err error)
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

// InTx returns a copy of the service bound to tx: its repository and its own
// queries run on tx, so Create, Update, Revert, Close, Reopen and the reads
// join the caller's transaction. A loan that a dialog or the CLI creates or
// edits writes its account in the transaction of its schedule and of the payee
// and categories that it creates (undo.PrepareCommand). The original service is
// unchanged. Delete opens two transactions of its own (see Delete), so it
// refuses on a bound copy. Close reads the investment ledger in tx too
// (InvestmentLedger).
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.repo = s.repo.WithTx(tx)
	return &c
}

// q returns the caller's transaction of a bound copy, else the connection.
func (s *Service) q() db.Queryer {
	if s.tx != nil {
		return s.tx
	}
	return s.db.Conn()
}

// runInTx runs fn on a copy of the service bound to one transaction: the
// caller's transaction on a copy that InTx made, else a new one. Each write
// that reads the account first (Update, Revert, Close, Reopen and
// RestoreClosed) runs its reads and its write in it, so no other write can
// come between the checks and the write.
func (s *Service) runInTx(fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s) // already bound: join the caller's transaction
	}
	return s.db.WithTx(func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// errBoundDelete is the refusal of Delete on a copy that InTx made.
var errBoundDelete = errors.New("account delete cannot join a caller's transaction")

// Create validates and creates a new account.
func (s *Service) Create(account *Account) error {
	if err := s.validateAccount(account); err != nil {
		return err
	}
	return s.repo.Create(account)
}

// GetByID retrieves an account by its ID.
func (s *Service) GetByID(id types.ID) (*Account, error) {
	return s.repo.GetByID(id)
}

// GetByName retrieves an account by its name.
func (s *Service) GetByName(name string) (*Account, error) {
	return s.repo.GetByName(name)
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
func (s *Service) Update(account *Account) error {
	return s.update(account, true)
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
func (s *Service) Revert(account *Account) error {
	return s.update(account, false)
}

// update is Update; checkCurrency runs Repository.CheckCurrencyChange.
func (s *Service) update(account *Account, checkCurrency bool) error {
	if err := s.validateAccount(account); err != nil {
		return err
	}
	return s.runInTx(func(b *Service) error {
		before, err := b.repo.GetByID(account.ID)
		if err != nil {
			return err
		}
		if err := CheckEdit(before, account); err != nil {
			return err
		}
		if err := b.guardLedgerChange(before, account); err != nil {
			return err
		}
		if checkCurrency {
			if err := b.repo.CheckCurrencyChange(before, account.Currency); err != nil {
				return err
			}
		}
		return b.repo.Update(account)
	})
}

// guardLedgerChange compares the stored type's ledger with the requested one
// and refuses when the departing ledger is not empty.
func (s *Service) guardLedgerChange(before, account *Account) error {
	fromInv := before.Type.IsInvestmentType()
	if fromInv == account.Type.IsInvestmentType() {
		return nil
	}
	rows, err := s.repo.CountLedgerRows(account.ID, fromInv)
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
func (s *Service) Delete(id types.ID) error {
	if s.tx != nil {
		return errBoundDelete
	}
	if err := s.db.WithTx(func(tx db.Queryer) error {
		return s.repo.WithTx(tx).DeleteCompletedSessions(id)
	}); err != nil {
		return err
	}
	return s.db.WithTx(func(tx db.Queryer) error {
		return s.repo.WithTx(tx).Delete(id)
	})
}

// DeleteBlocker returns the HasDependentsError that Delete would return, or
// nil when the account can be deleted. It writes nothing, so a preview can
// warn before the user confirms.
func (s *Service) DeleteBlocker(id types.ID) error {
	blocker, err := s.repo.DeleteBlocker(id)
	if err != nil {
		return err
	}
	if blocker != nil {
		return blocker
	}
	return nil
}

// List returns all accounts, optionally filtered to active accounts only.
func (s *Service) List(activeOnly bool) ([]*Account, error) {
	return s.repo.List(activeOnly)
}

// BalanceAsOf returns the account's signed balance as of the given date
// (opening balance + non-void transactions dated on or before asOf, parent
// amounts only). Liabilities are negative. It is the single-account form of the
// net-worth as-of formula; the loan wizard's Edit-as-loan flow uses it to read
// the loan's live balance when it rebuilds the month-one snapshot.
func (s *Service) BalanceAsOf(id types.ID, asOf types.Date) (types.Money, error) {
	return s.repo.BalanceAsOf(id, asOf)
}

// GetBalance calculates and returns the balance information for an account.
// An ID with no account gives a *dberrors.NotFoundError, as GetByID does.
func (s *Service) GetBalance(id types.ID) (*Balance, error) {
	// Use the account_balances view to get calculated balances
	query := `
		SELECT current_balance, cleared_balance
		FROM account_balances
		WHERE CAST(id AS VARCHAR) = ?
	`

	var currentBalance, clearedBalance types.Money
	err := s.q().QueryRow(query, id.String()).Scan(&currentBalance, &clearedBalance)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "account", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get account balance: %w", err)
	}

	return &Balance{
		AccountID:      id,
		CurrentBalance: currentBalance,
		ClearedBalance: clearedBalance,
	}, nil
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
func (s *Service) Close(id types.ID, closedDate types.Date) error {
	return s.runInTx(func(b *Service) error {
		account, err := b.repo.GetByID(id)
		if err != nil {
			return err
		}

		if !account.Active {
			return &AlreadyClosedError{ID: id.String()}
		}

		if err := b.requireEmpty(account); err != nil {
			return err
		}

		if err := b.validateCloseDate(account, closedDate); err != nil {
			return err
		}

		account.Close(closedDate)
		return b.repo.Update(account)
	})
}

// requireEmpty returns a HasBalanceError unless the account holds nothing.
// A closed account is frozen, so closing one that still holds cash or shares
// strands them until it is reopened.
func (s *Service) requireEmpty(account *Account) error {
	if !account.Type.IsInvestmentType() {
		balance, err := s.GetBalance(account.ID)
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
	registerRows, err := s.registerRowsTotal(account.ID)
	if err != nil {
		return err
	}
	if !registerRows.IsZero() {
		return &HasBalanceError{ID: account.ID.String(), Balance: registerRows, RegisterRows: true}
	}

	if s.invLedger == nil {
		return fmt.Errorf("cannot close investment account %s: %w", account.ID, ErrNoInvestmentLedger)
	}
	cash, held, err := s.invLedger.LedgerState(s.tx, account.ID)
	if err != nil {
		return fmt.Errorf("failed to read investment ledger for close: %w", err)
	}
	if !cash.IsZero() || held {
		return &HasBalanceError{ID: account.ID.String(), Balance: cash, HoldsShares: held, InvestmentCash: true}
	}
	return nil
}

// registerRowsTotal sums the account's non-void register rows, the same rows
// account_balances adds, without the opening balance.
func (s *Service) registerRowsTotal(id types.ID) (types.Money, error) {
	var total types.Money
	err := s.q().QueryRow(
		`SELECT COALESCE(SUM(amount), 0) FROM transactions
		 WHERE CAST(account_id AS VARCHAR) = ? AND status != 'void'`,
		id.String(),
	).Scan(&total)
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to total register rows: %w", err)
	}
	return total, nil
}

// validateCloseDate enforces max(opening_date, latest_txn_date) <= closedDate <= today.
func (s *Service) validateCloseDate(account *Account, closedDate types.Date) error {
	today := types.Today()
	earliest := account.OpeningDate

	latest, err := s.latestTransactionDate(account.ID)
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

// latestTransactionDate returns the most recent transaction date for an
// account on either ledger, or an invalid NullableDate when it has none. An
// account keeps rows on one ledger at a time, but reading both means a close
// can never be dated before the account's last row.
func (s *Service) latestTransactionDate(id types.ID) (types.NullableDate, error) {
	var d types.NullableDate
	err := s.q().QueryRow(
		`SELECT MAX(date) FROM (
			SELECT date FROM transactions WHERE CAST(account_id AS VARCHAR) = ?
			UNION ALL
			SELECT date FROM investment_transactions WHERE CAST(account_id AS VARCHAR) = ?
		)`,
		id.String(), id.String(),
	).Scan(&d)
	if err != nil {
		return types.NullableDate{}, fmt.Errorf("failed to get latest transaction date: %w", err)
	}
	return d, nil
}

// Reopen reopens a closed account, clearing its close date. It reads and
// writes the account in one transaction.
func (s *Service) Reopen(id types.ID) error {
	return s.runInTx(func(b *Service) error {
		account, err := b.repo.GetByID(id)
		if err != nil {
			return err
		}

		if account.Active {
			return &NotClosedError{ID: id.String()}
		}

		account.Reopen()
		return b.repo.Update(account)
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
func (s *Service) RestoreClosed(id types.ID, closedDate types.NullableDate) error {
	return s.runInTx(func(b *Service) error {
		account, err := b.repo.GetByID(id)
		if err != nil {
			return err
		}
		account.Active = false
		account.ClosedDate = closedDate
		return b.repo.Update(account)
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
