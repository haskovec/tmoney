package scheduled

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Manual posting: turning one due occurrence of a schedule into real ledger rows
// because a person asked for it.
//
// Everything here is an ENTRY POINT in the sense of
// specs/design-service-decomposition.md section 2.3. An entry point opens the
// transaction exactly once, calls participants (post_occurrence.go) on the bound
// copy, and owns the commit boundary — the schedule advance, the payoff check and
// the persist. Participants never open a transaction, so an entry point is the
// only layer that can, and double-opening is structurally impossible.
//
// Auto-post is the other entry point onto the same participants; it lives in
// auto_post.go because its envelope is a loop rather than a single occurrence.

// Post creates a real transaction from a scheduled transaction and advances the schedule.
// If the scheduled transaction has no fixed amount, the provided amount is used.
// If the scheduled transaction has a fixed amount and an amount is provided, it uses the provided amount.
// For multi-line scheduled transactions (with child Splits), the amount override is
// not supported — per-instance amount edits go through the post-time preview dialog.
// Returns the created transaction.
func (s *Service) Post(ctx context.Context, id types.ID, amount *types.Money) (*transaction.Transaction, error) {
	txn, _, err := s.PostReturningSplits(ctx, id, amount)
	return txn, err
}

// PostReturningSplits behaves exactly like Post but also returns the child
// splits it persisted (nil for single-line schedules). The undo command for a
// plain post uses it to capture and replay the exact posted rows on redo:
// loan-shaped schedules recompute interest/principal from the loan's live
// balance, which can change between the original post and a later redo, so a
// redo that re-ran Post would produce different rows. Store-and-replay keeps
// redo deterministic.
func (s *Service) PostReturningSplits(ctx context.Context, id types.ID, amount *types.Money) (*transaction.Transaction, []*transaction.Split, error) {
	out, err := s.postManually(ctx, id, nil, amount)
	return out.txn, out.splits, err
}

// PostWithDate creates a transaction from a scheduled transaction with a specific date.
// Useful when posting a due transaction on a date other than the scheduled next_date.
func (s *Service) PostWithDate(ctx context.Context, id types.ID, date types.Date, amount *types.Money) (*transaction.Transaction, error) {
	out, err := s.postManually(ctx, id, &date, amount)
	return out.txn, err
}

// PostWithDateReturningTransfer behaves exactly like PostWithDate but also
// returns the transfer_id of the pair it posted, or a zero ID when the
// occurrence was not a transfer.
//
// Undo needs the id ITSELF, not a leg to read it off. An
// investment↔investment occurrence puts both legs on the investment ledger and
// so reports no transaction at all — so a caller that recovered the transfer_id
// from the returned row got nothing, skipped its delete, and still rewound the
// schedule. That is a silent double-post, and it is the manual-door twin of the
// auto-post bug fixed alongside this.
func (s *Service) PostWithDateReturningTransfer(ctx context.Context, id types.ID, date types.Date, amount *types.Money) (*transaction.Transaction, types.ID, error) {
	out, err := s.postManually(ctx, id, &date, amount)
	return out.txn, out.transferID, err
}

// postManually is the shared envelope of Post, PostReturningSplits and
// PostWithDate: refuse the schedule if it cannot post, decide this occurrence's
// amount, then write the occurrence and advance the schedule, all inside ONE
// transaction. The posted rows and the next_date advance commit together, so a
// failure to advance rolls the post back rather than leaving a schedule that
// posts again on the next run. The schedule is read in it too: two posts at the
// same time post two occurrences, not the same one twice.
//
// date is nil for the schedule's own next_date, or the caller's chosen date.
func (s *Service) postManually(ctx context.Context, id types.ID, date *types.Date, amount *types.Money) (postedOccurrence, error) {
	var (
		none, out      postedOccurrence
		occurrenceDate types.Date
	)
	if err := s.RunInTx(ctx, func(b *Service) error {
		st, err := b.postable(ctx, id)
		if err != nil {
			return err
		}
		if len(st.Splits) > 0 && amount != nil {
			return fmt.Errorf("amount override is not supported on multi-line scheduled transactions; use the preview dialog to edit per-instance amounts")
		}

		occurrenceDate = st.NextDate
		if date != nil {
			occurrenceDate = *date
		}
		resolved, err := b.manualAmount(ctx, st, amount)
		if err != nil {
			return err
		}

		posted, err := b.postOccurrence(ctx, st, occurrenceDate, resolved)
		if err != nil {
			return err
		}
		out = posted
		return b.advanceAfterPost(ctx, st)
	}); err != nil {
		// A loan already paid off at post time is a terminal state: refuse the post
		// and mark the schedule completed on the spot, so an ad-hoc payoff transfer
		// cannot strand a never-postable due schedule. The transaction above rolled
		// back without writing anything, so this mark stands alone.
		if errors.Is(err, ErrLoanPaidOff) {
			_ = s.completePaidOffLoan(context.WithoutCancel(ctx), id, occurrenceDate)
		}
		return none, err
	}
	return out, nil
}

// postable reads the schedule id for a post, on a bound service. It refuses a
// completed schedule and one that references a closed account (a manual post
// refuses with a clear error and the schedule stays due).
func (s *Service) postable(ctx context.Context, id types.ID) (*Transaction, error) {
	st, err := s.repo.GetByID(ctx, id)
	if err != nil {
		return nil, err
	}
	if st.IsCompleted() {
		return nil, &CompletedError{ID: id.String()}
	}
	if err := s.ensureNoClosedAccounts(ctx, st); err != nil {
		return nil, err
	}
	return st, nil
}

