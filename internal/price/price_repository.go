package price

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/types"
)

// BulkImportResult holds the results of a bulk price import.
type BulkImportResult struct {
	Total    int
	Imported int
	Skipped  int
}

// Repository provides database operations for security prices.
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

// Create inserts a new security price into the database.
func (r *Repository) Create(ctx context.Context, price *Price) error {
	// Check for duplicate security_id+date
	var exists bool
	err := r.q().QueryRowContext(ctx,
		`SELECT EXISTS(SELECT 1 FROM security_prices WHERE security_id = CAST(? AS UUID) AND date = ?)`,
		price.SecurityID.String(), price.Date.Time(),
	).Scan(&exists)
	if err != nil {
		return fmt.Errorf("failed to check price uniqueness: %w", err)
	}
	if exists {
		return &dberrors.DuplicateError{Entity: "security_price", Field: "security_id+date", Value: price.SecurityID.String() + "+" + price.Date.String()}
	}

	query := `
		INSERT INTO security_prices (id, security_id, date, price, source, created_at)
		VALUES (?, CAST(? AS UUID), ?, ?, ?, ?)
	`

	_, err = r.q().ExecContext(ctx, query,
		price.ID,
		price.SecurityID.String(),
		price.Date.Time(),
		price.Price.String(),
		price.Source.String(),
		price.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to create security price: %w", err)
	}

	return nil
}

// CreateOrUpdate inserts a new price or updates an existing one for the same security+date.
func (r *Repository) CreateOrUpdate(ctx context.Context, price *Price) error {
	var existingID string
	err := r.q().QueryRowContext(ctx,
		`SELECT CAST(id AS VARCHAR) FROM security_prices WHERE security_id = CAST(? AS UUID) AND date = ?`,
		price.SecurityID.String(), price.Date.Time(),
	).Scan(&existingID)

	if errors.Is(err, sql.ErrNoRows) {
		return r.Create(ctx, price)
	}
	if err != nil {
		return fmt.Errorf("failed to check existing price: %w", err)
	}

	_, err = r.q().ExecContext(ctx, `
		UPDATE security_prices SET
			price = ?,
			source = ?
		WHERE id = CAST(? AS UUID)
	`,
		price.Price.String(),
		price.Source.String(),
		existingID,
	)
	if err != nil {
		return fmt.Errorf("failed to update price for upsert: %w", err)
	}

	return nil
}

// GetBySecurityAndDate retrieves a price for a specific security on a specific date.
func (r *Repository) GetBySecurityAndDate(ctx context.Context, securityID types.ID, date types.Date) (*Price, error) {
	query := `
		SELECT id, security_id, date, price, source, created_at
		FROM security_prices
		WHERE security_id = CAST(? AS UUID) AND date = ?
	`

	p := &Price{}
	err := r.q().QueryRowContext(ctx, query, securityID.String(), date.Time()).Scan(
		&p.ID,
		&p.SecurityID,
		&p.Date,
		&p.Price,
		&p.Source,
		&p.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "security_price", ID: securityID.String() + "@" + date.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get security price: %w", err)
	}

	return p, nil
}

// GetByID retrieves the price row id, or a dberrors.NotFoundError.
func (r *Repository) GetByID(ctx context.Context, id types.ID) (*Price, error) {
	p := &Price{}
	err := r.q().QueryRowContext(ctx, `
		SELECT id, security_id, date, price, source, created_at
		FROM security_prices
		WHERE id = CAST(? AS UUID)
	`, id.String()).Scan(
		&p.ID,
		&p.SecurityID,
		&p.Date,
		&p.Price,
		&p.Source,
		&p.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "security_price", ID: id.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get security price: %w", err)
	}
	return p, nil
}

// Update writes the date, price and source of p to the row p.ID. The
// security of the row does not change. A row that is not stored gives a
// dberrors.NotFoundError.
func (r *Repository) Update(ctx context.Context, p *Price) error {
	result, err := r.q().ExecContext(ctx, `
		UPDATE security_prices SET date = ?, price = ?, source = ?
		WHERE id = CAST(? AS UUID)
	`, p.Date.Time(), p.Price.String(), p.Source.String(), p.ID.String())
	if err != nil {
		return fmt.Errorf("failed to update security price: %w", err)
	}
	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "security_price", ID: p.ID.String()}
	}
	return nil
}

// GetCurrentPrice retrieves the most recent price on or before the given date.
func (r *Repository) GetCurrentPrice(ctx context.Context, securityID types.ID, asOf types.Date) (*Price, error) {
	query := `
		SELECT id, security_id, date, price, source, created_at
		FROM security_prices
		WHERE security_id = CAST(? AS UUID) AND date <= ?
		ORDER BY date DESC
		LIMIT 1
	`

	p := &Price{}
	err := r.q().QueryRowContext(ctx, query, securityID.String(), asOf.Time()).Scan(
		&p.ID,
		&p.SecurityID,
		&p.Date,
		&p.Price,
		&p.Source,
		&p.CreatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, &dberrors.NotFoundError{Entity: "security_price", ID: securityID.String()}
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get current price: %w", err)
	}

	return p, nil
}

// GetCurrentPrices retrieves the most recent price on or before the given date
// of each security: GetCurrentPrice for many securities in one read. A
// security with no price by then is not in the map.
func (r *Repository) GetCurrentPrices(ctx context.Context, securityIDs []types.ID, asOf types.Date) (map[types.ID]*Price, error) {
	current := make(map[types.ID]*Price, len(securityIDs))
	if len(securityIDs) == 0 {
		return current, nil
	}
	in, args := uuidList(securityIDs)
	prices, err := r.queryPrices(ctx, `
		SELECT id, security_id, date, price, source, created_at
		FROM security_prices
		WHERE security_id IN (`+in+`) AND date <= ?
		QUALIFY ROW_NUMBER() OVER (PARTITION BY security_id ORDER BY date DESC) = 1
	`, append(args, asOf.Time())...)
	if err != nil {
		return nil, fmt.Errorf("failed to get current prices: %w", err)
	}
	for _, p := range prices {
		current[p.SecurityID] = p
	}
	return current, nil
}

