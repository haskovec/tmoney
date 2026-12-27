package account

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbutil"
	"github.com/haskovec/tmoney/internal/types"
)

// Repository provides database operations for accounts.
type Repository struct {
	db   *db.DB
	tx   db.Queryer   // nil outside a transaction
	once *accountList // nil but in a ReadOnce copy
}

// NewRepository creates a new Repository.
func NewRepository(database *db.DB) *Repository {
	return &Repository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *Repository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *Repository) WithTx(tx db.Queryer) *Repository {
	c := *r
	c.tx = tx
	c.once = nil
	return &c
}

// Create inserts a new account into the database.
func (r *Repository) Create(ctx context.Context, account *Account) error {
	// Check for duplicate name
	var exists bool
	err := r.q().QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM accounts WHERE name = ?)`, account.Name).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to check account name uniqueness: %w", err)
	}
	if exists {
		return &dberrors.DuplicateError{Entity: "account", Field: "name", Value: account.Name}
	}

	query := `
		INSERT INTO accounts (
			id, name, type, currency, institution, account_number,
			opening_balance, opening_date, credit_limit, interest_rate,
			notes, active, closed_date, track_lots, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err = r.q().ExecContext(ctx, query,
		account.ID,
		account.Name,
		account.Type,
		account.Currency,
		dbutil.NullString(account.Institution),
		dbutil.NullString(account.AccountNumber),
		account.OpeningBalance,
		account.OpeningDate,
		dbutil.NullMoney(account.CreditLimit),
		dbutil.NullMoney(account.InterestRate),
		dbutil.NullString(account.Notes),
		account.Active,
		dbutil.NullDate(account.ClosedDate),
		account.TrackLots,
		account.CreatedAt,
		account.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create account: %w", err)
	}

	return nil
}

// GetByID retrieves an account by its ID.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Account, error) {
	if r.once != nil {
		return r.find(ctx, id.String(), func(l *accountList) *Account { return l.byID[id] })
	}
	query := `
		SELECT id, name, type, currency, institution, account_number,
			opening_balance, opening_date, credit_limit, interest_rate,
			notes, active, closed_date, track_lots, created_at, updated_at
		FROM accounts
		WHERE id = CAST(? AS UUID)
	`

	account := &Account{}
	err := r.q().QueryRowContext(ctx, query, id.String()).Scan(
		&account.ID,
		&account.Name,
		&account.Type,
		&account.Currency,
		&account.Institution,
		&account.AccountNumber,
		&account.OpeningBalance,
		&account.OpeningDate,
		&account.CreditLimit,
		&account.InterestRate,
		&account.Notes,
		&account.Active,
		&account.ClosedDate,
		&account.TrackLots,
		&account.CreatedAt,
		&account.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "account", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get account: %w", err)
	}

	return account, nil
}

// GetByName retrieves an account by its name.
func (r *Repository) GetByName(ctx context.Context, name string) (*Account, error) {
	if r.once != nil {
		return r.find(ctx, name, func(l *accountList) *Account { return l.byName[name] })
	}
	query := `
		SELECT id, name, type, currency, institution, account_number,
			opening_balance, opening_date, credit_limit, interest_rate,
			notes, active, closed_date, track_lots, created_at, updated_at
		FROM accounts
		WHERE name = ?
	`

	account := &Account{}
	err := r.q().QueryRowContext(ctx, query, name).Scan(
		&account.ID,
		&account.Name,
		&account.Type,
		&account.Currency,
		&account.Institution,
		&account.AccountNumber,
		&account.OpeningBalance,
		&account.OpeningDate,
		&account.CreditLimit,
		&account.InterestRate,
		&account.Notes,
		&account.Active,
		&account.ClosedDate,
		&account.TrackLots,
		&account.CreatedAt,
		&account.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "account", ID: name}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get account by name: %w", err)
	}

	return account, nil
}

// GetBalance returns the current and the cleared balance of an account, from
// the account_balances view.
func (r *Repository) GetBalance(ctx context.Context, id types.ID) (*Balance, error) {
	b := &Balance{AccountID: id}
	err := r.q().QueryRowContext(ctx, `
		SELECT current_balance, cleared_balance
		FROM account_balances
		WHERE id = CAST(? AS UUID)
	`, id.String()).Scan(&b.CurrentBalance, &b.ClearedBalance)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "account", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get account balance: %w", err)
	}
	return b, nil
}

