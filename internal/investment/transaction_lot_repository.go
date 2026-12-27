package investment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// TransactionLotRepository provides database operations for investment transaction-lot junctions.
type TransactionLotRepository struct {
	db *db.DB
	tx db.Queryer // nil outside a transaction
}

// NewTransactionLotRepository creates a new TransactionLotRepository.
func NewTransactionLotRepository(database *db.DB) *TransactionLotRepository {
	return &TransactionLotRepository{db: database}
}

// q returns the active Queryer: the bound transaction if any, else the
// live connection. All SQL in this repo goes through q().
func (r *TransactionLotRepository) q() db.Queryer {
	if r.tx != nil {
		return r.tx
	}
	return r.db.Conn()
}

// WithTx returns a copy of the repository bound to tx. The original is
// unchanged and remains safe for non-transactional use.
func (r *TransactionLotRepository) WithTx(tx db.Queryer) *TransactionLotRepository {
	c := *r
	c.tx = tx
	return &c
}

// Migration 041 fills lot_shares on every row, and Create writes it, so it is
// NULL only on a row that raw SQL wrote without it (a test fixture). No split
// has scaled such a row, so its shares are its lot shares.
const transactionLotColumns = `id, transaction_id, lot_id, shares, COALESCE(lot_shares, shares), cost_per_share, created_at`

func scanTransactionLot(row interface{ Scan(...any) error }) (*TransactionLot, error) {
	tl := &TransactionLot{}
	err := row.Scan(&tl.ID, &tl.TransactionID, &tl.LotID, &tl.Shares, &tl.LotShares, &tl.CostPerShare, &tl.CreatedAt)
	return tl, err
}

// Create inserts a new transaction-lot junction record into the database.
func (r *TransactionLotRepository) Create(ctx context.Context, tl *TransactionLot) error {
	query := `
		INSERT INTO investment_transaction_lots (
			id, transaction_id, lot_id, shares, lot_shares, cost_per_share, created_at
		) VALUES (?, CAST(? AS UUID), CAST(? AS UUID), ?, ?, ?, ?)
	`
	_, err := r.q().ExecContext(ctx, query,
		tl.ID, tl.TransactionID.String(), tl.LotID.String(),
		tl.Shares.String(), tl.LotShares.String(), tl.CostPerShare, tl.CreatedAt.Time(),
	)
	if err != nil {
		return fmt.Errorf("failed to create transaction lot: %w", err)
	}
	return nil
}

// SumSharesByLot returns total consumed shares per lot ID for the supplied
// lot IDs, in the units of each lot (lot_shares), so that a lot holds its
// original_shares less this sum. Lots with no junctions are returned with a
// zero quantity.
func (r *TransactionLotRepository) SumSharesByLot(ctx context.Context, lotIDs []types.ID) (map[types.ID]types.Quantity, error) {
	result := make(map[types.ID]types.Quantity, len(lotIDs))
	for _, id := range lotIDs {
		result[id] = types.ZeroQuantity
	}
	if len(lotIDs) == 0 {
		return result, nil
	}

	// Build placeholder list and arg slice
	var sb strings.Builder
	args := make([]any, 0, len(lotIDs))
	for i, id := range lotIDs {
		if i > 0 {
			sb.WriteByte(',')
		}
		sb.WriteString("CAST(? AS UUID)")
		args = append(args, id.String())
	}

	query := `SELECT CAST(lot_id AS VARCHAR), COALESCE(lot_shares, shares) FROM investment_transaction_lots WHERE lot_id IN (` + sb.String() + `)`
	rows, err := r.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("failed to query junctions: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var idStr string
		var shares types.Quantity
		if err := rows.Scan(&idStr, &shares); err != nil {
			return nil, fmt.Errorf("failed to scan junction row: %w", err)
		}
		id, err := types.ParseID(idStr)
		if err != nil {
			return nil, fmt.Errorf("failed to parse lot id %q: %w", idStr, err)
		}
		existing := result[id]
		result[id] = existing.Add(shares)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating junctions: %w", err)
	}
	return result, nil
}

