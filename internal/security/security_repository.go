package security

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

// Filter defines optional filters for listing securities.
type Filter struct {
	SecurityType  *Type
	AssetClass    *AssetClass
	ExcludeHidden *bool
}

// Repository provides database operations for securities.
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

// securityColumns is the shared SELECT column list (and its Scan order) for a
// full security row. Keep it in lock-step with scanSecurity. isin is read via
// COALESCE because migration 027 adds it as a plain nullable column (DuckDB
// cannot ADD a NOT NULL column), so legacy rows hold NULL — the model always
// sees a plain string.
const securityColumns = `id, ticker, name, COALESCE(isin, '') AS isin, security_type, asset_class, currency,
	exchange, hidden, created_at, updated_at`

// scanSecurity scans a full security row in securityColumns order.
func scanSecurity(scan func(dest ...any) error) (*Security, error) {
	sec := &Security{}
	err := scan(
		&sec.ID,
		&sec.Ticker,
		&sec.Name,
		&sec.ISIN,
		&sec.SecurityType,
		&sec.AssetClass,
		&sec.Currency,
		&sec.Exchange,
		&sec.Hidden,
		&sec.CreatedAt,
		&sec.UpdatedAt,
	)
	if err != nil {
		return nil, err
	}
	return sec, nil
}

// Create inserts a new security into the database.
func (r *Repository) Create(ctx context.Context, security *Security) error {
	if err := r.ensureUnique(ctx, security); err != nil {
		return err
	}

	query := `
		INSERT INTO securities (
			id, ticker, name, isin, security_type, asset_class, currency,
			exchange, hidden, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`

	_, err := r.q().ExecContext(ctx, query,
		security.ID,
		security.Ticker,
		security.Name,
		security.ISIN,
		security.SecurityType,
		security.AssetClass,
		security.Currency,
		dbutil.NullString(security.Exchange),
		security.Hidden,
		security.CreatedAt,
		security.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create security: %w", err)
	}

	return nil
}

// ensureUnique enforces the security uniqueness rules, excluding the row with
// the candidate's own ID (so it is safe for both Create and Update):
//
//   - ticker+currency must be unique, but ONLY when a ticker is present. An
//     empty ticker means "no ticker", and many tickerless securities may
//     coexist.
//   - among tickerless securities, name+currency must be unique (a guard rail
//     against entering the same un-tickered fund twice).
//   - isin must be globally unique (case-insensitive) when present.
func (r *Repository) ensureUnique(ctx context.Context, s *Security) error {
	conn := r.q()
	id := s.ID.String()

	if s.Ticker != "" {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM securities WHERE ticker = ? AND currency = ? AND id != CAST(? AS UUID))`,
			s.Ticker, s.Currency, id,
		).Scan(&exists); err != nil {
			return fmt.Errorf("failed to check ticker uniqueness: %w", err)
		}
		if exists {
			return &dberrors.DuplicateError{Entity: "security", Field: "ticker+currency", Value: s.Ticker + "+" + s.Currency}
		}
	} else {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM securities WHERE ticker = '' AND LOWER(name) = LOWER(?) AND currency = ? AND id != CAST(? AS UUID))`,
			s.Name, s.Currency, id,
		).Scan(&exists); err != nil {
			return fmt.Errorf("failed to check name uniqueness: %w", err)
		}
		if exists {
			return &dberrors.DuplicateError{Entity: "security", Field: "name+currency", Value: s.Name + "+" + s.Currency}
		}
	}

	if s.ISIN != "" {
		var exists bool
		if err := conn.QueryRowContext(ctx,
			`SELECT EXISTS(SELECT 1 FROM securities WHERE COALESCE(isin, '') != '' AND UPPER(isin) = UPPER(?) AND id != CAST(? AS UUID))`,
			s.ISIN, id,
		).Scan(&exists); err != nil {
			return fmt.Errorf("failed to check ISIN uniqueness: %w", err)
		}
		if exists {
			return &dberrors.DuplicateError{Entity: "security", Field: "isin", Value: s.ISIN}
		}
	}

	return nil
}

// GetByID retrieves a security by its ID.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Security, error) {
	query := `SELECT ` + securityColumns + ` FROM securities WHERE id = CAST(? AS UUID)`

	sec, err := scanSecurity(r.q().QueryRowContext(ctx, query, id.String()).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "security", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get security: %w", err)
	}

	return sec, nil
}

// FindByTicker retrieves every security with the ticker, visible or hidden:
// one per currency at most (see ensureUnique). An empty ticker names none: a
// security with no ticker has empty text in the file, and many can have it.
func (r *Repository) FindByTicker(ctx context.Context, ticker string) ([]*Security, error) {
	if ticker == "" {
		return nil, nil
	}
	rows, err := r.q().QueryContext(ctx, `SELECT `+securityColumns+` FROM securities WHERE ticker = ? ORDER BY currency`, ticker)
	if err != nil {
		return nil, fmt.Errorf("failed to find securities by ticker: %w", err)
	}
	defer rows.Close()

	return scanSecurityRows(rows)
}

