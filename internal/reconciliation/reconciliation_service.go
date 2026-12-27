package reconciliation

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/wiring"
)

// Status holds the reconciliation state for an account. Progress is set only
// when ActiveSession is set.
type Status struct {
	ActiveSession        *Session
	LastCompletedSession *Session
	CandidateCount       int
	Progress             Progress
}

// Service provides business logic for reconciliation operations.
type Service struct {
	reconRepo   *Repository
	txnRepo     *transaction.Repository
	accountRepo *account.Repository
	// txnSvc and transferSvc write the cleared status of one row, with the
	// rules of the register's cleared toggle (MarkCleared, UnmarkCleared).
	txnSvc      *transaction.Service
	transferSvc *transfer.Service
	db          *db.DB
	tx          db.Queryer // nil outside a transaction
}

// InTx returns a copy of the service bound to tx, with every repository field
// rebound to the same transaction so all writes join one atomic unit. The
// original service is unchanged and remains safe for non-transactional use.
func (s *Service) InTx(tx db.Queryer) *Service {
	c := *s
	c.tx = tx
	c.reconRepo = s.reconRepo.WithTx(tx)
	c.txnRepo = s.txnRepo.WithTx(tx)
	c.accountRepo = s.accountRepo.WithTx(tx)
	c.txnSvc = s.txnSvc.InTx(tx)
	c.transferSvc = s.transferSvc.InTx(tx)
	return &c
}

// q returns the active Queryer for ad-hoc service-level SQL: the bound
// transaction if any, else the live connection. A bound service must not
// query the pool directly — a pool read would miss the transaction's own
// uncommitted writes, and a pool write would escape its atomicity.
func (s *Service) q() db.Queryer {
	if s.tx != nil {
		return s.tx
	}
	return s.db.Conn()
}

// runInTx begins a new transaction if the service is unbound, or joins the
// already-bound transaction. This is what makes service methods composable
// without savepoints: an outer flow binds once, inner calls join. A bound
// service must never reach db.WithTx (nesting would deadlock the mutex).
func (s *Service) runInTx(ctx context.Context, fn func(b *Service) error) error {
	if s.tx != nil {
		return fn(s) // already bound — join the caller's tx
	}
	return s.db.WithTx(ctx, func(tx db.Queryer) error {
		return fn(s.InTx(tx))
	})
}

// NewService creates a new Service. Every argument is required, and NewService
// panics when one is nil (wiring.Require).
func NewService(
	reconRepo *Repository,
	txnRepo *transaction.Repository,
	accountRepo *account.Repository,
	txnSvc *transaction.Service,
	transferSvc *transfer.Service,
	database *db.DB,
) *Service {
	wiring.Require("reconciliation.NewService", map[string]any{
		"reconRepo":   reconRepo,
		"txnRepo":     txnRepo,
		"accountRepo": accountRepo,
		"txnSvc":      txnSvc,
		"transferSvc": transferSvc,
		"database":    database,
	})
	return &Service{
		reconRepo:   reconRepo,
		txnRepo:     txnRepo,
		accountRepo: accountRepo,
		txnSvc:      txnSvc,
		transferSvc: transferSvc,
		db:          database,
	}
}