// CountByAccount returns the number of junction rows whose lot belongs to the
// given account. Junctions store only lot_id, so it joins through
// investment_lots. Used by disable-lots to report how many junctions a teardown
// would remove before --confirm.
func (r *TransactionLotRepository) CountByAccount(ctx context.Context, accountID types.ID) (int, error) {
	var count int
	err := r.q().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM investment_transaction_lots
		WHERE lot_id IN (
			SELECT id FROM investment_lots WHERE account_id = CAST(? AS UUID)
		)`, accountID.String()).Scan(&count)
	if err != nil {
		return 0, fmt.Errorf("failed to count junctions for account: %w", err)
	}
	return count, nil
}

// DeleteByAccount removes every junction row whose lot belongs to the given
// account and returns the number of rows deleted. Because junctions carry only
// lot_id, it deletes via a subquery against investment_lots, so it MUST run
// while the account's lots still exist (before LotRepository.DeleteByAccount).
func (r *TransactionLotRepository) DeleteByAccount(ctx context.Context, accountID types.ID) (int, error) {
	res, err := r.q().ExecContext(ctx, `
		DELETE FROM investment_transaction_lots
		WHERE lot_id IN (
			SELECT id FROM investment_lots WHERE account_id = CAST(? AS UUID)
		)`, accountID.String())
	if err != nil {
		return 0, fmt.Errorf("failed to delete junctions for account: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("failed to check rows affected: %w", err)
	}
	return int(n), nil
}

// GetByTransaction retrieves all lot allocations for a given transaction.
func (r *TransactionLotRepository) GetByTransaction(ctx context.Context, transactionID types.ID) ([]*TransactionLot, error) {
	query := `
		SELECT ` + transactionLotColumns + `
		FROM investment_transaction_lots
		WHERE transaction_id = CAST(? AS UUID)
		ORDER BY created_at ASC
	`
	rows, err := r.q().QueryContext(ctx, query, transactionID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to get transaction lots: %w", err)
	}
	defer rows.Close()

	results := make([]*TransactionLot, 0)
	for rows.Next() {
		tl, err := scanTransactionLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan transaction lot: %w", err)
		}
		results = append(results, tl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating transaction lots: %w", err)
	}
	return results, nil
}

// ListByAccount returns the junctions of every transaction of an account,
// oldest first: GetByTransaction for all of them in one read.
func (r *TransactionLotRepository) ListByAccount(ctx context.Context, accountID types.ID) ([]*TransactionLot, error) {
	rows, err := r.q().QueryContext(ctx, `
		SELECT `+transactionLotColumns+`
		FROM investment_transaction_lots
		WHERE transaction_id IN (SELECT id FROM investment_transactions WHERE account_id = CAST(? AS UUID))
		ORDER BY created_at ASC`, accountID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to list junctions of account %s: %w", accountID, err)
	}
	defer rows.Close()

	results := make([]*TransactionLot, 0)
	for rows.Next() {
		tl, err := scanTransactionLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan junction of account %s: %w", accountID, err)
		}
		results = append(results, tl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating junctions of account %s: %w", accountID, err)
	}
	return results, nil
}

// ListByLot returns every junction that took shares from the lot, oldest
// first.
func (r *TransactionLotRepository) ListByLot(ctx context.Context, lotID types.ID) ([]*TransactionLot, error) {
	rows, err := r.q().QueryContext(ctx, `
		SELECT `+transactionLotColumns+`
		FROM investment_transaction_lots
		WHERE lot_id = CAST(? AS UUID)
		ORDER BY created_at ASC`, lotID.String())
	if err != nil {
		return nil, fmt.Errorf("failed to list junctions of lot %s: %w", lotID, err)
	}
	defer rows.Close()

	results := make([]*TransactionLot, 0)
	for rows.Next() {
		tl, err := scanTransactionLot(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan junction of lot %s: %w", lotID, err)
		}
		results = append(results, tl)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating junctions of lot %s: %w", lotID, err)
	}
	return results, nil
}

// UpdateCostPerShare updates only the cost_per_share of a junction. A lot
// whose cost moves because the share transfer that opened it got a new basis
// gives each junction on it the same move (HIGH-46).
func (r *TransactionLotRepository) UpdateCostPerShare(ctx context.Context, id types.ID, cost types.Money) error {
	res, err := r.q().ExecContext(ctx, `
		UPDATE investment_transaction_lots SET cost_per_share = ?
		WHERE id = CAST(? AS UUID)`, cost.String(), id.String())
	if err != nil {
		return fmt.Errorf("failed to update junction cost: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("junction %s not found", id)
	}
	return nil
}

// UpdateCreatedAt updates only the created_at of a junction (LastTakenAt).
func (r *TransactionLotRepository) UpdateCreatedAt(ctx context.Context, id types.ID, at types.Timestamp) error {
	res, err := r.q().ExecContext(ctx, `
		UPDATE investment_transaction_lots SET created_at = ?
		WHERE id = CAST(? AS UUID)`, at.Time(), id.String())
	if err != nil {
		return fmt.Errorf("failed to update junction created_at: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("failed to check rows affected: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("junction %s not found", id)
	}
	return nil
}

// LastTakenAt returns when the newest junction on the lot was written. ok is
// false when the lot has no junction. A closed lot closed when its newest
// junction took its last shares: only an open lot gets a new junction, and a
// lot that opens again loses the junction whose reversal opened it. An edit of
// the row that opened the lot can close it too, and gives the newest junction
// the time of the edit (replayOntoLot).
func (r *TransactionLotRepository) LastTakenAt(ctx context.Context, lotID types.ID) (at types.Timestamp, ok bool, err error) {
	var last types.NullableTimestamp
	if err := r.q().QueryRowContext(ctx, `
		SELECT max(created_at) FROM investment_transaction_lots
		WHERE lot_id = CAST(? AS UUID)`, lotID.String()).Scan(&last); err != nil {
		return types.ZeroTimestamp, false, fmt.Errorf("failed to read the newest junction of lot %s: %w", lotID, err)
	}
	return last.Timestamp, last.Valid, nil
}

// FirstTakenAfter returns the first row dated after date that took shares
// from a lot of the security that was open on date: bought, and opened by a
// row dated, on or before it, also when the lot is closed now. A split dated
// date cannot change such a lot (SplitBeforeLaterRowError). ok is false when
// there is no such row.
func (r *TransactionLotRepository) FirstTakenAfter(ctx context.Context, securityID types.ID, date types.Date) (txnType TransactionType, txnDate types.Date, ok bool, err error) {
	err = r.q().QueryRowContext(ctx, `
		SELECT t.transaction_type, t.date
		FROM investment_transaction_lots j
		JOIN investment_lots l ON l.id = j.lot_id
		JOIN investment_transactions t ON t.id = j.transaction_id
		WHERE l.security_id = CAST(? AS UUID)
		  AND l.purchase_date <= ?
		  AND l.source_transaction_id NOT IN (SELECT id FROM investment_transactions WHERE date > ?)
		  AND t.date > ?
		ORDER BY t.date ASC, t.created_at ASC
		LIMIT 1`, securityID.String(), date.Time(), date.Time(), date.Time()).Scan(&txnType, &txnDate)
	if errors.Is(err, sql.ErrNoRows) {
		return "", types.Date{}, false, nil
	}
	if err != nil {
		return "", types.Date{}, false, fmt.Errorf("failed to find a row after %s on the lots of security %s: %w", date, securityID, err)
	}
	return txnType, txnDate, true, nil
}

// RewriteLotShares replaces the lot_shares of every junction on the lot with
// what rewrite makes of them: one count for each one it gets, in the same
// order (oldest junction first). A split uses it to scale them in step with
// the lot's shares and original_shares (scaleLot), so that a reversal of an
// earlier sell gives the lot back its shares in the lot's units. shares and
// cost_per_share stay in the units of the transaction.
func (r *TransactionLotRepository) RewriteLotShares(ctx context.Context, lotID types.ID, rewrite func(taken []types.Quantity) []types.Quantity) error {
	rows, err := r.q().QueryContext(ctx, `
		SELECT CAST(id AS VARCHAR), COALESCE(lot_shares, shares)
		FROM investment_transaction_lots
		WHERE lot_id = CAST(? AS UUID)
		ORDER BY created_at, id`, lotID.String())
	if err != nil {
		return fmt.Errorf("failed to list junctions of lot %s: %w", lotID, err)
	}
	var ids []string
	var taken []types.Quantity
	for rows.Next() {
		var id string
		var shares types.Quantity
		if err := rows.Scan(&id, &shares); err != nil {
			_ = rows.Close()
			return fmt.Errorf("failed to scan junction of lot %s: %w", lotID, err)
		}
		ids = append(ids, id)
		taken = append(taken, shares)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("error iterating junctions of lot %s: %w", lotID, err)
	}
	// Read every row before the first write: the statements share one
	// connection inside a transaction.
	if err := rows.Close(); err != nil {
		return fmt.Errorf("failed to close junctions of lot %s: %w", lotID, err)
	}
	for i, shares := range rewrite(taken) {
		if _, err := r.q().ExecContext(ctx, `
			UPDATE investment_transaction_lots SET lot_shares = ?
			WHERE id = CAST(? AS UUID)`, shares.String(), ids[i]); err != nil {
			return fmt.Errorf("failed to update junction %s: %w", ids[i], err)
		}
	}
	return nil
}
