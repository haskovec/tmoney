package reconciliation

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// The CLI reconciles with the cleared status of the rows: `reconcile mark`
// sets a row cleared (MarkCleared), `reconcile unmark` sets it back to
// uncleared (UnmarkCleared), and `reconcile finish` reconciles the cleared
// rows that the session offers (FinishCleared). The status is the row's own,
// so a mark is kept between commands, and the registers show it. The TUI keeps
// its check marks in memory and gives them to FinishReconciliation.

// Progress is how far an active session is.
type Progress struct {
	// ClearedCount is the number of cleared rows that the session offers
	// (the candidates that are cleared).
	ClearedCount int
	// ClearedTotal is the opening balance + the reconciled rows + the
	// ClearedCount rows.
	ClearedTotal types.Money
	// Difference is the statement balance − ClearedTotal. A finish without
	// force needs it to be zero.
	Difference types.Money
}

// MarkResult is the outcome of MarkCleared and UnmarkCleared. A row given
// more than once counts once.
type MarkResult struct {
	// Changed is the number of rows whose status the call changed.
	Changed int
	// Unchanged is the number of rows that already had the status.
	Unchanged int
	// Reconciled is the number of reconciled rows that MarkCleared left as
	// they are. The cleared total counts them already. UnmarkCleared refuses
	// a reconciled row, so it is always 0 there.
	Reconciled int
	// Progress is the session after the call.
	Progress Progress
}

// MarkCleared sets each row to cleared, for the active session of the
// account. The rows must be rows that the session can reconcile, as for
// FinishReconciliation (sessionRows): a row not on file, a row of another
// account, a void row or a row dated after the statement date is refused. A
// reconciled row is left as it is, and a cleared row stays cleared. It
// refuses an account with no active session (NoActiveError), and a closed
// account or an investment account (checkReconcilable).
//
// Each status is written with the rules of the register's cleared toggle
// (writeCleared). All the rows are written in one transaction, so a refusal
// writes nothing.
func (s *Service) MarkCleared(ctx context.Context, accountID types.ID, ids []types.ID) (*MarkResult, error) {
	return s.mark(ctx, accountID, ids, transaction.StatusCleared)
}

// UnmarkCleared sets each cleared row back to uncleared, for the active
// session of the account. It has the rules of MarkCleared, but it refuses a
// reconciled row (transaction.IsReconciledError): a finished reconciliation
// is not undone here. An uncleared row stays uncleared.
func (s *Service) UnmarkCleared(ctx context.Context, accountID types.ID, ids []types.ID) (*MarkResult, error) {
	return s.mark(ctx, accountID, ids, transaction.StatusUncleared)
}