// RegisterRowsTotal sums the account's non-void register rows, the same rows
// account_balances adds, without the opening balance.
func (r *Repository) RegisterRowsTotal(ctx context.Context, id types.ID) (types.Money, error) {
	var total types.Money
	err := r.q().QueryRowContext(ctx,
		`SELECT COALESCE(SUM(amount), 0) FROM transactions
		 WHERE account_id = CAST(? AS UUID) AND status != 'void'`,
		id.String(),
	).Scan(&total)
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to total register rows: %w", err)
	}
	return total, nil
}

// LatestTransactionDate returns the most recent transaction date for an
// account on either ledger, or an invalid NullableDate when it has none. An
// account keeps rows on one ledger at a time, but reading both means a close
// can never be dated before the account's last row.
func (r *Repository) LatestTransactionDate(ctx context.Context, id types.ID) (types.NullableDate, error) {
	var d types.NullableDate
	err := r.q().QueryRowContext(ctx,
		`SELECT MAX(date) FROM (
			SELECT date FROM transactions WHERE account_id = CAST(? AS UUID)
			UNION ALL
			SELECT date FROM investment_transactions WHERE account_id = CAST(? AS UUID)
		)`,
		id.String(), id.String(),
	).Scan(&d)
	if err != nil {
		return types.NullableDate{}, fmt.Errorf("failed to get latest transaction date: %w", err)
	}
	return d, nil
}

// BalanceAsOf returns the account's signed balance as of the given date:
// opening_balance + Σ of the non-void transaction amounts dated on or before
// asOf. It is the single-account form of the net-worth report's as-of query
// (report_service.go netWorthAsOf); liability accounts (loan, credit card)
// return a negative balance when money is owed, matching the standardized
// sign convention. Only parent transaction amounts are summed — a
// transaction's split lines always net to its parent amount, so the parent
// already carries the full account impact (the split table is never summed
// into an account balance). Void rows keep their date/amount but contribute
// nothing. The loan recompute engine uses this to read a loan's outstanding
// balance as of the occurrence date being posted.
func (r *Repository) BalanceAsOf(ctx context.Context, id types.ID, asOf types.Date) (types.Money, error) {
	query := `
		SELECT a.opening_balance + COALESCE(
			(SELECT SUM(t.amount)
			 FROM transactions t
			 WHERE t.account_id = a.id
			   AND t.date <= ?
			   AND t.status != 'void'), 0)
		FROM accounts a
		WHERE a.id = CAST(? AS UUID)
	`
	var balance types.Money
	err := r.q().QueryRowContext(ctx, query, asOf.Time(), id.String()).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return types.ZeroMoney, &dberrors.NotFoundError{Entity: "account", ID: id.String()}
	}
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to compute account balance as of date: %w", err)
	}
	return balance, nil
}

// Balance returns the account's full signed balance across all dates:
// opening_balance + Σ of every non-void transaction amount. It mirrors
// BalanceAsOf without the date bound and backs the loan payoff check (has the
// outstanding balance reached zero after a payment?), which must count a
// just-posted principal counterpart even when it is future-dated.
func (r *Repository) Balance(ctx context.Context, id types.ID) (types.Money, error) {
	query := `
		SELECT a.opening_balance + COALESCE(
			(SELECT SUM(t.amount)
			 FROM transactions t
			 WHERE t.account_id = a.id
			   AND t.status != 'void'), 0)
		FROM accounts a
		WHERE a.id = CAST(? AS UUID)
	`
	var balance types.Money
	err := r.q().QueryRowContext(ctx, query, id.String()).Scan(&balance)
	if errors.Is(err, sql.ErrNoRows) {
		return types.ZeroMoney, &dberrors.NotFoundError{Entity: "account", ID: id.String()}
	}
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to compute account balance: %w", err)
	}
	return balance, nil
}

