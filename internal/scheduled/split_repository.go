package scheduled

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbutil"
	"github.com/haskovec/tmoney/internal/types"
)

// SplitRepository provides database operations for scheduled-split items.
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
const splitColumns = `id, scheduled_transaction_id, category_id, transfer_account_id,
	amount, memo, paycheck_section, loan_section, created_at`

// verifyReferences confirms that the FK targets named on the split exist.
// Every split must point at an existing scheduled_transaction. Transfer-lines
// additionally must point at an existing account; categorized lines must
// point at an existing category. A categorized transfer (both set — migration
// 029) is verified against both, no longer short-circuiting past the category
// check.
func (r *SplitRepository) verifyReferences(ctx context.Context, split *Split) error {
	var exists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM scheduled_transactions WHERE id = CAST(? AS UUID))`,
		split.ScheduledTransactionID.String(),
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to check scheduled transaction exists: %w", err)
	}
	if !exists {
		return &dberrors.NotFoundError{
			Entity: "scheduled_transaction",
			ID:     split.ScheduledTransactionID.String(),
		}
	}

	if split.TransferAccountID.Valid {
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
			split.TransferAccountID.ID.String(),
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check transfer account exists: %w", err)
		}
		if !exists {
			return &dberrors.NotFoundError{
				Entity: "account",
				ID:     split.TransferAccountID.ID.String(),
			}
		}
		// Fall through: a transfer-line may also carry a category, verified
		// below when present.
	}

	if split.CategoryID.Valid {
		err := r.q().QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM categories WHERE id = CAST(? AS UUID))`,
			split.CategoryID.ID.String(),
		).Scan(&exists)
		if err != nil {
			return fmt.Errorf("failed to check category exists: %w", err)
		}
		if !exists {
			return &dberrors.NotFoundError{
				Entity: "category",
				ID:     split.CategoryID.ID.String(),
			}
		}
	}
	return nil
}

// Create inserts a new scheduled split into the database.
func (r *SplitRepository) Create(ctx context.Context, split *Split) error {
	if err := r.verifyReferences(ctx, split); err != nil {
		return err
	}

	query := `
		INSERT INTO scheduled_split_items (
			id, scheduled_transaction_id, category_id, transfer_account_id,
			amount, memo, paycheck_section, loan_section, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err := r.q().ExecContext(ctx, query,
		split.ID,
		split.ScheduledTransactionID,
		dbutil.NullID(split.CategoryID),
		dbutil.NullID(split.TransferAccountID),
		split.Amount,
		dbutil.NullString(split.Memo),
		dbutil.NullString(split.PaycheckSection),
		dbutil.NullString(split.LoanSection),
		split.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create scheduled split: %w", err)
	}

	return nil
}

// GetByID retrieves a scheduled split by its ID.
func (r *SplitRepository) GetByID(ctx context.Context, id types.ID) (*Split, error) {
	query := `
		SELECT ` + splitColumns + `
		FROM scheduled_split_items
		WHERE id = CAST(? AS UUID)
	`

	rows, err := r.q().QueryContext(ctx, query, id.String())
	if err != nil {
		return nil, fmt.Errorf("failed to get scheduled split: %w", err)
	}
	defer rows.Close()

	splits, err := r.scanSplits(rows)
	if err != nil {
		return nil, err
	}
	if len(splits) == 0 {
		return nil, &dberrors.NotFoundError{Entity: "scheduled_split", ID: id.String()}
	}

	return splits[0], nil
}

// ListByScheduledTransaction retrieves all splits for a scheduled transaction
// ordered by created_at ascending.
func (r *SplitRepository) ListByScheduledTransaction(ctx context.Context, scheduledTransactionID types.ID) ([]*Split, error) {
	query := `
		SELECT ` + splitColumns + `
		FROM scheduled_split_items
		WHERE scheduled_transaction_id = CAST(? AS UUID)
		ORDER BY created_at
	`

	return r.querySplitsWithArgs(ctx, query, scheduledTransactionID.String())
}

// Update updates an existing scheduled split in the database.
func (r *SplitRepository) Update(ctx context.Context, split *Split) error {
	if err := r.verifyReferences(ctx, split); err != nil {
		return err
	}

	catCast := dbutil.NullUUIDCast(split.CategoryID)
	xferAcctCast := dbutil.NullUUIDCast(split.TransferAccountID)

	query := fmt.Sprintf(`
		UPDATE scheduled_split_items SET
			scheduled_transaction_id = CAST(? AS UUID),
			category_id = %s,
			transfer_account_id = %s,
			amount = ?,
			memo = ?,
			paycheck_section = ?,
			loan_section = ?
		WHERE id = CAST(? AS UUID)
	`, catCast, xferAcctCast)

	result, err := r.q().ExecContext(ctx, query,
		split.ScheduledTransactionID.String(),
		dbutil.NullID(split.CategoryID),
		dbutil.NullID(split.TransferAccountID),
		split.Amount.String(),
		dbutil.NullString(split.Memo),
		dbutil.NullString(split.PaycheckSection),
		dbutil.NullString(split.LoanSection),
		split.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update scheduled split: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "scheduled_split", ID: split.ID.String()}
	}

	return nil
}

// Delete removes a scheduled split from the database.
func (r *SplitRepository) Delete(ctx context.Context, id types.ID) error {
	result, err := r.q().ExecContext(ctx,
		`DELETE FROM scheduled_split_items WHERE id = CAST(? AS UUID)`,
		id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to delete scheduled split: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "scheduled_split", ID: id.String()}
	}

	return nil
}

// DeleteByScheduledTransaction removes all splits for a scheduled transaction.
func (r *SplitRepository) DeleteByScheduledTransaction(ctx context.Context, scheduledTransactionID types.ID) (int, error) {
	result, err := r.q().ExecContext(ctx,
		`DELETE FROM scheduled_split_items WHERE scheduled_transaction_id = CAST(? AS UUID)`,
		scheduledTransactionID.String(),
	)
	if err != nil {
		return 0, fmt.Errorf("failed to delete scheduled splits: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to check rows affected: %w", err)
	}

	return int(rowsAffected), nil
}

// CountByScheduledTransaction returns the number of splits for a scheduled transaction.
func (r *SplitRepository) CountByScheduledTransaction(ctx context.Context, scheduledTransactionID types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM scheduled_split_items WHERE scheduled_transaction_id = CAST(? AS UUID)
	`, scheduledTransactionID.String()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count scheduled splits: %w", err)
	}
	return count, nil
}

// querySplitsWithArgs executes a query with arguments and returns a slice of splits.
func (r *SplitRepository) querySplitsWithArgs(ctx context.Context, query string, args ...any) ([]*Split, error) {
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query scheduled splits: %w", err)
	}
	defer rows.Close()

	return r.scanSplits(rows)
}

// scanSplits scans rows into a slice of scheduled splits.
func (r *SplitRepository) scanSplits(rows *sql.Rows) ([]*Split, error) {
	var splits []*Split
	for rows.Next() {
		split := &Split{}
		err := rows.Scan(
			&split.ID,
			&split.ScheduledTransactionID,
			&split.CategoryID,
			&split.TransferAccountID,
			&split.Amount,
			&split.Memo,
			&split.PaycheckSection,
			&split.LoanSection,
			&split.CreatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan scheduled split: %w", err)
		}
		// scheduled_split_items has no updated_at; mirror created_at for symmetry.
		split.UpdatedAt = split.CreatedAt
		splits = append(splits, split)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating scheduled splits: %w", err)
	}

	return splits, nil
}