// StartReconciliation creates a new reconciliation session for an account.
// If an in-progress session already exists, it is replaced.
// Validates that the account exists, is active, and the statement date is not in the future.
//
// Each check runs before the replace, and the replace and the insert run in
// one transaction, so a refused start (a check, or an insert that the file
// refuses) keeps the session that was in progress. The replace removes every
// session in progress of the account (see Repository.GetActiveByAccountID).
func (s *Service) StartReconciliation(ctx context.Context, accountID types.ID, statementDate types.Date, statementBalance types.Money) (*Session, error) {
	session := NewSession(accountID, statementDate, statementBalance)
	err := s.runInTx(ctx, func(b *Service) error {
		acct, err := b.accountRepo.GetByID(ctx, accountID)
		if err != nil {
			return err
		}
		if err := checkReconcilable(acct); err != nil {
			return err
		}
		if statementDate.After(types.Today()) {
			return &StatementDateFutureError{}
		}
		if errs := session.Validate(); errs.HasErrors() {
			return &types.ServiceValidationError{Errors: errs}
		}

		if _, err := b.reconRepo.DeleteInProgressByAccountID(ctx, accountID); err != nil {
			return fmt.Errorf("failed to replace existing session: %w", err)
		}
		if err := b.reconRepo.Create(ctx, session); err != nil {
			return fmt.Errorf("failed to create reconciliation session: %w", err)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return session, nil
}

// GetCandidateTransactions returns all unreconciled transactions for an account
// dated on or before the statement date. These are transactions with status
// "uncleared" or "cleared" (not reconciled or void).
func (s *Service) GetCandidateTransactions(ctx context.Context, accountID types.ID, statementDate types.Date) ([]*transaction.Transaction, error) {
	query := `
		SELECT id, account_id, date, amount, payee_id, category_id,
			memo, check_number, status, transfer_id, transfer_account_id,
			created_at, updated_at
		FROM transactions
		WHERE account_id = CAST(? AS UUID)
			AND date <= ?
			AND status IN ('uncleared', 'cleared')
		ORDER BY date ASC, created_at ASC
	`

	rows, err := s.q().QueryContext(ctx, query, accountID.String(), statementDate.Time())
	if err != nil {
		return nil, fmt.Errorf("failed to query candidate transactions: %w", err)
	}
	defer rows.Close()

	var transactions []*transaction.Transaction
	for rows.Next() {
		txn := &transaction.Transaction{}
		err := rows.Scan(
			&txn.ID,
			&txn.AccountID,
			&txn.Date,
			&txn.Amount,
			&txn.PayeeID,
			&txn.CategoryID,
			&txn.Memo,
			&txn.CheckNumber,
			&txn.Status,
			&txn.TransferID,
			&txn.TransferAccountID,
			&txn.CreatedAt,
			&txn.UpdatedAt,
		)
		if err != nil {
			return nil, fmt.Errorf("failed to scan candidate transaction: %w", err)
		}
		transactions = append(transactions, txn)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating candidate transactions: %w", err)
	}

	return transactions, nil
}

// checkReconcilable refuses an account that reconcile cannot change. Start
// and finish run it, so a session that a start accepted cannot finish on an
// account that was closed (or changed type) while it was open.
func checkReconcilable(acct *account.Account) error {
	// Reconcile reads only the register ledger.
	if acct.Type.IsInvestmentType() {
		return &InvestmentAccountError{AccountID: acct.ID.String()}
	}
	// A closed account is frozen: a finish would change the status of its rows.
	if !acct.Active {
		return &account.AccountClosedError{ID: acct.ID.String()}
	}
	return nil
}

// checkedRows reads the rows that the user checked and refuses one that the
// session cannot reconcile. It returns each row that a finish marks
// reconciled, once, in the order of the list. The rules are those of
// sessionRows, with a reconciled row skipped (the reconciled sum counts it).
func (s *Service) checkedRows(ctx context.Context, accountID types.ID, session *Session, ids []types.ID) ([]*transaction.Transaction, error) {
	rows, _, err := s.sessionRows(ctx, accountID, session, ids, false)
	return rows, err
}

// sessionRows reads the rows of a list and refuses one that the session
// cannot reconcile. It returns the rows that are not reconciled and the rows
// that are, each once, in the order of the list. The rules, for each row in
// the order of the list, are:
//
//   - a row that is not on file: dberrors.NotFoundError;
//   - a row of another account: RowInOtherAccountError;
//   - a row that is already reconciled: transaction.IsReconciledError when
//     refuseReconciled is set, else it goes in the second list;
//   - a void row: transaction.IsVoidError;
//   - a row dated after the statement date: RowAfterStatementError.
//
// These are the rules of GetCandidateTransactions, so every row that the
// session offers passes, and no other row does. A row given twice counts once.
func (s *Service) sessionRows(ctx context.Context, accountID types.ID, session *Session, ids []types.ID, refuseReconciled bool) (open, reconciled []*transaction.Transaction, err error) {
	// One read for the whole list: the TUI sums the checked rows again on each
	// check mark.
	found, err := s.txnRepo.ListByIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[types.ID]*transaction.Transaction, len(found))
	for _, txn := range found {
		byID[txn.ID] = txn
	}

	seen := make(map[types.ID]bool, len(ids))
	for _, id := range ids {
		txn, ok := byID[id]
		if !ok {
			return nil, nil, &dberrors.NotFoundError{Entity: "transaction", ID: id.String()}
		}
		if txn.AccountID != accountID {
			return nil, nil, &RowInOtherAccountError{TxnID: id.String(), AccountID: accountID.String()}
		}
		if txn.IsReconciled() {
			if refuseReconciled {
				return nil, nil, &transaction.IsReconciledError{ID: id.String()}
			}
			if !seen[txn.ID] {
				seen[txn.ID] = true
				reconciled = append(reconciled, txn)
			}
			continue
		}
		if txn.IsVoid() {
			return nil, nil, &transaction.IsVoidError{ID: id.String()}
		}
		if txn.Date.After(session.StatementDate) {
			return nil, nil, &RowAfterStatementError{TxnID: id.String(), Date: txn.Date, StatementDate: session.StatementDate}
		}
		if seen[txn.ID] {
			continue
		}
		seen[txn.ID] = true
		open = append(open, txn)
	}
	return open, reconciled, nil
}

// clearedTotal is opening_balance + sum(reconciled rows) + sum(rows), where
// rows are the checked rows that checkedRows returned.
func (s *Service) clearedTotal(ctx context.Context, acct *account.Account, rows []*transaction.Transaction) (types.Money, error) {
	var reconciledSum types.Money
	err := s.q().QueryRowContext(ctx,
		`SELECT COALESCE(SUM(amount), 0) FROM transactions
		 WHERE account_id = CAST(? AS UUID) AND status = 'reconciled'`,
		acct.ID.String(),
	).Scan(&reconciledSum)
	if err != nil {
		return types.ZeroMoney, fmt.Errorf("failed to sum reconciled transactions: %w", err)
	}

	total := acct.OpeningBalance.Add(reconciledSum)
	for _, txn := range rows {
		total = total.Add(txn.Amount)
	}
	return total, nil
}

// CalculateClearedTotal computes the cleared total for reconciliation:
// opening_balance + sum(reconciled transactions) + sum(checked transactions).
// The checkedIDs are transaction IDs currently checked by the user. A checked
// row must be one that the account's active session can reconcile (see
// checkedRows), so checked rows need an active session (NoActiveError). With
// no checked row, no session is needed. A closed account still gives a total:
// this is a read.
func (s *Service) CalculateClearedTotal(ctx context.Context, accountID types.ID, checkedIDs []types.ID) (types.Money, error) {
	acct, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return types.ZeroMoney, err
	}

	var rows []*transaction.Transaction
	if len(checkedIDs) > 0 {
		session, err := s.reconRepo.GetActiveByAccountID(ctx, accountID)
		if err != nil {
			return types.ZeroMoney, fmt.Errorf("failed to get active session: %w", err)
		}
		if session == nil {
			return types.ZeroMoney, &NoActiveError{AccountID: accountID.String()}
		}
		rows, err = s.checkedRows(ctx, accountID, session, checkedIDs)
		if err != nil {
			return types.ZeroMoney, err
		}
	}

	return s.clearedTotal(ctx, acct, rows)
}

// FinishReconciliation completes the active reconciliation session for an account.
// All specified transaction IDs are marked as reconciled.
// The difference must be $0.00 unless force is true.
//
// It refuses a closed account and an investment account (checkReconcilable),
// and a checked row that the session cannot reconcile (checkedRows): a row
// of another account, a void row, a row after the statement date or a row
// not on file. A refusal writes nothing.
func (s *Service) FinishReconciliation(ctx context.Context, accountID types.ID, transactionIDs []types.ID, force bool) error {
	_, err := s.FinishReconciliationUndoable(ctx, accountID, transactionIDs, force)
	return err
}

// Finished is what a finish changed: the session that it completed, and the
// status that each row had before the finish reconciled it. UndoFinish takes
// both.
type Finished struct {
	SessionID        types.ID
	PreviousStatuses map[types.ID]transaction.Status
}

// FinishReconciliationUndoable is FinishReconciliation, and it also returns
// what the finish changed, for its undo. It reads both in the transaction of
// the finish, so they are the session and the rows that the finish changed. A
// row that was already reconciled is not in PreviousStatuses: the finish did
// not change it.
func (s *Service) FinishReconciliationUndoable(ctx context.Context, accountID types.ID, transactionIDs []types.ID, force bool) (*Finished, error) {
	return s.finish(ctx, accountID, types.NilID, transactionIDs, force)
}

// RedoFinish is FinishReconciliationUndoable for the redo of a finish. The
// undo of the finish reopened sessionID, and the redo finishes only that
// session: when the active session of the account is another one, or there
// is none (the user cancelled the reopened session), it refuses with
// SessionNotActiveError and writes nothing. The check reads the active
// session in the transaction of the finish.
func (s *Service) RedoFinish(ctx context.Context, sessionID, accountID types.ID, transactionIDs []types.ID, force bool) (*Finished, error) {
	return s.finish(ctx, accountID, sessionID, transactionIDs, force)
}

// finish is FinishReconciliationUndoable; with a sessionID that is not NilID
// it is RedoFinish.
func (s *Service) finish(ctx context.Context, accountID, sessionID types.ID, transactionIDs []types.ID, force bool) (*Finished, error) {
	var done *Finished
	// The reads, the checks and the writes run in one transaction, so the rows
	// that are marked are the rows that were checked, and the session that is
	// completed is the session whose balance was compared. A mid-loop failure
	// cannot leave some transactions reconciled with the session still open.
	err := s.runInTx(ctx, func(b *Service) error {
		session, err := b.reconRepo.GetActiveByAccountID(ctx, accountID)
		if err != nil {
			return fmt.Errorf("failed to get active session: %w", err)
		}
		if sessionID != types.NilID && (session == nil || session.ID != sessionID) {
			notActive := &SessionNotActiveError{AccountID: accountID.String(), SessionID: sessionID.String()}
			if session != nil {
				notActive.ActiveSessionID = session.ID.String()
			}
			return notActive
		}
		if session == nil {
			return &NoActiveError{AccountID: accountID.String()}
		}

		acct, err := b.accountRepo.GetByID(ctx, accountID)
		if err != nil {
			return err
		}
		if err := checkReconcilable(acct); err != nil {
			return err
		}

		rows, err := b.checkedRows(ctx, accountID, session, transactionIDs)
		if err != nil {
			return err
		}

		clearedTotal, err := b.clearedTotal(ctx, acct, rows)
		if err != nil {
			return err
		}
		difference := session.StatementBalance.Sub(clearedTotal)
		if !difference.IsZero() && !force {
			return &DifferenceError{Difference: difference}
		}

		prev := make(map[types.ID]transaction.Status, len(rows))
		for _, txn := range rows {
			prev[txn.ID] = txn.Status
			// Status-only change: use the narrow in-place UpdateStatus so DuckDB
			// does not rewrite the row. The full-row Update turns into an internal
			// DELETE+INSERT (an indexed/FK column is in the SET) which aborts if any
			// secondary ART index for the row is desynced on disk — the DuckDB
			// storage bug that broke reconcile-finish on a transfer whose transfer_id
			// index entry could not be deleted. See transaction.Repository.UpdateStatus
			// and migration 030.
			if err := b.txnRepo.UpdateStatus(ctx, txn.ID, transaction.StatusReconciled); err != nil {
				return fmt.Errorf("failed to reconcile transaction %s: %w", txn.ID.String(), err)
			}
		}

		// Complete the session with a narrow in-place status update (see the
		// UpdateStatus calls above) so the session row is not rewritten either —
		// reconciliation_sessions carries the same desync-prone indexes.
		completedAt := types.NullableTimestamp{Timestamp: types.Now(), Valid: true}
		if err := b.reconRepo.UpdateStatus(ctx, session.ID, SessionStatusCompleted, completedAt); err != nil {
			return fmt.Errorf("failed to complete reconciliation session: %w", err)
		}
		// A file that the reopen of a finish left with two sessions in progress
		// (before MED-12) still holds an older one. Remove it, as a start and a
		// cancel do, so that no session stays in progress after the finish and
		// the undo of the finish can reopen this session.
		if _, err := b.reconRepo.DeleteInProgressByAccountID(ctx, accountID); err != nil {
			return fmt.Errorf("failed to remove an older reconciliation session in progress: %w", err)
		}

		done = &Finished{SessionID: session.ID, PreviousStatuses: prev}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return done, nil
}

// CancelReconciliation cancels the active reconciliation session for an account.
// No transactions are modified. It removes every session in progress of the
// account (see Repository.GetActiveByAccountID), in one transaction with the
// read that finds one.
func (s *Service) CancelReconciliation(ctx context.Context, accountID types.ID) error {
	return s.runInTx(ctx, func(b *Service) error {
		session, err := b.reconRepo.GetActiveByAccountID(ctx, accountID)
		if err != nil {
			return fmt.Errorf("failed to get active session: %w", err)
		}
		if session == nil {
			return &NoActiveError{AccountID: accountID.String()}
		}

		if _, err := b.reconRepo.DeleteInProgressByAccountID(ctx, accountID); err != nil {
			return fmt.Errorf("failed to cancel reconciliation session: %w", err)
		}
		return nil
	})
}

// GetReconciliationStatus returns the reconciliation state for an account,
// including any active session and the last completed session. With an
// active session it also gives the session's Progress: the cleared rows that
// it offers and their total against the statement balance.
func (s *Service) GetReconciliationStatus(ctx context.Context, accountID types.ID) (*Status, error) {
	activeSession, err := s.reconRepo.GetActiveByAccountID(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get active session: %w", err)
	}

	lastCompleted, err := s.reconRepo.GetLastCompletedByAccountID(ctx, accountID)
	if err != nil {
		return nil, fmt.Errorf("failed to get last completed session: %w", err)
	}

	status := &Status{
		ActiveSession:        activeSession,
		LastCompletedSession: lastCompleted,
	}
	if activeSession != nil {
		candidates, err := s.GetCandidateTransactions(ctx, accountID, activeSession.StatementDate)
		if err != nil {
			return nil, fmt.Errorf("failed to count candidate transactions: %w", err)
		}
		status.CandidateCount = len(candidates)

		acct, err := s.accountRepo.GetByID(ctx, accountID)
		if err != nil {
			return nil, err
		}
		status.Progress, err = s.progressOf(ctx, acct, activeSession, onlyCleared(candidates))
		if err != nil {
			return nil, err
		}
	}
	return status, nil
}

// GetActiveSession returns the active reconciliation session for an account, or nil if none.
func (s *Service) GetActiveSession(ctx context.Context, accountID types.ID) (*Session, error) {
	return s.reconRepo.GetActiveByAccountID(ctx, accountID)
}

// GetLastCompletedSession returns the most recently completed reconciliation session for an account.
func (s *Service) GetLastCompletedSession(ctx context.Context, accountID types.ID) (*Session, error) {
	return s.reconRepo.GetLastCompletedByAccountID(ctx, accountID)
}

// ReopenSession reverts a completed reconciliation session back to in_progress.
// Used by the undo system to reverse a FinishReconciliation operation.
//
// A reopen makes a session in progress, so it has the rules of a start: it
// refuses an account that a start refuses (checkReconcilable), and it
// refuses while another session of the account is in progress
// (SessionInProgressError), because an account has at most one. It does not
// replace that session as a start does: the undo of a finish must not remove
// a session that the user started after the finish. The reads and the write
// run in one transaction.
func (s *Service) ReopenSession(ctx context.Context, sessionID types.ID) error {
	return s.runInTx(ctx, func(b *Service) error {
		session, err := b.reconRepo.GetByID(ctx, sessionID)
		if err != nil {
			return fmt.Errorf("failed to get reconciliation session: %w", err)
		}

		if !session.IsCompleted() {
			return fmt.Errorf("session %s is not completed; cannot reopen", sessionID.String())
		}

		acct, err := b.accountRepo.GetByID(ctx, session.AccountID)
		if err != nil {
			return err
		}
		if err := checkReconcilable(acct); err != nil {
			return err
		}

		active, err := b.reconRepo.GetActiveByAccountID(ctx, session.AccountID)
		if err != nil {
			return fmt.Errorf("failed to get active session: %w", err)
		}
		if active != nil {
			return &SessionInProgressError{AccountID: session.AccountID.String(), SessionID: active.ID.String()}
		}

		// Narrow in-place status update (see FinishReconciliation): clears the
		// completed_at and moves the session back to in_progress without rewriting
		// the row.
		return b.reconRepo.UpdateStatus(ctx, sessionID, SessionStatusInProgress, types.NullableTimestamp{})
	})
}

// restoreTransactionStatuses restores transactions to their previous statuses,
// for UndoFinish, which runs it after the reopen and its checks. Only
// reconciled transactions can be restored. The whole restore commits in one
// transaction (it joins the transaction of UndoFinish).
func (s *Service) restoreTransactionStatuses(ctx context.Context, statuses map[types.ID]transaction.Status) error {
	return s.runInTx(ctx, func(b *Service) error {
		for txnID, prevStatus := range statuses {
			txn, err := b.txnRepo.GetByID(ctx, txnID)
			if err != nil {
				return fmt.Errorf("failed to get transaction %s: %w", txnID.String(), err)
			}

			if !txn.IsReconciled() {
				continue
			}

			// Status-only change: narrow in-place update (see FinishReconciliation).
			if err := b.txnRepo.UpdateStatus(ctx, txnID, prevStatus); err != nil {
				return fmt.Errorf("failed to restore transaction %s status: %w", txnID.String(), err)
			}
		}

		return nil
	})
}

// UndoFinish reverses a completed FinishReconciliation atomically: the
// transactions' previous statuses and the session reopen commit in one
// transaction, so a mid-failure cannot leave statuses restored while the
// session stays completed (or vice versa). Counterpart of the atomic
// FinishReconciliation; used by the undo system. The reopen runs first, so
// its refusals (ReopenSession) come before a write.
func (s *Service) UndoFinish(ctx context.Context, sessionID types.ID, statuses map[types.ID]transaction.Status) error {
	return s.runInTx(ctx, func(b *Service) error {
		if err := b.ReopenSession(ctx, sessionID); err != nil {
			return err
		}
		return b.restoreTransactionStatuses(ctx, statuses)
	})
}