// List retrieves all accounts, optionally filtered by active status.
func (r *Repository) List(ctx context.Context, activeOnly bool) ([]*Account, error) {
	query := `
		SELECT id, name, type, currency, institution, account_number,
			opening_balance, opening_date, credit_limit, interest_rate,
			notes, active, closed_date, track_lots, created_at, updated_at
		FROM accounts
	`
	if activeOnly {
		query += " WHERE active = TRUE"
	}
	query += " ORDER BY name"

	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list accounts: %w", err)
	}
	defer rows.Close()

	var accounts []*Account
	for rows.Next() {
		account := &Account{}
		err := rows.Scan(
			&account.ID,
			&account.Name,
			&account.Type,
			&account.Currency,
			&account.Institution,
			&account.AccountNumber,
			&account.OpeningBalance,
			&account.OpeningDate,
			&account.CreditLimit,
			&account.InterestRate,
			&account.Notes,
			&account.Active,
			&account.ClosedDate,
			&account.TrackLots,
			&account.CreatedAt,
			&account.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan account: %w", err)
		}
		accounts = append(accounts, account)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating accounts: %w", err)
	}

	return accounts, nil
}

// Update updates an existing account in the database.
func (r *Repository) Update(ctx context.Context, account *Account) error {
	account.Touch()

	var exists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM accounts WHERE name = ? AND id != CAST(? AS UUID))`,
		account.Name, account.ID.String(),
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to check account name uniqueness: %w", err)
	}
	if exists {
		return &dberrors.DuplicateError{Entity: "account", Field: "name", Value: account.Name}
	}

	result, err := r.q().ExecContext(ctx, `
		UPDATE accounts SET
			name = ?, type = ?, currency = ?, institution = ?, account_number = ?,
			opening_balance = ?, opening_date = ?, credit_limit = ?, interest_rate = ?,
			notes = ?, active = ?, closed_date = ?, track_lots = ?, updated_at = ?
		WHERE id = CAST(? AS UUID)
	`,
		account.Name,
		account.Type.String(),
		account.Currency,
		dbutil.NullString(account.Institution),
		dbutil.NullString(account.AccountNumber),
		account.OpeningBalance.String(),
		account.OpeningDate.Time(),
		dbutil.NullMoney(account.CreditLimit),
		dbutil.NullMoney(account.InterestRate),
		dbutil.NullString(account.Notes),
		account.Active,
		dbutil.NullDate(account.ClosedDate),
		account.TrackLots,
		account.UpdatedAt.Time(),
		account.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update account: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "account", ID: account.ID.String()}
	}

	return nil
}

// Delete removes an account from the database.
//
// It refuses with a HasDependentsError while any row still holds a foreign key
// to the account (see DeleteBlocker), so the caller gets an error it can act on
// instead of a driver error from inside the delete. Completed reconciliation
// sessions must already be gone: DeleteCompletedSessions removes them, in a
// transaction of its own (Service.Delete explains why).
func (r *Repository) Delete(ctx context.Context, id types.ID) error {
	blocker, err := r.DeleteBlocker(ctx, id)
	if err != nil {
		return err
	}
	if blocker != nil {
		return blocker
	}

	result, err := r.q().ExecContext(ctx, `DELETE FROM accounts WHERE id = CAST(? AS UUID)`, id.String())
	if err != nil {
		return fmt.Errorf("failed to delete account: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "account", ID: id.String()}
	}

	return nil
}

// DeleteCompletedSessions removes the account's completed reconciliation
// sessions, the first step of deleting the account. It refuses first, and
// writes nothing, when DeleteBlocker names a reason the account cannot go:
// sessions of an account that stays would lose their history for nothing.
func (r *Repository) DeleteCompletedSessions(ctx context.Context, id types.ID) error {
	blocker, err := r.DeleteBlocker(ctx, id)
	if err != nil {
		return err
	}
	if blocker != nil {
		return blocker
	}
	if _, err := r.q().ExecContext(ctx,
		`DELETE FROM reconciliation_sessions
		 WHERE account_id = CAST(? AS UUID) AND status = 'completed'`, id.String(),
	); err != nil {
		return fmt.Errorf("failed to delete completed reconciliation sessions: %w", err)
	}
	return nil
}

// CountCompletedSessions counts the account's completed reconciliation
// sessions, the rows that DeleteCompletedSessions deletes.
func (r *Repository) CountCompletedSessions(ctx context.Context, id types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM reconciliation_sessions
		 WHERE account_id = CAST(? AS UUID) AND status = 'completed'`, id.String(),
	).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count completed reconciliation sessions: %w", err)
	}
	return count, nil
}