// GetPriceHistories retrieves the prices of each security up to and including
// a date, oldest first. A security with no price by then is not in the map.
func (r *Repository) GetPriceHistories(ctx context.Context, securityIDs []types.ID, to types.Date) (map[types.ID][]*Price, error) {
	histories := make(map[types.ID][]*Price, len(securityIDs))
	if len(securityIDs) == 0 {
		return histories, nil
	}
	in, args := uuidList(securityIDs)
	prices, err := r.queryPrices(ctx, `
		SELECT id, security_id, date, price, source, created_at
		FROM security_prices
		WHERE security_id IN (`+in+`) AND date <= ?
		ORDER BY date ASC
	`, append(args, to.Time())...)
	if err != nil {
		return nil, fmt.Errorf("failed to get price histories: %w", err)
	}
	for _, p := range prices {
		histories[p.SecurityID] = append(histories[p.SecurityID], p)
	}
	return histories, nil
}

// uuidList returns the placeholders and the arguments of an IN list of ids.
func uuidList(ids []types.ID) (string, []any) {
	placeholders := make([]string, len(ids))
	args := make([]any, len(ids))
	for i, id := range ids {
		placeholders[i] = "CAST(? AS UUID)"
		args[i] = id.String()
	}
	return strings.Join(placeholders, ", "), args
}

// GetPriceHistory retrieves all prices for a security ordered by date descending.
// Optional from/to dates filter the range (inclusive).
func (r *Repository) GetPriceHistory(ctx context.Context, securityID types.ID, from *types.Date, to *types.Date) ([]*Price, error) {
	query := `
		SELECT id, security_id, date, price, source, created_at
		FROM security_prices
		WHERE security_id = CAST(? AS UUID)
	`
	args := []any{securityID.String()}

	if from != nil {
		query += " AND date >= ?"
		args = append(args, from.Time())
	}
	if to != nil {
		query += " AND date <= ?"
		args = append(args, to.Time())
	}

	query += " ORDER BY date DESC"

	prices, err := r.queryPrices(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to get price history: %w", err)
	}
	return prices, nil
}

// queryPrices runs a query of whole price rows.
func (r *Repository) queryPrices(ctx context.Context, query string, args ...any) ([]*Price, error) {
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	prices := make([]*Price, 0)
	for rows.Next() {
		p := &Price{}
		if err := rows.Scan(&p.ID, &p.SecurityID, &p.Date, &p.Price, &p.Source, &p.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan security price: %w", err)
		}
		prices = append(prices, p)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating security prices: %w", err)
	}
	return prices, nil
}

// GetLatestPrices returns one row per non-hidden security that has at
// least one price, with the most recent price and its date. Rows are
// sorted by ticker ascending so the prices view can render the top-level
// list in stable order.
func (r *Repository) GetLatestPrices(ctx context.Context) ([]*LatestPrice, error) {
	query := `
		SELECT s.id, s.ticker, s.name, s.currency, p.date, p.price
		FROM securities s
		JOIN (
			SELECT security_id, date, price,
			       ROW_NUMBER() OVER (PARTITION BY security_id ORDER BY date DESC) AS rn
			FROM security_prices
		) p ON p.security_id = s.id AND p.rn = 1
		WHERE s.hidden = FALSE
		ORDER BY s.ticker
	`

	rows, err := r.q().QueryContext(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("failed to query latest prices: %w", err)
	}
	defer rows.Close()

	out := make([]*LatestPrice, 0)
	for rows.Next() {
		lp := &LatestPrice{}
		if err := rows.Scan(&lp.SecurityID, &lp.Ticker, &lp.Name, &lp.Currency, &lp.Date, &lp.Price); err != nil {
			return nil, fmt.Errorf("failed to scan latest price: %w", err)
		}
		out = append(out, lp)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating latest prices: %w", err)
	}
	return out, nil
}

// Delete removes a security price by its ID.
func (r *Repository) Delete(ctx context.Context, id types.ID) error {
	result, err := r.q().ExecContext(ctx,
		`DELETE FROM security_prices WHERE id = CAST(? AS UUID)`, id.String(),
	)
	if err != nil {
		return fmt.Errorf("failed to delete security price: %w", err)
	}

	rowsAffected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if rowsAffected == 0 {
		return &dberrors.NotFoundError{Entity: "security_price", ID: id.String()}
	}

	return nil
}

// BulkCreate inserts multiple prices. When overwrite is false, existing prices
// (same security_id+date) are skipped. When overwrite is true, existing prices
// are replaced.
func (r *Repository) BulkCreate(ctx context.Context, prices []*Price, overwrite bool) (*BulkImportResult, error) {
	result := &BulkImportResult{
		Total: len(prices),
	}

	for _, p := range prices {
		if overwrite {
			err := r.CreateOrUpdate(ctx, p)
			if err != nil {
				return nil, fmt.Errorf("failed to upsert price: %w", err)
			}
			result.Imported++
		} else {
			err := r.Create(ctx, p)
			if err != nil {
				if _, ok := errors.AsType[*dberrors.DuplicateError](err); ok {
					result.Skipped++
					continue
				}
				return nil, fmt.Errorf("failed to create price: %w", err)
			}
			result.Imported++
		}
	}

	return result, nil
}
