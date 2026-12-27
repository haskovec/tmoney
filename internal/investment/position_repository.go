package investment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// PositionRepository provides database operations for investment positions: the
// shares and the average cost of an account that does not track lots. An
// account that tracks lots has no position, because its lots are the record of
// what it holds.
type PositionRepository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
}

// NewPositionRepository creates a new PositionRepository.
func NewPositionRepository(database *db.DB) *PositionRepository {
	return &PositionRepository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *PositionRepository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *PositionRepository) WithTx(tx db.Queryer) *PositionRepository {
	c := *r
	c.tx = tx
	return &c
}

const positionColumns = `id, account_id, security_id, shares, average_cost_per_share, created_at, updated_at`

func scanPosition(row interface{ Scan(...any) error }) (*Position, error) {
	p := &Position{}
	err := row.Scan(&p.ID, &p.AccountID, &p.SecurityID, &p.Shares, &p.AverageCostPerShare, &p.CreatedAt, &p.UpdatedAt)
	return p, err
}

// CreateOrUpdate inserts a new position or updates the existing one for the same account+security.
func (r *PositionRepository) CreateOrUpdate(ctx context.Context, position *Position) error {
	position.Touch()

	var count int
	err := r.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM investment_positions WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)`,
		position.AccountID.String(), position.SecurityID.String(),
	).Scan(&count)
	if err != nil {
		return fmt.Errorf("failed to check existing position: %w", err)
	}

	if count > 0 {
		_, err = r.q().ExecContext(ctx,
			`DELETE FROM investment_positions WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)`,
			position.AccountID.String(), position.SecurityID.String(),
		)
		if err != nil {
			return fmt.Errorf("failed to delete existing position for upsert: %w", err)
		}
	}

	query := `
		INSERT INTO investment_positions (
			id, account_id, security_id, shares, average_cost_per_share, created_at, updated_at
		) VALUES (?, CAST(? AS UUID), CAST(? AS UUID), ?, ?, ?, ?)
	`
	_, err = r.q().ExecContext(ctx, query,
		position.ID, position.AccountID.String(), position.SecurityID.String(),
		position.Shares.String(), position.AverageCostPerShare.String(),
		position.CreatedAt, position.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create position: %w", err)
	}
	return nil
}

// GetByAccountAndSecurity retrieves a position for a specific account and security.
func (r *PositionRepository) GetByAccountAndSecurity(ctx context.Context, accountID, securityID types.ID) (*Position, error) {
	query := `SELECT ` + positionColumns + ` FROM investment_positions WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)`
	p, err := scanPosition(r.q().QueryRowContext(ctx, query, accountID.String(), securityID.String()))
	if errors.Is(err, sql.ErrNoRows) {
		zeroPos := NewPosition(accountID, securityID)
		return &zeroPos, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get position: %w", err)
	}
	return p, nil
}

// ListByAccount retrieves all positions for a given account.
func (r *PositionRepository) ListByAccount(ctx context.Context, accountID types.ID, excludeZeroShares bool) ([]*Position, error) {
	query := `SELECT ` + positionColumns + ` FROM investment_positions WHERE account_id = CAST(? AS UUID)`
	args := []any{accountID.String()}
	if excludeZeroShares {
		query += " AND shares > 0"
	}
	query += " ORDER BY created_at ASC"

	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list positions: %w", err)
	}
	defer rows.Close()

	positions := make([]*Position, 0)
	for rows.Next() {
		p, err := scanPosition(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan position: %w", err)
		}
		positions = append(positions, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating positions: %w", err)
	}
	return positions, nil
}

// HasOpenPositions returns true if any account holds non-zero shares of the given security.
func (r *PositionRepository) HasOpenPositions(ctx context.Context, securityID types.ID) (bool, error) {
	var count int
	err := r.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM investment_positions WHERE security_id = CAST(? AS UUID) AND shares > 0`,
		securityID.String(),
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("failed to check open positions: %w", err)
	}
	return count > 0, nil
}

// GetPositionsBySecurity returns all positions with non-zero shares across all accounts for a given security.
func (r *PositionRepository) GetPositionsBySecurity(ctx context.Context, securityID types.ID) ([]*Position, error) {
	query := `SELECT ` + positionColumns + ` FROM investment_positions WHERE security_id = CAST(? AS UUID) AND shares > 0 ORDER BY created_at ASC`
	rows, err := r.q().QueryContext(ctx, query, securityID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to get positions by security: %w", err)
	}
	defer rows.Close()

	positions := make([]*Position, 0)
	for rows.Next() {
		p, err := scanPosition(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan position: %w", err)
		}
		positions = append(positions, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating positions: %w", err)
	}
	return positions, nil
}

// DeleteByAccount removes every position of an account. It does not error when
// the account has none.
func (r *PositionRepository) DeleteByAccount(ctx context.Context, accountID types.ID) error {
	if _, err := r.q().ExecContext(ctx,
		`DELETE FROM investment_positions WHERE account_id = CAST(? AS UUID)`, accountID.String(),
	); err != nil {
		return fmt.Errorf("failed to delete the positions of the account: %w", err)
	}
	return nil
}

// Delete removes a position for a given account and security.
func (r *PositionRepository) Delete(ctx context.Context, accountID, securityID types.ID) error {
	var count int
	err := r.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM investment_positions WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)`,
		accountID.String(), securityID.String(),
	).Scan(&count)
	if err != nil {
		return fmt.Errorf("failed to check position exists: %w", err)
	}
	if count == 0 {
		return &dberrors.NotFoundError{Entity: "position", ID: accountID.String() + "+" + securityID.String()}
	}

	_, err = r.q().ExecContext(ctx,
		`DELETE FROM investment_positions WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)`,
		accountID.String(), securityID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to delete position: %w", err)
	}
	return nil
}
