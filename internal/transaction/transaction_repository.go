package transaction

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

// Repository provides database operations for transactions.
type Repository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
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
	return &c
}

// Create inserts a new transaction into the database.
func (r *Repository) Create(ctx context.Context, transaction *Transaction) error {
	// Verify account exists
	var accountExists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
		transaction.AccountID.String(),
	).Scan(&accountExists)
	if err != nil {
		return fmt.Errorf("failed to check account exists: %w", err)
	}
	if !accountExists {
		return &dberrors.NotFoundError{Entity: "account", ID: transaction.AccountID.String()}
	}

	// Verify payee exists if specified
	if transaction.PayeeID.Valid {
		var payeeExists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM payees WHERE id = CAST(? AS UUID))`,
			transaction.PayeeID.ID.String(),
		).Scan(&payeeExists)
		if err != nil {
			return fmt.Errorf("failed to check payee exists: %w", err)
		}
		if !payeeExists {
			return &dberrors.NotFoundError{Entity: "payee", ID: transaction.PayeeID.ID.String()}
		}
	}

	// Verify category exists if specified
	if transaction.CategoryID.Valid {
		var categoryExists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE id = CAST(? AS UUID))`,
			transaction.CategoryID.ID.String(),
		).Scan(&categoryExists)
		if err != nil {
			return fmt.Errorf("failed to check category exists: %w", err)
		}
		if !categoryExists {
			return &dberrors.NotFoundError{Entity: "category", ID: transaction.CategoryID.ID.String()}
		}
	}

	// Verify transfer account exists if specified
	if transaction.TransferAccountID.Valid {
		var transferAccountExists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
			transaction.TransferAccountID.ID.String(),
		).Scan(&transferAccountExists)
		if err != nil {
			return fmt.Errorf("failed to check transfer account exists: %w", err)
		}
		if !transferAccountExists {
			return &dberrors.NotFoundError{Entity: "account", ID: transaction.TransferAccountID.ID.String()}
		}
	}

	query := `
		INSERT INTO transactions (
			id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err = r.q().ExecContext(ctx, query,
		transaction.ID,
		transaction.AccountID,
		transaction.Date,
		transaction.Amount,
		dbutil.NullID(transaction.PayeeID),
		dbutil.NullID(transaction.CategoryID),
		dbutil.NullString(transaction.Memo),
		dbutil.NullString(transaction.CheckNumber),
		transaction.Status,
		dbutil.NullID(transaction.TransferID),
		dbutil.NullID(transaction.TransferAccountID),
		dbutil.NullString(transaction.BankReferenceID),
		transaction.CreatedAt,
		transaction.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create transaction: %w", err)
	}

	return nil
}

// GetByID retrieves a transaction by its ID.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Transaction, error) {
	query := `
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		FROM transactions
		WHERE id = CAST(? AS UUID)
	`

	transaction := &Transaction{}
	err := r.q().QueryRowContext(ctx, query, id.String()).Scan(
		&transaction.ID,
		&transaction.AccountID,
		&transaction.Date,
		&transaction.Amount,
		&transaction.PayeeID,
		&transaction.CategoryID,
		&transaction.Memo,
		&transaction.CheckNumber,
		&transaction.Status,
		&transaction.TransferID,
		&transaction.TransferAccountID,
		&transaction.BankReferenceID,
		&transaction.CreatedAt,
		&transaction.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "transaction", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get transaction: %w", err)
	}

	return transaction, nil
}

// List retrieves all transactions ordered by date descending.
func (r *Repository) List(ctx context.Context) ([]*Transaction, error) {
	query := `
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		FROM transactions
		ORDER BY date DESC, created_at DESC
	`

	return r.queryTransactions(ctx, query)
}

// ListByAccount retrieves all transactions for a specific account.
func (r *Repository) ListByAccount(ctx context.Context, accountID types.ID) ([]*Transaction, error) {
	query := `
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		FROM transactions
		WHERE account_id = CAST(? AS UUID)
		ORDER BY date DESC, created_at DESC
	`

	return r.queryTransactionsWithArgs(ctx, query, accountID.String())
}

// ListByIDs retrieves the transactions with the given IDs, in one query. An ID
// that names no row gives no row, and an ID given twice gives its row once;
// the order of the result is not defined. Reconcile reads the rows that the
// user checked with it, on each check mark.
func (r *Repository) ListByIDs(ctx context.Context, ids []types.ID) ([]*Transaction, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "CAST(? AS UUID)"
		args[i] = id.String()
	}
	query := fmt.Sprintf(`
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		FROM transactions
		WHERE id IN (%s)
	`, strings.Join(placeholders, ", "))

	return r.queryTransactionsWithArgs(ctx, query, args...)
}

// ListByTransferID retrieves all transactions sharing a transfer_id.
// Used to find both sides of a transfer pair.
func (r *Repository) ListByTransferID(ctx context.Context, transferID types.ID) ([]*Transaction, error) {
	query := `
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		FROM transactions
		WHERE transfer_id = CAST(? AS UUID)
		ORDER BY created_at ASC
	`

	return r.queryTransactionsWithArgs(ctx, query, transferID.String())
}

// ListByAccountAndDateRange retrieves transactions for an account within a date range.
func (r *Repository) ListByAccountAndDateRange(ctx context.Context, accountID types.ID, startDate, endDate types.Date) ([]*Transaction, error) {
	query := `
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			bank_reference_id, created_at, updated_at
		FROM transactions
		WHERE account_id = CAST(? AS UUID) AND date >= ? AND date <= ?
		ORDER BY date DESC, created_at DESC
	`

	return r.queryTransactionsWithArgs(ctx, query, accountID.String(), startDate.Time(), endDate.Time())
}

// Update updates an existing transaction in the database.
// Uses an in-place UPDATE (not DELETE+INSERT) so it is safe for transactions
// that have child transaction_splits rows; see migration 026.
func (r *Repository) Update(ctx context.Context, transaction *Transaction) error {
	transaction.Touch()

	// Check if transaction exists
	var count int
	err := r.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM transactions WHERE id = CAST(? AS UUID)`,
		transaction.ID.String(),
	).Scan(&count)
	if err != nil {
		return fmt.Errorf("failed to check transaction exists: %w", err)
	}
	if count == 0 {
		return &dberrors.NotFoundError{Entity: "transaction", ID: transaction.ID.String()}
	}

	// Verify account exists
	var accountExists bool
	err = r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
		transaction.AccountID.String(),
	).Scan(&accountExists)
	if err != nil {
		return fmt.Errorf("failed to check account exists: %w", err)
	}
	if !accountExists {
		return &dberrors.NotFoundError{Entity: "account", ID: transaction.AccountID.String()}
	}

	// Verify payee exists if specified
	if transaction.PayeeID.Valid {
		var payeeExists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM payees WHERE id = CAST(? AS UUID))`,
			transaction.PayeeID.ID.String(),
		).Scan(&payeeExists)
		if err != nil {
			return fmt.Errorf("failed to check payee exists: %w", err)
		}
		if !payeeExists {
			return &dberrors.NotFoundError{Entity: "payee", ID: transaction.PayeeID.ID.String()}
		}
	}

	// Verify category exists if specified
	if transaction.CategoryID.Valid {
		var categoryExists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE id = CAST(? AS UUID))`,
			transaction.CategoryID.ID.String(),
		).Scan(&categoryExists)
		if err != nil {
			return fmt.Errorf("failed to check category exists: %w", err)
		}
		if !categoryExists {
			return &dberrors.NotFoundError{Entity: "category", ID: transaction.CategoryID.ID.String()}
		}
	}

	// Verify transfer account exists if specified
	if transaction.TransferAccountID.Valid {
		var transferAccountExists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
			transaction.TransferAccountID.ID.String(),
		).Scan(&transferAccountExists)
		if err != nil {
			return fmt.Errorf("failed to check transfer account exists: %w", err)
		}
		if !transferAccountExists {
			return &dberrors.NotFoundError{Entity: "account", ID: transaction.TransferAccountID.ID.String()}
		}
	}

	// Persist with an in-place UPDATE rather than DELETE+INSERT. DuckDB
	// rewrites an UPDATE that touches an indexed/FK-backed column as an
	// internal delete+insert; combined with the explicit DELETE the old code
	// used, that tripped the inbound transaction_splits.transaction_id FK on
	// any transaction with splits (a multi-category transaction, e.g. a split
	// paycheck deposit) — breaking reconcile-finish, the cleared-status toggle,
	// and split-transaction header edits. Migration 026 drops that inbound FK
	// (app-level code maintains split integrity), so the row can be rewritten
	// safely; the in-place UPDATE also avoids needlessly rewriting created_at.
	result, err := r.q().ExecContext(ctx, `
		UPDATE transactions SET
			account_id = CAST(? AS UUID), date = ?, amount = ?, payee_id = ?,
			category_id = ?, memo = ?, check_number = ?, status = ?,
			transfer_id = ?, transfer_account_id = ?, bank_reference_id = ?,
			updated_at = ?
		WHERE id = CAST(? AS UUID)
	`,
		transaction.AccountID.String(),
		transaction.Date.Time(),
		transaction.Amount.String(),
		dbutil.NullID(transaction.PayeeID),
		dbutil.NullID(transaction.CategoryID),
		dbutil.NullString(transaction.Memo),
		dbutil.NullString(transaction.CheckNumber),
		transaction.Status.String(),
		dbutil.NullID(transaction.TransferID),
		dbutil.NullID(transaction.TransferAccountID),
		dbutil.NullString(transaction.BankReferenceID),
		transaction.UpdatedAt.Time(),
		transaction.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update transaction: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "transaction", ID: transaction.ID.String()}
	}

	return nil
}