func (s *Service) mark(ctx context.Context, accountID types.ID, ids []types.ID, status transaction.Status) (*MarkResult, error) {
	var res *MarkResult
	err := s.runInTx(ctx, func(b *Service) error {
		session, acct, err := b.activeSession(ctx, accountID)
		if err != nil {
			return err
		}
		refuseReconciled := status == transaction.StatusUncleared
		rows, reconciled, err := b.sessionRows(ctx, accountID, session, ids, refuseReconciled)
		if err != nil {
			return err
		}

		r := &MarkResult{Reconciled: len(reconciled)}
		for _, txn := range rows {
			if txn.Status == status {
				r.Unchanged++
				continue
			}
			if err := b.writeCleared(ctx, txn, status); err != nil {
				return err
			}
			r.Changed++
		}

		r.Progress, err = b.progress(ctx, acct, session)
		if err != nil {
			return err
		}
		res = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// writeCleared writes the cleared or uncleared status of one row, through the
// path of the register's cleared toggle, so every rule of that toggle
// applies. A leg of a transfer, and the counterpart of a split's transfer
// line, go through transfer.Service.SetLegStatus, which writes the one leg
// and refuses a transfer with a void leg. Any other row goes through
// transaction.Service, which writes only the status column. Both refuse a
// void row, a reconciled row and a row of a closed account.
func (s *Service) writeCleared(ctx context.Context, txn *transaction.Transaction, status transaction.Status) error {
	if txn.IsTransfer() {
		_, err := s.transferSvc.SetLegStatus(ctx, txn.ID, status)
		return err
	}
	if status == transaction.StatusCleared {
		return s.txnSvc.ClearTransaction(ctx, txn.ID)
	}
	return s.txnSvc.MarkTransactionUncleared(ctx, txn.ID)
}

// FinishCleared finishes the active session of the account with the rows
// that are marked cleared: each cleared row that the session offers is
// reconciled, and the uncleared rows stay uncleared. The cleared total must
// match the statement balance unless force is true (DifferenceError). It has
// the refusals of FinishReconciliation, and it runs in one transaction, so
// the rows that it reconciles are the rows that were cleared when it read
// them. It returns the session as the finish left it (completed, with its
// CompletedAt) and the number of rows that it reconciled.
func (s *Service) FinishCleared(ctx context.Context, accountID types.ID, force bool) (*Session, int, error) {
	var (
		session    *Session
		reconciled int
	)
	err := s.runInTx(ctx, func(b *Service) error {
		sess, err := b.reconRepo.GetActiveByAccountID(ctx, accountID)
		if err != nil {
			return fmt.Errorf("failed to get active session: %w", err)
		}
		if sess == nil {
			return &NoActiveError{AccountID: accountID.String()}
		}
		cleared, err := b.clearedCandidates(ctx, accountID, sess.StatementDate)
		if err != nil {
			return err
		}
		ids := make([]types.ID, len(cleared))
		for i, txn := range cleared {
			ids[i] = txn.ID
		}
		if err := b.FinishReconciliation(ctx, accountID, ids, force); err != nil {
			return err
		}
		// Read the session again: the finish completed it in place.
		done, err := b.reconRepo.GetByID(ctx, sess.ID)
		if err != nil {
			return fmt.Errorf("failed to read the completed session: %w", err)
		}
		session, reconciled = done, len(ids)
		return nil
	})
	if err != nil {
		return nil, 0, err
	}
	return session, reconciled, nil
}

// activeSession reads the active session of the account and the account, and
// refuses an account that reconcile cannot change.
func (s *Service) activeSession(ctx context.Context, accountID types.ID) (*Session, *account.Account, error) {
	session, err := s.reconRepo.GetActiveByAccountID(ctx, accountID)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to get active session: %w", err)
	}
	if session == nil {
		return nil, nil, &NoActiveError{AccountID: accountID.String()}
	}
	acct, err := s.accountRepo.GetByID(ctx, accountID)
	if err != nil {
		return nil, nil, err
	}
	if err := checkReconcilable(acct); err != nil {
		return nil, nil, err
	}
	return session, acct, nil
}

// clearedCandidates gives the cleared rows that the session offers.
func (s *Service) clearedCandidates(ctx context.Context, accountID types.ID, statementDate types.Date) ([]*transaction.Transaction, error) {
	candidates, err := s.GetCandidateTransactions(ctx, accountID, statementDate)
	if err != nil {
		return nil, err
	}
	return onlyCleared(candidates), nil
}

func onlyCleared(rows []*transaction.Transaction) []*transaction.Transaction {
	var cleared []*transaction.Transaction
	for _, txn := range rows {
		if txn.Status == transaction.StatusCleared {
			cleared = append(cleared, txn)
		}
	}
	return cleared
}

// progress gives the Progress of the session from the rows on file.
func (s *Service) progress(ctx context.Context, acct *account.Account, session *Session) (Progress, error) {
	cleared, err := s.clearedCandidates(ctx, acct.ID, session.StatementDate)
	if err != nil {
		return Progress{}, err
	}
	return s.progressOf(ctx, acct, session, cleared)
}

// progressOf gives the Progress of the session with the given cleared rows.
func (s *Service) progressOf(ctx context.Context, acct *account.Account, session *Session, cleared []*transaction.Transaction) (Progress, error) {
	total, err := s.clearedTotal(ctx, acct, cleared)
	if err != nil {
		return Progress{}, err
	}
	return Progress{
		ClearedCount: len(cleared),
		ClearedTotal: total,
		Difference:   session.StatementBalance.Sub(total),
	}, nil
}