// advanceAfterPost advances st past the occurrence that was just posted and
// writes it, on a bound service. A series that is then complete is written as
// such.
//
// Payoff completion applies on every posting path: a loan-shaped schedule whose
// balance reached zero (or went past it, after an edit in the preview) is
// marked completed here, before the write. finalizeLoanPayoff reads the loan
// balance through the bound accountRepo, so it sees the principal counterpart
// that was just posted. It is a no-op for any schedule that is not loan-shaped.
func (s *Service) advanceAfterPost(ctx context.Context, st *Transaction) error {
	st.AdvanceSchedule()
	if err := s.finalizeLoanPayoff(ctx, st); err != nil {
		return fmt.Errorf("failed to finalize loan payoff: %w", err)
	}
	return s.repo.Update(ctx, st)
}

// completePaidOffLoan marks the loan schedule id completed when the loan owes
// nothing on date. It runs after the refusal of a post (ErrLoanPaidOff) has
// rolled back, so it reads the schedule and the balance again, in the
// transaction that writes the mark.
func (s *Service) completePaidOffLoan(ctx context.Context, id types.ID, date types.Date) error {
	return s.RunInTx(ctx, func(b *Service) error {
		st, err := b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if st.IsCompleted() {
			return nil
		}
		if _, err := b.ComputeLoanSplits(ctx, st, date); !errors.Is(err, ErrLoanPaidOff) {
			return err
		}
		st.MarkCompleted()
		return b.repo.Update(ctx, st)
	})
}

// manualAmount decides what a MANUAL post should pay for this occurrence.
//
// A caller override wins; a fixed-amount schedule needs no help; a multi-line
// schedule is priced from its own lines. What is left is a variable-amount
// single-line schedule, which is estimated from the STORED row — EstimateAmount
// re-reads it — and refused outright when no estimate can be produced. Refusing
// is the difference from auto-post, which treats the same condition as a skip
// (see autoPostAmount): a person who asked for a post is told why it did not
// happen, whereas a batch must keep going. A failed read is returned as
// itself: reported as AmountRequiredError, it told the user to enter an
// amount when the file could not be read.
func (s *Service) manualAmount(ctx context.Context, st *Transaction, amount *types.Money) (*types.Money, error) {
	if amount != nil || st.HasAmount() || len(st.Splits) > 0 {
		return amount, nil
	}
	// A transfer schedule always carries a fixed amount (Transaction.Validate
	// requires one), so reaching here means the template is unusable.
	if st.IsTransfer() {
		return nil, &AmountRequiredError{ID: st.ID.String()}
	}
	// An estimate of $0 is no estimate (EstimateAmount gives nil for it): a
	// post cannot write a $0 row.
	estimated, err := s.EstimateAmount(ctx, st.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to estimate the amount of schedule %s: %w", st.ID, err)
	}
	if estimated == nil {
		return nil, &AmountRequiredError{ID: st.ID.String()}
	}
	return estimated, nil
}

// PostWithEdits creates a real transaction using a caller-supplied
// parent (and, for multi-line schedules, splits) and advances the
// schedule by one cadence. Unlike Post, this entry point lets the
// caller carry per-instance edits — e.g. a date or memo change made
// in the post-time preview dialog — without those edits leaking into
// the stored template.
//
// The parent transaction and splits must already reflect the user's
// edits (date / payee / category / amount / memo / status for single-
// line; header + line edits for multi-line). For multi-line callers,
// transfer-line splits carry only TransferAccountID; the underlying
// transaction service mints fresh TransferIDs and creates paired
// counterparts in the target accounts.
//
// It is an entry point like postManually, but it writes no occurrence built from
// the template, so it calls no participant: the rows it persists are the
// caller's.
//
// Schedule advancement uses the *template's* original next_date as
// the basis (st.AdvanceSchedule calls st.CalculateNextDate over
// st.NextDate before the user's edits are applied), so a one-off
// date edit in the preview never shifts the schedule's cadence.
//
// Returns the persisted parent transaction.
func (s *Service) PostWithEdits(ctx context.Context, id types.ID, txn *transaction.Transaction, splits []*transaction.Split) (*transaction.Transaction, error) {
	if txn == nil {
		return nil, fmt.Errorf("PostWithEdits requires a non-nil parent transaction")
	}

	// Stamp the parent transaction's ID onto every split. Callers
	// (e.g. the TUI preview dialog) typically build splits via
	// SplitDialog.buildSplits, which leaves TransactionID zero
	// because the parent isn't constructed at that point; the
	// transaction service's validation requires it.
	for _, sp := range splits {
		if sp != nil {
			sp.TransactionID = txn.ID
		}
	}

	// Read the schedule, post the (possibly edited) transaction and advance the
	// schedule in one transaction (b.txnSvc is bound, so its
	// Create/CreateWithSplits join this tx): no other post can come between the
	// read and the advance, which closes the double-post window.
	if err := s.RunInTx(ctx, func(b *Service) error {
		st, err := b.postable(ctx, id)
		if err != nil {
			return err
		}
		if len(splits) > 0 {
			err = b.txnSvc.CreateWithSplits(ctx, txn, splits)
		} else {
			err = b.txnSvc.Create(ctx, txn)
		}
		if err != nil {
			return fmt.Errorf("failed to create transaction: %w", err)
		}
		return b.advanceAfterPost(ctx, st)
	}); err != nil {
		return nil, err
	}
	return txn, nil
}

// Skip advances the schedule without creating a transaction.
// Useful when a scheduled payment is not made (e.g., skipping a bill payment).
// It reads and writes the schedule in one transaction.
func (s *Service) Skip(ctx context.Context, id types.ID) error {
	return s.RunInTx(ctx, func(b *Service) error {
		st, err := b.repo.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if st.IsCompleted() {
			return &CompletedError{ID: id.String()}
		}
		st.AdvanceSchedule()
		return b.repo.Update(ctx, st)
	})
}
