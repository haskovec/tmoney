package transaction

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbutil"
	"github.com/haskovec/tmoney/internal/types"
)

// SplitRepository provides database operations for transaction splits.
type SplitRepository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
}

// NewSplitRepository creates a new SplitRepository.
func NewSplitRepository(database *db.DB) *SplitRepository {
	return &SplitRepository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *SplitRepository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *SplitRepository) WithTx(tx db.Queryer) *SplitRepository {
	c := *r
	c.tx = tx
	return &c
}

// splitColumns lists every column the repository reads/writes, in scan order.
const splitColumns = `id, transaction_id, category_id, transfer_account_id,
	transfer_id, amount, memo, paycheck_section, created_at`

// categoryArg returns the value to write for category_id: NULL for transfer-
// lines (CategoryID.IsNil()), otherwise the UUID string.
func categoryArg(split *Split) any {
	if split.CategoryID.IsNil() {
		return nil
	}
	return split.CategoryID
}

// verifyReferences confirms that the FK targets named on the split exist.
// Transfer-lines must point at an existing account and categorized lines at an
// existing category; a categorized transfer (both set — migration 029) is
// verified against both, no longer short-circuiting past the category check.
func (r *SplitRepository) verifyReferences(ctx context.Context, split *Split) error {
	if split.TransferAccountID.Valid {
		var exists bool
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
			split.TransferAccountID.ID.String(),
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check transfer account exists: %w", err)
		}
		if !exists {
			return &dberrors.NotFoundError{Entity: "account", ID: split.TransferAccountID.ID.String()}
		}
		// Fall through: a transfer-line may also carry a category, verified
		// below when present.
	}

	if split.CategoryID.IsNil() {
		return nil
	}

	var exists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM categories WHERE id = CAST(? AS UUID))`,
		split.CategoryID.String(),
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to check category exists: %w", err)
	}
	if !exists {
		return &dberrors.NotFoundError{Entity: "category", ID: split.CategoryID.String()}
	}
	return nil
}

// lineCategory returns the name of category id and whether it is a system
// category: what ValidateTransferCategory needs to judge it as the label of a
// transfer line. A missing category gives a *dberrors.NotFoundError.
func (r *SplitRepository) lineCategory(ctx context.Context, id types.ID) (*category.Category, error) {
	c := &category.Category{ID: id}
	err := r.q().QueryRowContext(ctx,
		`SELECT name, system_category FROM categories WHERE id = CAST(? AS UUID)`,
		id.String(),
	).Scan(&c.Name, &c.IsSystem)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "category", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to read the category of a transfer line: %w", err)
	}
	return c, nil
}

// Create inserts a new split into the database.
func (r *SplitRepository) Create(ctx context.Context, split *Split) error {
	// Verify transaction exists
	var txnExists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM transactions WHERE id = CAST(? AS UUID))`,
		split.TransactionID.String(),
	).Scan(&txnExists)
	if err != nil {
		return fmt.Errorf("failed to check transaction exists: %w", err)
	}
	if !txnExists {
		return &dberrors.NotFoundError{Entity: "transaction", ID: split.TransactionID.String()}
	}

	if err := r.verifyReferences(ctx, split); err != nil {
		return err
	}

	query := `
		INSERT INTO transaction_splits (
			id, transaction_id, category_id, transfer_account_id, transfer_id,
			amount, memo, paycheck_section, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err = r.q().ExecContext(ctx, query,
		split.ID,
		split.TransactionID,
		categoryArg(split),
		dbutil.NullID(split.TransferAccountID),
		dbutil.NullID(split.TransferID),
		split.Amount,
		dbutil.NullString(split.Memo),
		dbutil.NullString(split.PaycheckSection),
		split.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create split: %w", err)
	}

	return nil
}

// GetByTransferID retrieves the split-item linked to a paired counter-
// transaction's transfer_id, or nil if none exists. Multi-line transfer-
// lines mint a fresh transfer_id per line, so at most one split has any
// given transfer_id.
func (r *SplitRepository) GetByTransferID(ctx context.Context, transferID types.ID) (*Split, error) {
	query := `
		SELECT ` + splitColumns + `
		FROM transaction_splits
		WHERE transfer_id = CAST(? AS UUID)
	`

	rows, err := r.q().QueryContext(ctx, query, transferID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to query split by transfer_id: %w", err)
	}
	defer rows.Close()

	splits, err := r.scanSplits(rows)
	if err != nil {
		return nil, err
	}
	if len(splits) == 0 {
		return nil, nil
	}
	return splits[0], nil
}

// ListLineParentsByTarget returns the parent of every transfer line whose
// counterpart lives in accountID, keyed by the line's transfer_id. The
// counterpart can be on either ledger: the target account is on the split row.
func (r *SplitRepository) ListLineParentsByTarget(ctx context.Context, accountID types.ID) (map[types.ID]SplitLineParent, error) {
	query := `
		SELECT s.transfer_id, t.id, t.account_id, a.name, t.date
		FROM transaction_splits s
		JOIN transactions t ON t.id = s.transaction_id
		JOIN accounts a ON a.id = t.account_id
		WHERE s.transfer_account_id = CAST(? AS UUID)
		  AND s.transfer_id IS NOT NULL
	`

	rows, err := r.q().QueryContext(ctx, query, accountID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to query split-line parents: %w", err)
	}
	defer rows.Close()

	parents := make(map[types.ID]SplitLineParent)
	for rows.Next() {
		var transferID types.ID
		var p SplitLineParent
		if err := rows.Scan(&transferID, &p.TransactionID, &p.AccountID, &p.AccountName, &p.Date); err != nil {
			return nil, fmt.Errorf("failed to scan split-line parent: %w", err)
		}
		parents[transferID] = p
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating split-line parents: %w", err)
	}
	return parents, nil
}

// ListByTransaction retrieves all splits for a transaction.
func (r *SplitRepository) ListByTransaction(ctx context.Context, transactionID types.ID) ([]*Split, error) {
	query := `
		SELECT ` + splitColumns + `
		FROM transaction_splits
		WHERE transaction_id = CAST(? AS UUID)
		ORDER BY created_at
	`

	return r.querySplitsWithArgs(ctx, query, transactionID.String())
}

// Update updates an existing split in the database.
func (r *SplitRepository) Update(ctx context.Context, split *Split) error {
	var txnExists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM transactions WHERE id = CAST(? AS UUID))`,
		split.TransactionID.String(),
	).Scan(&txnExists)
	if err != nil {
		return fmt.Errorf("failed to check transaction exists: %w", err)
	}
	if !txnExists {
		return &dberrors.NotFoundError{Entity: "transaction", ID: split.TransactionID.String()}
	}

	if err := r.verifyReferences(ctx, split); err != nil {
		return err
	}

	// category_id, transfer_account_id, and transfer_id are written as
	// either CAST(? AS UUID) or plain NULL so DuckDB accepts NULLs without
	// a type assertion on the bind value.
	catCast := "CAST(? AS UUID)"
	if split.CategoryID.IsNil() {
		catCast = "?"
	}
	xferAcctCast := dbutil.NullUUIDCast(split.TransferAccountID)
	xferIDCast := dbutil.NullUUIDCast(split.TransferID)

	query := fmt.Sprintf(`
		UPDATE transaction_splits SET
			transaction_id = CAST(? AS UUID),
			category_id = %s,
			transfer_account_id = %s,
			transfer_id = %s,
			amount = ?,
			memo = ?,
			paycheck_section = ?
		WHERE id = CAST(? AS UUID)
	`, catCast, xferAcctCast, xferIDCast)

	result, err := r.q().ExecContext(ctx, query,
		split.TransactionID.String(),
		categoryStringArg(split),
		dbutil.NullID(split.TransferAccountID),
		dbutil.NullID(split.TransferID),
		split.Amount.String(),
		dbutil.NullString(split.Memo),
		dbutil.NullString(split.PaycheckSection),
		split.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update split: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "split", ID: split.ID.String()}
	}

	return nil
}