// UpdateStatus updates only the status (and updated_at) of a transaction, in
// place. It is the safe path for status-only changes — reconcile, clear,
// unclear, un-reconcile — and does NOT rewrite the rest of the row.
//
// DuckDB rewrites an UPDATE as an internal DELETE+INSERT whenever the SET clause
// touches an indexed or FK-backed column, and it can leave a secondary ART index
// desynced from the table on disk (a storage bug). When that happens the rewrite
// aborts with "Failed to delete all rows from index. Only deleted 0 out of 1
// rows" — the failure that broke reconcile-finish on a transfer whose
// transfer_id index entry could no longer be deleted. Migration 030 dropped the
// index on status, and updated_at is neither indexed nor an FK, so this narrow
// UPDATE touches no index at all: DuckDB performs a genuine in-place update, so
// it never rewrites the row and is immune to a desynced index on any other
// column. (The full-row Update stays for header/amount/transfer edits.)
func (r *Repository) UpdateStatus(ctx context.Context, id types.ID, status Status) error {
	result, err := r.q().ExecContext(ctx, `
		UPDATE transactions SET status = ?, updated_at = ?
		WHERE id = CAST(? AS UUID)
	`, status.String(), types.Now().Time(), id.String())
	if err != nil {
		return fmt.Errorf("failed to update transaction status: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "transaction", ID: id.String()}
	}
	return nil
}

// Delete removes a transaction from the database.
// This will fail if the transaction has any splits.
func (r *Repository) Delete(ctx context.Context, id types.ID) error {
	// Check for splits
	var splitCount int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transaction_splits WHERE transaction_id = CAST(? AS UUID)
	`, id.String()).Scan(&splitCount)
	if err != nil {
		return fmt.Errorf("failed to check splits: %w", err)
	}
	if splitCount > 0 {
		return &dberrors.HasDependentsError{
			Entity:     "transaction",
			ID:         id.String(),
			Dependents: "splits",
			Count:      splitCount,
		}
	}

	result, err := r.q().ExecContext(ctx,
		`DELETE FROM transactions WHERE id = CAST(? AS UUID)`,
		id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to delete transaction: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "transaction", ID: id.String()}
	}

	return nil
}

// CountByAccount returns the number of transactions for an account.
func (r *Repository) CountByAccount(ctx context.Context, accountID types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transactions WHERE account_id = CAST(? AS UUID)
	`, accountID.String()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count transactions: %w", err)
	}
	return count, nil
}