// DeleteBlocker returns the first reason the account cannot be deleted, or nil
// when it can. It checks, in order, every row that holds a foreign key to the
// account, on both ledgers whatever the account's type:
//
//   - "transactions": its own register rows;
//   - "investment transactions": its own investment rows (lots and positions
//     are not counted here, so one buy reads as one transaction);
//   - "investment holdings": lots or positions left with no rows;
//   - "transfer references": rows in other accounts that name it as their
//     transfer partner, such as the surviving leg of a half-deleted transfer,
//     and split transfer lines in other accounts that name it, such as a line
//     whose counterpart is gone. transaction_splits keeps no foreign key on
//     transfer_account_id (migration 026), so this check is all that stops a
//     line from naming an account that does not exist;
//   - "scheduled transactions": schedules that reference it in any role
//     (mirrors scheduled.Service.ListReferencing), which would be orphaned;
//   - "active reconciliation": an in-progress reconciliation session.
func (r *Repository) DeleteBlocker(ctx context.Context, id types.ID) (*dberrors.HasDependentsError, error) {
	sid := id.String()
	checks := []struct {
		dependents string
		query      string
		args       []any
	}{
		{"transactions",
			`SELECT COUNT(*) FROM transactions WHERE account_id = CAST(? AS UUID)`,
			[]any{sid}},
		{"investment transactions",
			`SELECT COUNT(*) FROM investment_transactions WHERE account_id = CAST(? AS UUID)`,
			[]any{sid}},
		{"investment holdings",
			`SELECT (SELECT COUNT(*) FROM investment_lots WHERE account_id = CAST(? AS UUID))
			      + (SELECT COUNT(*) FROM investment_positions WHERE account_id = CAST(? AS UUID))`,
			[]any{sid, sid}},
		{"transfer references",
			`SELECT (SELECT COUNT(*) FROM transactions
			         WHERE transfer_account_id = CAST(? AS UUID) AND account_id <> CAST(? AS UUID))
			      + (SELECT COUNT(*) FROM investment_transactions
			         WHERE transfer_account_id = CAST(? AS UUID) AND account_id <> CAST(? AS UUID))
			      + (SELECT COUNT(*) FROM transaction_splits s
			         WHERE s.transfer_account_id = CAST(? AS UUID)
			           AND NOT EXISTS (
			               SELECT 1 FROM transactions t
			               WHERE t.id = s.transaction_id AND t.account_id = CAST(? AS UUID)
			           ))`,
			[]any{sid, sid, sid, sid, sid, sid}},
		{"scheduled transactions",
			`SELECT COUNT(*) FROM scheduled_transactions st
			 WHERE st.account_id = CAST(? AS UUID)
			    OR st.transfer_account_id = CAST(? AS UUID)
			    OR EXISTS (
					SELECT 1 FROM scheduled_split_items si
					WHERE si.scheduled_transaction_id = st.id
					  AND si.transfer_account_id = CAST(? AS UUID)
			    )`,
			[]any{sid, sid, sid}},
		{"active reconciliation",
			`SELECT COUNT(*) FROM reconciliation_sessions
			 WHERE account_id = CAST(? AS UUID) AND status = 'in_progress'`,
			[]any{sid}},
	}
	for _, c := range checks {
		var count int
		if err := r.q().QueryRowContext(ctx, c.query, c.args...).Scan(&count); err != nil {
			return nil, fmt.Errorf("failed to check %s: %w", c.dependents, err)
		}
		if count > 0 {
			return &dberrors.HasDependentsError{
				Entity:     "account",
				ID:         sid,
				Dependents: c.dependents,
				Count:      count,
			}, nil
		}
	}
	return nil, nil
}

