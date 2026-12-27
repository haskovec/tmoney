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

// LotRepository provides database operations for investment lots.
type LotRepository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
}

// NewLotRepository creates a new LotRepository.
func NewLotRepository(database *db.DB) *LotRepository {
	return &LotRepository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *LotRepository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *LotRepository) WithTx(tx db.Queryer) *LotRepository {
	c := *r
	c.tx = tx
	return &c
}

// lotColumns is the standard column list for investment lots.
const lotColumns = `id, account_id, security_id, shares, original_shares, cost_per_share,
	purchase_date, source_transaction_id, closed, created_at, updated_at`

// scanLot scans a row into a Lot.
func scanLot(row interface{ Scan(...any) error }) (*Lot, error) {
	l := &Lot{}
	err := row.Scan(
		&l.ID, &l.AccountID, &l.SecurityID, &l.Shares, &l.OriginalShares,
		&l.CostPerShare, &l.PurchaseDate, &l.SourceTransactionID, &l.Closed,
		&l.CreatedAt, &l.UpdatedAt,
	)
	return l, err
}

// Create inserts a new lot into the database.
func (r *LotRepository) Create(ctx context.Context, lot *Lot) error {
	query := `
		INSERT INTO investment_lots (
			id, account_id, security_id, shares, original_shares, cost_per_share,
			purchase_date, source_transaction_id, closed, created_at, updated_at
		) VALUES (?, CAST(? AS UUID), CAST(? AS UUID), ?, ?, ?, ?, CAST(? AS UUID), ?, ?, ?)
	`
	_, err := r.q().ExecContext(ctx, query,
		lot.ID, lot.AccountID.String(), lot.SecurityID.String(),
		lot.Shares.String(), lot.OriginalShares.String(), lot.CostPerShare.String(),
		lot.PurchaseDate.Time(), lot.SourceTransactionID.String(),
		lot.Closed, lot.CreatedAt, lot.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create lot: %w", err)
	}
	return nil
}

// GetByID retrieves a lot by its ID.
func (r *LotRepository) GetByID(ctx context.Context, id types.ID) (*Lot, error) {
	query := `SELECT ` + lotColumns + ` FROM investment_lots WHERE id = CAST(? AS UUID)`
	l, err := scanLot(r.q().QueryRowContext(ctx, query, id.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "lot", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get lot: %w", err)
	}
	return l, nil
}

// ListByAccountAndSecurity retrieves lots for a specific account and security.
func (r *LotRepository) ListByAccountAndSecurity(ctx context.Context, accountID, securityID types.ID, includeClosed bool) ([]*Lot, error) {
	query := `
		SELECT ` + lotColumns + `
		FROM investment_lots
		WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)
	`
	args := []any{accountID.String(), securityID.String()}
	if !includeClosed {
		query += " AND closed = false"
	}
	return r.queryLots(ctx, query+" ORDER BY purchase_date ASC", args...)
}

// ListOpenOn retrieves the open lots of a security that a row dated date can
// take shares from: the ones bought, and opened by a row dated, on or before
// it. Service.lotOpenedOn has the same rule for one lot.
func (r *LotRepository) ListOpenOn(ctx context.Context, accountID, securityID types.ID, date types.Date) ([]*Lot, error) {
	return r.queryLots(ctx, `
		SELECT `+lotColumns+`
		FROM investment_lots
		WHERE account_id = CAST(? AS UUID) AND security_id = CAST(? AS UUID)
		  AND closed = false
		  AND purchase_date <= ?
		  AND source_transaction_id NOT IN (SELECT id FROM investment_transactions WHERE date > ?)
		ORDER BY purchase_date ASC
	`, accountID.String(), securityID.String(), date.Time(), date.Time())
}

// ListOpenOnBySecurity retrieves the open lots of a security, in every
// account, that a split dated date changes: the ones bought, and opened by a
// row dated, on or before it, as ListOpenOn finds them for one account. A lot
// that a later row opened (a share transfer from another lot, or the receipt
// of a merger or spin-off) has the purchase date of the shares it came from,
// but its shares are in the units of its own date.
func (r *LotRepository) ListOpenOnBySecurity(ctx context.Context, securityID types.ID, date types.Date) ([]*Lot, error) {
	return r.queryLots(ctx, `
		SELECT `+lotColumns+`
		FROM investment_lots
		WHERE security_id = CAST(? AS UUID)
		  AND closed = false
		  AND purchase_date <= ?
		  AND source_transaction_id NOT IN (SELECT id FROM investment_transactions WHERE date > ?)
		ORDER BY purchase_date ASC
	`, securityID.String(), date.Time(), date.Time())
}

func (r *LotRepository) queryLots(ctx context.Context, query string, args ...any) ([]*Lot, error) {
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to list lots: %w", err)
	}
	defer rows.Close()

	lots := make([]*Lot, 0)
	for rows.Next() {
		l, err := scanLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan lot: %w", err)
		}
		lots = append(lots, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating lots: %w", err)
	}
	return lots, nil
}