// CountByCategory returns the number of transactions for a category.
func (r *Repository) CountByCategory(ctx context.Context, categoryID types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transactions WHERE category_id = CAST(? AS UUID)
	`, categoryID.String()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count transactions: %w", err)
	}
	return count, nil
}

// CountByPayee returns the number of transactions for a payee.
func (r *Repository) CountByPayee(ctx context.Context, payeeID types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transactions WHERE payee_id = CAST(? AS UUID)
	`, payeeID.String()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count transactions: %w", err)
	}
	return count, nil
}

// queryTransactions executes a query and returns a slice of transactions.
func (r *Repository) queryTransactions(ctx context.Context, query string) ([]*Transaction, error) {
	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query transactions: %w", err)
	}
	defer rows.Close()

	return r.scanTransactions(rows)
}

// queryTransactionsWithArgs executes a query with arguments and returns a slice of transactions.
func (r *Repository) queryTransactionsWithArgs(ctx context.Context, query string, args ...any) ([]*Transaction, error) {
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query transactions: %w", err)
	}
	defer rows.Close()

	return r.scanTransactions(rows)
}

// scanTransactions scans rows into a slice of transactions.
func (r *Repository) scanTransactions(rows *sql.Rows) ([]*Transaction, error) {
	var transactions []*Transaction
	for rows.Next() {
		transaction := &Transaction{}
		err := rows.Scan(
			&transaction.ID,
			&transaction.AccountID,
			&transaction.Date,
			&transaction.Amount,
			&transaction.PayeeID,
			&transaction.CategoryID,
			&transaction.Memo,
			&transaction.CheckNumber,
			&transaction.Status,
			&transaction.TransferID,
			&transaction.TransferAccountID,
			&transaction.BankReferenceID,
			&transaction.CreatedAt,
			&transaction.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan transaction: %w", err)
		}
		transactions = append(transactions, transaction)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating transactions: %w", err)
	}

	return transactions, nil
}