// categoryStringArg mirrors categoryArg but emits the UUID as a string,
// matching the CAST(? AS UUID) bind shape used by Update.
func categoryStringArg(split *Split) any {
	if split.CategoryID.IsNil() {
		return nil
	}
	return split.CategoryID.String()
}

// Delete removes a split from the database.
func (r *SplitRepository) Delete(ctx context.Context, id types.ID) error {
	result, err := r.q().ExecContext(ctx,
		`DELETE FROM transaction_splits WHERE id = CAST(? AS UUID)`,
		id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to delete split: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "split", ID: id.String()}
	}

	return nil
}

// DeleteByTransaction removes all splits for a transaction.
func (r *SplitRepository) DeleteByTransaction(ctx context.Context, transactionID types.ID) (int, error) {
	result, err := r.q().ExecContext(ctx,
		`DELETE FROM transaction_splits WHERE transaction_id = CAST(? AS UUID)`,
		transactionID.String(),
	)
	if err != nil {
		return 0, fmt.Errorf("failed to delete splits: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to check rows affected: %w", err)
	}

	return int(rowsAffected), nil
}

// CountByTransaction returns the number of splits for a transaction.
func (r *SplitRepository) CountByTransaction(ctx context.Context, transactionID types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM transaction_splits WHERE transaction_id = CAST(? AS UUID)
	`, transactionID.String()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count splits: %w", err)
	}
	return count, nil
}

// ParentIDs returns the id of every transaction that has a split. A scan of
// many rows asks it once, where CountByTransaction asks once for each row.
func (r *SplitRepository) ParentIDs(ctx context.Context) (map[types.ID]bool, error) {
	rows, err := r.q().QueryContext(ctx, `SELECT DISTINCT transaction_id FROM transaction_splits`)
	if err != nil {
		return nil, fmt.Errorf("failed to list split parents: %w", err)
	}
	defer rows.Close()

	parents := make(map[types.ID]bool)
	for rows.Next() {
		var id types.ID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to scan split parent: %w", err)
		}
		parents[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating split parents: %w", err)
	}
	return parents, nil
}

// querySplitsWithArgs executes a query with arguments and returns a slice of splits.
func (r *SplitRepository) querySplitsWithArgs(ctx context.Context, query string, args ...any) ([]*Split, error) {
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query splits: %w", err)
	}
	defer rows.Close()

	return r.scanSplits(rows)
}

// scanSplits scans rows into a slice of splits.
func (r *SplitRepository) scanSplits(rows *sql.Rows) ([]*Split, error) {
	var splits []*Split
	for rows.Next() {
		split := &Split{}
		err := rows.Scan(
			&split.ID,
			&split.TransactionID,
			&split.CategoryID,
			&split.TransferAccountID,
			&split.TransferID,
			&split.Amount,
			&split.Memo,
			&split.PaycheckSection,
			&split.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan split: %w", err)
		}
		// Set UpdatedAt to CreatedAt since splits don't have updated_at in the schema
		split.UpdatedAt = split.CreatedAt
		splits = append(splits, split)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating splits: %w", err)
	}

	return splits, nil
}
