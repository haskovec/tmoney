package reconciliation

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbutil"
	"github.com/haskovec/tmoney/internal/types"
)

// Repository provides database operations for reconciliation sessions.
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

// Create inserts a new reconciliation session into the database.
func (r *Repository) Create(ctx context.Context, session *Session) error {
	// Verify account exists
	var accountExists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM accounts WHERE id = CAST(? AS UUID))`,
		session.AccountID.String(),
	).Scan(&accountExists)
	if err != nil {
		return fmt.Errorf("failed to check account exists: %w", err)
	}
	if !accountExists {
		return &dberrors.NotFoundError{Entity: "account", ID: session.AccountID.String()}
	}

	query := `
		INSERT INTO reconciliation_sessions (
			id, account_id, statement_date, statement_balance,
			status, completed_at, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err = r.q().ExecContext(ctx, query,
		session.ID,
		session.AccountID,
		session.StatementDate,
		session.StatementBalance,
		session.Status,
		dbutil.NullTimestamp(session.CompletedAt),
		session.CreatedAt,
		session.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create reconciliation session: %w", err)
	}

	return nil
}

// GetByID retrieves a reconciliation session by its ID.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Session, error) {
	query := `
		SELECT id, account_id, statement_date, statement_balance,
			status, completed_at, created_at, updated_at
		FROM reconciliation_sessions
		WHERE id = CAST(? AS UUID)
	`

	session := &Session{}
	err := r.q().QueryRowContext(ctx, query, id.String()).Scan(
		&session.ID,
		&session.AccountID,
		&session.StatementDate,
		&session.StatementBalance,
		&session.Status,
		&session.CompletedAt,
		&session.CreatedAt,
		&session.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "reconciliation session", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get reconciliation session: %w", err)
	}

	return session, nil
}

// GetActiveByAccountID retrieves the in-progress reconciliation session for an account.
// Returns nil, nil if no active session exists.
//
// An account has at most one session in progress. But before MED-12 the undo
// of a finish could reopen a session while another one was in progress, so a
// file can hold two. The newest is then the active session, so each read
// gives the same one; a start, a finish or a cancel removes them all.
func (r *Repository) GetActiveByAccountID(ctx context.Context, accountID types.ID) (*Session, error) {
	query := `
		SELECT id, account_id, statement_date, statement_balance,
			status, completed_at, created_at, updated_at
		FROM reconciliation_sessions
		WHERE account_id = CAST(? AS UUID) AND status = 'in_progress'
		ORDER BY created_at DESC, id DESC
		LIMIT 1
	`

	session := &Session{}
	err := r.q().QueryRowContext(ctx, query, accountID.String()).Scan(
		&session.ID,
		&session.AccountID,
		&session.StatementDate,
		&session.StatementBalance,
		&session.Status,
		&session.CompletedAt,
		&session.CreatedAt,
		&session.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get active reconciliation session: %w", err)
	}

	return session, nil
}

// GetLastCompletedByAccountID retrieves the most recently completed reconciliation session for an account.
// Returns nil, nil if no completed session exists.
func (r *Repository) GetLastCompletedByAccountID(ctx context.Context, accountID types.ID) (*Session, error) {
	query := `
		SELECT id, account_id, statement_date, statement_balance,
			status, completed_at, created_at, updated_at
		FROM reconciliation_sessions
		WHERE account_id = CAST(? AS UUID) AND status = 'completed'
		ORDER BY completed_at DESC
		LIMIT 1
	`

	session := &Session{}
	err := r.q().QueryRowContext(ctx, query, accountID.String()).Scan(
		&session.ID,
		&session.AccountID,
		&session.StatementDate,
		&session.StatementBalance,
		&session.Status,
		&session.CompletedAt,
		&session.CreatedAt,
		&session.UpdatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get last completed reconciliation session: %w", err)
	}

	return session, nil
}

// ListByAccountID retrieves all reconciliation sessions for an account, ordered by creation date descending.
func (r *Repository) ListByAccountID(ctx context.Context, accountID types.ID) ([]*Session, error) {
	query := `
		SELECT id, account_id, statement_date, statement_balance,
			status, completed_at, created_at, updated_at
		FROM reconciliation_sessions
		WHERE account_id = CAST(? AS UUID)
		ORDER BY created_at DESC
	`

	rows, err := r.q().QueryContext(ctx, query, accountID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to list reconciliation sessions: %w", err)
	}
	defer rows.Close()

	var sessions []*Session
	for rows.Next() {
		session := &Session{}
		err := rows.Scan(
			&session.ID,
			&session.AccountID,
			&session.StatementDate,
			&session.StatementBalance,
			&session.Status,
			&session.CompletedAt,
			&session.CreatedAt,
			&session.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan reconciliation session: %w", err)
		}
		sessions = append(sessions, session)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating reconciliation sessions: %w", err)
	}

	return sessions, nil
}

// UpdateStatus updates only the status, completed_at, and updated_at of a
// session, in place. It is the safe path for completing and reopening a session.
//
// Like transaction.Repository.UpdateStatus, it avoids the full-row rewrite that
// DuckDB turns into an internal DELETE+INSERT (account_id and status are
// indexed), which aborts if a secondary ART index for the row is desynced on
// disk — the DuckDB storage bug that broke reconcile-finish. Migration 030
// dropped the status index and account_id is left out of the SET, so this
// narrow UPDATE touches no index: it is a genuine in-place update, immune to a
// desynced index on any column.
func (r *Repository) UpdateStatus(ctx context.Context, id types.ID, status SessionStatus, completedAt types.NullableTimestamp) error {
	result, err := r.q().ExecContext(ctx, `
		UPDATE reconciliation_sessions SET status = ?, completed_at = ?, updated_at = ?
		WHERE id = CAST(? AS UUID)
	`,
		status.String(),
		dbutil.NullTimestamp(completedAt),
		types.Now().Time(),
		id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update reconciliation session status: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "reconciliation session", ID: id.String()}
	}
	return nil
}

// DeleteInProgressByAccountID removes every session in progress of the
// account and returns how many it removed. A session in progress changes no
// row until it finishes, so its removal changes no row either.
func (r *Repository) DeleteInProgressByAccountID(ctx context.Context, accountID types.ID) (int64, error) {
	result, err := r.q().ExecContext(ctx,
		`DELETE FROM reconciliation_sessions
		 WHERE account_id = CAST(? AS UUID) AND status = 'in_progress'`,
		accountID.String(),
	)
	if err != nil {
		return 0, fmt.Errorf("failed to delete the reconciliation sessions in progress: %w", err)
	}
	n, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to check rows affected: %w", err)
	}
	return n, nil
}