// Search finds transactions matching the given criteria.
// Multiple criteria are combined with AND logic. A memo and a category may
// match on two different split lines of the transaction.
// Results are ordered by date descending.
func (r *Repository) Search(ctx context.Context, criteria SearchCriteria) ([]*Transaction, error) {
	// Each filter that reads another table is an EXISTS, not a join, so a
	// transaction with two matching split lines is still one row.
	var conditions []string
	var args []any

	if criteria.PayeeName != "" {
		conditions = append(conditions, `EXISTS (
			SELECT 1 FROM payees p
			WHERE p.id = t.payee_id AND contains(LOWER(p.name), LOWER(?)))`)
		args = append(args, criteria.PayeeName)
	}

	// The category of a split transaction is on its lines. The text is a part
	// of a category's own name, or the full path of a subcategory by the rule
	// of category.MatchPath (spaces around a ':' do not count), here in any
	// letter case.
	if criteria.CategoryName != "" {
		conditions = append(conditions, `EXISTS (
			SELECT 1 FROM categories c LEFT JOIN categories parent ON parent.id = c.parent_id
			WHERE (contains(LOWER(c.name), LOWER(?))
					OR regexp_replace(LOWER(parent.name || ':' || c.name), '\s*:\s*', ':', 'g')
						= regexp_replace(LOWER(TRIM(?)), '\s*:\s*', ':', 'g'))
				AND (c.id = t.category_id OR c.id IN (
					SELECT s.category_id FROM transaction_splits s WHERE s.transaction_id = t.id)))`)
		args = append(args, criteria.CategoryName, criteria.CategoryName)
	}

	if criteria.Memo != "" {
		conditions = append(conditions, `(contains(LOWER(t.memo), LOWER(?)) OR EXISTS (
			SELECT 1 FROM transaction_splits s
			WHERE s.transaction_id = t.id AND contains(LOWER(s.memo), LOWER(?))))`)
		args = append(args, criteria.Memo, criteria.Memo)
	}

	if criteria.StartDate != nil {
		conditions = append(conditions, "t.date >= ?")
		args = append(args, criteria.StartDate.Time())
	}
	if criteria.EndDate != nil {
		conditions = append(conditions, "t.date <= ?")
		args = append(args, criteria.EndDate.Time())
	}

	if criteria.AccountID != nil {
		conditions = append(conditions, "t.account_id = CAST(? AS UUID)")
		args = append(args, criteria.AccountID.String())
	}

	// A bare DECIMAL is DECIMAL(18, 3), which rounds the 4th place away. The
	// cast is wider than the column (19, 4), so that a limit with more places
	// than an amount is not rounded onto an amount next to it.
	if criteria.MinAmount != nil {
		conditions = append(conditions, "t.amount >= CAST(? AS DECIMAL(38, 10))")
		args = append(args, criteria.MinAmount.String())
	}
	if criteria.MaxAmount != nil {
		conditions = append(conditions, "t.amount <= CAST(? AS DECIMAL(38, 10))")
		args = append(args, criteria.MaxAmount.String())
	}

	var query strings.Builder
	query.WriteString(`
		SELECT t.id, t.account_id, t.date, t.amount, t.payee_id, t.category_id,
			t.memo, t.check_number, t.status, t.transfer_id, t.transfer_account_id,
			t.bank_reference_id, t.created_at, t.updated_at
		FROM transactions t`)
	if len(conditions) > 0 {
		query.WriteString(" WHERE " + strings.Join(conditions, " AND "))
	}
	query.WriteString(" ORDER BY t.date DESC, t.created_at DESC")

	return r.queryTransactionsWithArgs(ctx, query.String(), args...)
}