// GetByISIN retrieves a security by its ISIN (case-insensitive). An empty ISIN
// never matches. Returns a NotFoundError when no security has the given ISIN.
func (r *Repository) GetByISIN(ctx context.Context, isin string) (*Security, error) {
	norm := NormalizeISIN(isin)
	if norm == "" {
		return nil, &dberrors.NotFoundError{Entity: "security", ID: isin}
	}

	query := `SELECT ` + securityColumns + ` FROM securities WHERE COALESCE(isin, '') != '' AND UPPER(isin) = ?`

	sec, err := scanSecurity(r.q().QueryRowContext(ctx, query, norm).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "security", ID: isin}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get security by ISIN: %w", err)
	}

	return sec, nil
}

// FindByName retrieves every security whose name matches exactly
// (case-insensitive, trimmed). Names are not unique among tickered securities,
// so this returns a slice; callers resolve ambiguity.
func (r *Repository) FindByName(ctx context.Context, name string) ([]*Security, error) {
	trimmed := strings.TrimSpace(name)
	query := `SELECT ` + securityColumns + ` FROM securities WHERE LOWER(name) = LOWER(?) ORDER BY ticker, isin`

	rows, err := r.q().QueryContext(ctx, query, trimmed)
	if err != nil {
		return nil, fmt.Errorf("failed to find securities by name: %w", err)
	}
	defer rows.Close()

	return scanSecurityRows(rows)
}

// List retrieves securities with optional filters.
func (r *Repository) List(ctx context.Context, filter Filter) ([]*Security, error) {
	query := `SELECT ` + securityColumns + ` FROM securities WHERE 1=1`
	var args []any

	if filter.SecurityType != nil {
		query += " AND security_type = ?"
		args = append(args, filter.SecurityType.String())
	}
	if filter.AssetClass != nil {
		query += " AND asset_class = ?"
		args = append(args, filter.AssetClass.String())
	}
	if filter.ExcludeHidden != nil && *filter.ExcludeHidden {
		query += " AND hidden = FALSE"
	}

	query += " ORDER BY ticker"

	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list securities: %w", err)
	}
	defer rows.Close()

	return scanSecurityRows(rows)
}

// scanSecurityRows scans every row of a securities query in securityColumns order.
func scanSecurityRows(rows *sql.Rows) ([]*Security, error) {
	securities := make([]*Security, 0)
	for rows.Next() {
		sec, err := scanSecurity(rows.Scan)
		if err != nil {
			return nil, fmt.Errorf("failed to scan security: %w", err)
		}
		securities = append(securities, sec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating securities: %w", err)
	}
	return securities, nil
}

// Update updates an existing security in the database.
func (r *Repository) Update(ctx context.Context, security *Security) error {
	security.Touch()

	if err := r.ensureUnique(ctx, security); err != nil {
		return err
	}

	result, err := r.q().ExecContext(ctx, `
		UPDATE securities SET
			ticker = ?,
			name = ?,
			isin = ?,
			security_type = ?,
			asset_class = ?,
			currency = ?,
			exchange = ?,
			hidden = ?,
			updated_at = ?
		WHERE id = CAST(? AS UUID)
	`,
		security.Ticker,
		security.Name,
		security.ISIN,
		security.SecurityType.String(),
		security.AssetClass.String(),
		security.Currency,
		dbutil.NullString(security.Exchange),
		security.Hidden,
		security.UpdatedAt.Time(),
		security.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update security: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "security", ID: security.ID.String()}
	}

	return nil
}

// securityDependents counts, for each kind of row that refers to a security,
// the rows that refer to the security given as the one parameter. Delete
// checks them in this order. Migration 010 dropped every foreign key to
// securities(id), so this list is all that keeps such a row from pointing at a
// deleted security: a new column that refers to a security must be added here.
var securityDependents = []struct{ label, query string }{
	{"investment transactions", `SELECT COUNT(*) FROM investment_transactions WHERE security_id = CAST(? AS UUID)`},
	{"lots", `SELECT COUNT(*) FROM investment_lots WHERE security_id = CAST(? AS UUID)`},
	{"positions", `SELECT COUNT(*) FROM investment_positions WHERE security_id = CAST(? AS UUID)`},
	{"corporate actions", `SELECT COUNT(*) FROM corporate_actions WHERE CAST(? AS UUID) IN (security_id, target_security_id)`},
	{"prices", `SELECT COUNT(*) FROM security_prices WHERE security_id = CAST(? AS UUID)`},
}

// CheckUnused returns a HasDependentsError if any row in securityDependents
// refers to the security.
func (r *Repository) CheckUnused(ctx context.Context, id types.ID) error {
	for _, dep := range securityDependents {
		var count int
		if err := r.q().QueryRowContext(ctx, dep.query, id.String()).Scan(&count); err != nil {
			return fmt.Errorf("failed to check security %s: %w", dep.label, err)
		}
		if count > 0 {
			return &dberrors.HasDependentsError{
				Entity:     "security",
				ID:         id.String(),
				Dependents: dep.label,
				Count:      count,
			}
		}
	}
	return nil
}

// Delete removes a security from the database. It fails with a
// HasDependentsError, and writes nothing, if any row in securityDependents
// refers to the security. Run it in a transaction (WithTx) so that no such
// row can be added between the checks and the delete.
func (r *Repository) Delete(ctx context.Context, id types.ID) error {
	if err := r.CheckUnused(ctx, id); err != nil {
		return err
	}

	result, err := r.q().ExecContext(ctx, `DELETE FROM securities WHERE id = CAST(? AS UUID)`, id.String())
	if err != nil {
		return fmt.Errorf("failed to delete security: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "security", ID: id.String()}
	}

	return nil
}
