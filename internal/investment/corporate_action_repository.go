package investment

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

// CorporateActionRepository provides database operations for corporate actions.
type CorporateActionRepository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
}

// NewCorporateActionRepository creates a new CorporateActionRepository.
func NewCorporateActionRepository(database *db.DB) *CorporateActionRepository {
	return &CorporateActionRepository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *CorporateActionRepository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *CorporateActionRepository) WithTx(tx db.Queryer) *CorporateActionRepository {
	c := *r
	c.tx = tx
	return &c
}

const corporateActionColumns = `id, action_type, security_id, target_security_id, action_date, parameters, created_at`

// scanCorporateAction scans a row into a CorporateAction.
func scanCorporateAction(row interface{ Scan(...any) error }) (*CorporateAction, error) {
	ca := &CorporateAction{}
	err := row.Scan(
		&ca.ID,
		&ca.ActionType,
		&ca.SecurityID,
		&ca.TargetSecurityID,
		&ca.ActionDate,
		&ca.Parameters,
		&ca.CreatedAt,
	)
	return ca, err
}

// Create inserts a new corporate action into the database.
func (r *CorporateActionRepository) Create(ctx context.Context, ca *CorporateAction) error {
	query := `
		INSERT INTO corporate_actions (
			id, action_type, security_id, target_security_id, action_date, parameters, created_at
		) VALUES (?, ?, CAST(? AS UUID), ` + dbutil.NullUUIDCast(ca.TargetSecurityID) + `, ?, ?, ?)
	`
	_, err := r.q().ExecContext(ctx, query,
		ca.ID,
		ca.ActionType.String(),
		ca.SecurityID.String(),
		dbutil.NullID(ca.TargetSecurityID),
		ca.ActionDate.Time(),
		ca.Parameters,
		ca.CreatedAt.Time(),
	)
	if err != nil {
		return fmt.Errorf("failed to create corporate action: %w", err)
	}
	return nil
}

// GetByID retrieves a corporate action by its ID.
func (r *CorporateActionRepository) GetByID(ctx context.Context, id types.ID) (*CorporateAction, error) {
	query := `SELECT ` + corporateActionColumns + ` FROM corporate_actions WHERE id = CAST(? AS UUID)`
	ca, err := scanCorporateAction(r.q().QueryRowContext(ctx, query, id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "corporate_action", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get corporate action: %w", err)
	}
	return ca, nil
}

// CountAll returns the total number of corporate-action records in the database.
// Used by callers (e.g. rebuild-positions) that need to know whether corporate
// actions are present and may interfere with naive position reconstruction.
func (r *CorporateActionRepository) CountAll(ctx context.Context) (int, error) {
	var n int
	if err := r.q().QueryRowContext(ctx, `SELECT COUNT(*) FROM corporate_actions`).Scan(&n); err != nil {
		return 0, fmt.Errorf("failed to count corporate actions: %w", err)
	}
	return n, nil
}

// InvolvedSecurityIDs returns the set of security IDs that participate in any
// corporate action, as either the affected security or the merger/spin-off
// target. These are the securities whose positions and lots were mutated
// outside the transaction ledger (splits/mergers/spin-offs), so a naive ledger
// replay would corrupt their cost basis — heal/rebuild paths must skip them.
// A security absent from this set can be safely replayed even when other
// securities have corporate actions, which is what lets per-security healing
// run on a database that contains corporate-action history.
func (r *CorporateActionRepository) InvolvedSecurityIDs(ctx context.Context) (map[types.ID]bool, error) {
	rows, err := r.q().QueryContext(ctx, `
		SELECT security_id FROM corporate_actions
		UNION
		SELECT target_security_id FROM corporate_actions WHERE target_security_id IS NOT NULL
	`)
	if err != nil {
		return nil, fmt.Errorf("failed to list corporate-action securities: %w", err)
	}
	defer rows.Close()

	involved := make(map[types.ID]bool)
	for rows.Next() {
		var id types.ID
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("failed to scan corporate-action security id: %w", err)
		}
		involved[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating corporate-action securities: %w", err)
	}
	return involved, nil
}

// ListAll retrieves every corporate action in the database, ordered by
// action_date DESC (most recent first). Used by the global Corporate
// Action register.
func (r *CorporateActionRepository) ListAll(ctx context.Context) ([]*CorporateAction, error) {
	query := `
		SELECT ` + corporateActionColumns + `
		FROM corporate_actions
		ORDER BY action_date DESC, created_at DESC
	`
	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to list all corporate actions: %w", err)
	}
	defer rows.Close()

	actions := make([]*CorporateAction, 0)
	for rows.Next() {
		ca, err := scanCorporateAction(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan corporate action: %w", err)
		}
		actions = append(actions, ca)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating corporate actions: %w", err)
	}
	return actions, nil
}

// Delete removes a corporate action by its ID. The caller is responsible
// for first reversing the action's effects on lots/positions/prices.
func (r *CorporateActionRepository) Delete(ctx context.Context, id types.ID) error {
	res, err := r.q().ExecContext(ctx, `DELETE FROM corporate_actions WHERE id = CAST(? AS UUID)`, id.String())
	if err != nil {
		return fmt.Errorf("failed to delete corporate action: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to read rows affected: %w", err)
	}
	if n == 0 {
		return &dberrors.NotFoundError{Entity: "corporate_action", ID: id.String()}
	}
	return nil
}

// ListBySecurity retrieves all corporate actions for a security, including actions
// where the security is the source or the target. Results are ordered by action_date ASC.
func (r *CorporateActionRepository) ListBySecurity(ctx context.Context, securityID types.ID) ([]*CorporateAction, error) {
	query := `
		SELECT ` + corporateActionColumns + `
		FROM corporate_actions
		WHERE security_id = CAST(? AS UUID) OR target_security_id = CAST(? AS UUID)
		ORDER BY action_date ASC, created_at ASC
	`
	rows, err := r.q().QueryContext(ctx, query, securityID.String(), securityID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to list corporate actions by security: %w", err)
	}
	defer rows.Close()

	actions := make([]*CorporateAction, 0)
	for rows.Next() {
		ca, err := scanCorporateAction(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan corporate action: %w", err)
		}
		actions = append(actions, ca)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating corporate actions: %w", err)
	}
	return actions, nil
}