// CheckCurrencyChange refuses a change of before's currency to currency that
// would leave a transfer between two currencies, with a *CurrencyChangeError.
// It returns nil when the currency does not change (case is ignored, as in
// SameCurrency).
//
// A transfer partner is an account that a row or a schedule joins to before,
// in either direction, on either ledger:
//
//   - a leg of a whole transfer, live or void (a void one can be restored);
//   - a split's transfer line and the counterpart it made;
//   - a scheduled transfer and a scheduled split's transfer line.
//
// Each such partner must keep the new currency, or the transfer moves one
// amount between two currencies. The error names the first partner by name.
func (r *Repository) CheckCurrencyChange(ctx context.Context, before *Account, currency string) error {
	if strings.EqualFold(before.Currency, currency) {
		return nil
	}
	query := `
		WITH me AS (SELECT CAST(? AS UUID) AS id),
		partners AS (
			SELECT t.transfer_account_id AS id FROM transactions t, me WHERE t.account_id = me.id
			UNION SELECT t.account_id FROM transactions t, me WHERE t.transfer_account_id = me.id
			UNION SELECT i.transfer_account_id FROM investment_transactions i, me WHERE i.account_id = me.id
			UNION SELECT i.account_id FROM investment_transactions i, me WHERE i.transfer_account_id = me.id
			UNION SELECT s.transfer_account_id
			      FROM transaction_splits s JOIN transactions t ON t.id = s.transaction_id, me
			      WHERE t.account_id = me.id
			UNION SELECT t.account_id
			      FROM transaction_splits s JOIN transactions t ON t.id = s.transaction_id, me
			      WHERE s.transfer_account_id = me.id
			UNION SELECT st.transfer_account_id FROM scheduled_transactions st, me WHERE st.account_id = me.id
			UNION SELECT st.account_id FROM scheduled_transactions st, me WHERE st.transfer_account_id = me.id
			UNION SELECT si.transfer_account_id
			      FROM scheduled_split_items si JOIN scheduled_transactions st ON st.id = si.scheduled_transaction_id, me
			      WHERE st.account_id = me.id
			UNION SELECT st.account_id
			      FROM scheduled_split_items si JOIN scheduled_transactions st ON st.id = si.scheduled_transaction_id, me
			      WHERE si.transfer_account_id = me.id
		)
		SELECT a.name, a.currency
		FROM accounts a JOIN partners p ON a.id = p.id, me
		WHERE a.id <> me.id AND UPPER(a.currency) <> UPPER(?)
		ORDER BY a.name
		LIMIT 1`
	var name, partnerCurrency string
	err := r.q().QueryRowContext(ctx, query, before.ID.String(), currency).Scan(&name, &partnerCurrency)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("failed to check the transfer partners of account %s: %w", before.ID.String(), err)
	}
	return &CurrencyChangeError{
		Account: before.Name, From: before.Currency, To: currency,
		Partner: name, PartnerCurrency: partnerCurrency,
	}
}

// CountLedgerRows returns how many rows the account owns in one ledger. With
// investment true it counts investment_transactions plus the account's
// investment_positions and investment_lots, because holdings left behind
// would vanish from portfolio_holdings once the type left the investment
// ledger. Otherwise it counts transactions, scheduled_transactions and an
// in-progress reconciliation session. A schedule posts into the regular
// ledger and would strand its next post if the account left it. An
// investment account cannot open the reconcile view (StartReconciliation
// refuses it), so a session in progress could then never be finished or
// cancelled, and it would block the account's delete (DeleteBlocker).
// Completed sessions are not counted: they are history that blocks nothing,
// and no user verb removes one, so counting them would hold the account in
// its type for good.
func (r *Repository) CountLedgerRows(ctx context.Context, accountID types.ID, investment bool) (int, error) {
	id := accountID.String()
	query := `
		SELECT (SELECT COUNT(*) FROM transactions WHERE account_id = CAST(? AS UUID))
		     + (SELECT COUNT(*) FROM scheduled_transactions WHERE account_id = CAST(? AS UUID))
		     + (SELECT COUNT(*) FROM reconciliation_sessions
		        WHERE account_id = CAST(? AS UUID) AND status = 'in_progress')`
	args := []any{id, id, id}
	if investment {
		query = `
			SELECT (SELECT COUNT(*) FROM investment_transactions WHERE account_id = CAST(? AS UUID))
			     + (SELECT COUNT(*) FROM investment_positions WHERE account_id = CAST(? AS UUID))
			     + (SELECT COUNT(*) FROM investment_lots WHERE account_id = CAST(? AS UUID))`
		args = []any{id, id, id}
	}
	var n int
	if err := r.q().QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
		return 0, fmt.Errorf("failed to count ledger rows: %w", err)
	}
	return n, nil
}