// Update updates an existing lot in the database.
func (r *LotRepository) Update(ctx context.Context, lot *Lot) error {
	lot.Touch()

	result, err := r.q().ExecContext(ctx, `
		UPDATE investment_lots SET
			account_id = CAST(? AS UUID),
			security_id = CAST(? AS UUID),
			shares = ?,
			original_shares = ?,
			cost_per_share = ?,
			purchase_date = ?,
			source_transaction_id = CAST(? AS UUID),
			closed = ?,
			updated_at = ?
		WHERE id = CAST(? AS UUID)
	`,
		lot.AccountID.String(), lot.SecurityID.String(),
		lot.Shares.String(), lot.OriginalShares.String(), lot.CostPerShare.String(),
		lot.PurchaseDate.Time(), lot.SourceTransactionID.String(),
		lot.Closed, lot.UpdatedAt.Time(),
		lot.ID.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update lot: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "lot", ID: lot.ID.String()}
	}
	return nil
}

// UpdateSharesAndClosed updates only the shares and closed fields of an
// existing lot. Narrow-write helper used by sell/edit and the rebuild
// tool to avoid a read-modify-write round trip through Update.
func (r *LotRepository) UpdateSharesAndClosed(ctx context.Context, id types.ID, shares types.Quantity, closed bool) error {
	res, err := r.q().ExecContext(ctx,
		`UPDATE investment_lots SET shares = ?, closed = ?, updated_at = ? WHERE id = CAST(? AS UUID)`,
		shares.String(), closed, types.Now().Time(), id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update lot shares/closed: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if n == 0 {
		return &dberrors.NotFoundError{Entity: "lot", ID: id.String()}
	}
	return nil
}

// UpdateCostPerShare updates only the cost_per_share of a lot. The lot that a
// share transfer opened gets the new cost when the transfer's basis moves
// (HIGH-46).
func (r *LotRepository) UpdateCostPerShare(ctx context.Context, id types.ID, cost types.Money) error {
	res, err := r.q().ExecContext(ctx,
		`UPDATE investment_lots SET cost_per_share = ?, updated_at = ? WHERE id = CAST(? AS UUID)`,
		cost.String(), types.Now().Time(), id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update lot cost: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if n == 0 {
		return &dberrors.NotFoundError{Entity: "lot", ID: id.String()}
	}
	return nil
}

// UpdatePurchaseDate updates only the purchase_date of a lot: an edit moved
// the row that bought its shares.
func (r *LotRepository) UpdatePurchaseDate(ctx context.Context, id types.ID, date types.Date) error {
	res, err := r.q().ExecContext(ctx,
		`UPDATE investment_lots SET purchase_date = ?, updated_at = ? WHERE id = CAST(? AS UUID)`,
		date.Time(), types.Now().Time(), id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to update lot purchase date: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if n == 0 {
		return &dberrors.NotFoundError{Entity: "lot", ID: id.String()}
	}
	return nil
}

// GetBySourceTransaction retrieves the lot (if any) created by the given source transaction.
// Returns NotFoundError when no lot references the transaction. Use it only for
// a transaction that creates one lot; a share transfer's destination leg can
// create more, so use ListBySourceTransaction for it.
func (r *LotRepository) GetBySourceTransaction(ctx context.Context, txnID types.ID) (*Lot, error) {
	query := `SELECT ` + lotColumns + ` FROM investment_lots WHERE source_transaction_id = CAST(? AS UUID)`
	l, err := scanLot(r.q().QueryRowContext(ctx, query, txnID.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "lot", ID: txnID.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get lot by source transaction: %w", err)
	}
	return l, nil
}

// ListBySourceTransaction returns every lot, open or closed, that the given
// transaction created, by purchase date. A buy creates one lot, but the
// destination leg of a lot-to-lot share transfer creates one lot for each
// source lot it moved, all with the same source transaction.
func (r *LotRepository) ListBySourceTransaction(ctx context.Context, txnID types.ID) ([]*Lot, error) {
	query := `SELECT ` + lotColumns + ` FROM investment_lots
		WHERE source_transaction_id = CAST(? AS UUID)
		ORDER BY purchase_date ASC, created_at ASC`
	rows, err := r.q().QueryContext(ctx, query, txnID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to list lots by source transaction: %w", err)
	}
	defer rows.Close()

	lots := make([]*Lot, 0)
	for rows.Next() {
		l, err := scanLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan lot: %w", err)
		}
		lots = append(lots, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating lots: %w", err)
	}
	return lots, nil
}

// Delete removes a lot from the database. The lot's junction rows are NOT
// touched — callers must ensure no junctions reference the lot before deleting
// (otherwise foreign-key style consistency is violated).
func (r *LotRepository) Delete(ctx context.Context, id types.ID) error {
	res, err := r.q().ExecContext(ctx, `DELETE FROM investment_lots WHERE id = CAST(? AS UUID)`, id.String())
	if err != nil {
		return fmt.Errorf("failed to delete lot: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if n == 0 {
		return &dberrors.NotFoundError{Entity: "lot", ID: id.String()}
	}
	return nil
}

// DeleteByAccount removes every lot for an account (open and closed) in a
// single statement and returns the number of rows deleted. Like Delete, it does
// NOT touch the junction rows — the caller (disable-lots) removes those first.
// Unlike Delete it does not error when the account has no lots; it returns 0.
func (r *LotRepository) DeleteByAccount(ctx context.Context, accountID types.ID) (int, error) {
	res, err := r.q().ExecContext(ctx,
		`DELETE FROM investment_lots WHERE account_id = CAST(? AS UUID)`, accountID.String())
	if err != nil {
		return 0, fmt.Errorf("failed to delete lots for account: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to check rows affected: %w", err)
	}
	return int(n), nil
}

// ListAllByAccount retrieves every lot for an account (open and closed) for
// every security. Used by the rebuild-positions tool to recompute lot
// shares/closed from junction records.
func (r *LotRepository) ListAllByAccount(ctx context.Context, accountID types.ID) ([]*Lot, error) {
	query := `SELECT ` + lotColumns + ` FROM investment_lots WHERE account_id = CAST(? AS UUID) ORDER BY purchase_date ASC, created_at ASC`
	rows, err := r.q().QueryContext(ctx, query, accountID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to list lots: %w", err)
	}
	defer rows.Close()

	lots := make([]*Lot, 0)
	for rows.Next() {
		l, err := scanLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan lot: %w", err)
		}
		lots = append(lots, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating lots: %w", err)
	}
	return lots, nil
}

// HasOpenLots returns true if any account holds open lots for the given security.
func (r *LotRepository) HasOpenLots(ctx context.Context, securityID types.ID) (bool, error) {
	var count int
	err := r.q().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM investment_lots WHERE security_id = CAST(? AS UUID) AND closed = false`,
		securityID.String(),
	).Scan(&count)
	if err != nil {
		return false, fmt.Errorf("failed to check open lots: %w", err)
	}
	return count > 0, nil
}

// GetOpenLotsBySecurity returns all open (non-closed) lots across all accounts for a given security.
func (r *LotRepository) GetOpenLotsBySecurity(ctx context.Context, securityID types.ID) ([]*Lot, error) {
	query := `
		SELECT ` + lotColumns + `
		FROM investment_lots
		WHERE security_id = CAST(? AS UUID) AND closed = false
		ORDER BY purchase_date ASC
	`
	rows, err := r.q().QueryContext(ctx, query, securityID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to get open lots by security: %w", err)
	}
	defer rows.Close()

	lots := make([]*Lot, 0)
	for rows.Next() {
		l, err := scanLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan lot: %w", err)
		}
		lots = append(lots, l)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating lots: %w", err)
	}
	return lots, nil
}
