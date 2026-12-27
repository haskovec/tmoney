package scheduled

import (
	"context"
	"errors"
	"fmt"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Catch-up posting: find every schedule that has come due since it was last
// posted and post each missed occurrence.
//
// AutoPost is an ENTRY POINT onto the same participants the manual paths use
// (post_occurrence.go). It differs from posting.go only in its envelope, and the
// three differences are deliberate:
//
//   - it prices a variable amount against the IN-MEMORY schedule that earlier
//     occurrences of this catch-up already advanced, and against the rows they
//     just posted, rather than re-reading the stored row;
//   - a skip is not an error: the loop breaks and returns nil so the transaction
//     still commits any completion mark, instead of rolling the candidate back;
//   - it advances per occurrence but persists the schedule ONCE after the loop,
//     and only conditionally.
//
// All three now live here, in the envelope, which is exactly why the shared
// participants can be shared: they take the amount as a parameter, classify no
// skip, and persist no schedule.

// AutoPostResult describes the outcome of an auto-post operation for a single scheduled transaction.
type AutoPostResult struct {
	ScheduledTransactionID types.ID
	// Transactions holds the posted REGULAR-ledger rows. It never contains nil:
	// an investment↔investment transfer occurrence has no regular row at all, and
	// appending nil for it used to make undo panic on a nil dereference.
	Transactions []*transaction.Transaction
	// TransferIDs holds the transfer_id of each transfer occurrence posted, so
	// undo can address the PAIR rather than a single leg. Deleting one leg through
	// transaction.Service is refused outright, and would orphan the counterpart
	// even if it were not.
	TransferIDs    []types.ID
	BeforeSchedule *Transaction // Schedule state before auto-posting (for undo)
	Skipped        bool         // True if skipped due to variable amount with no estimate
	SkipReason     string       // Reason for skipping
}

// AutoPostSummary contains the results of running auto-post on file open.
type AutoPostSummary struct {
	Results      []AutoPostResult
	PostedCount  int // Total number of transactions created
	SkippedCount int // Number of scheduled transactions skipped
}

// AutoPost finds all due auto-post scheduled transactions and posts them.
// This should be called on file open (both TUI and CLI).
// Multiple overdue occurrences are posted, each with their correct scheduled date.
// Variable-amount transactions without an estimate are skipped.
//
// Each schedule posts in its own transaction, so a schedule that fails (an
// error, not a skip) writes nothing, and AutoPost goes on with the next one:
// the schedules do not depend on each other, and one schedule that cannot
// post must not stop every other schedule from posting that day. AutoPost
// then returns the summary of every schedule that it posted or skipped
// TOGETHER with an error that joins the failure of each schedule that failed
// (errors.Join); each failure names its schedule and its due date. The
// callers must use both: the posted rows are committed, and the undo of the
// auto-post reaches them only through the summary. Before, the first failure
// returned a nil summary, so the posts of the schedules before it were not
// reported and could not be undone, and the schedules after it did not post.
//
// A cancel of ctx stops AutoPost. It then returns the summary of the schedules
// before, with the error of ctx.
//
// Only a failure to list the due schedules returns a nil summary: nothing was
// written. A service bound to the caller's transaction (InTx) runs each
// schedule in that transaction, so the writes of a failed schedule cannot roll
// back alone; it stops at the first failure and returns a nil summary, and
// the caller must roll back.
func (s *Service) AutoPost(ctx context.Context) (*AutoPostSummary, error) {
	return s.autoPostExcept(ctx, types.ID{})
}

// AutoPostExcept is AutoPost for every schedule but the one with the given
// ID. A command that acts on one schedule (post, skip, edit or delete it) uses
// it on open: the user names the occurrence that is due now, and an auto-post
// of that schedule would post it first. The command would then act on the
// occurrence after it, so a post would pay twice and a skip would post the
// occurrence that the user wants to skip.
func (s *Service) AutoPostExcept(ctx context.Context, id types.ID) (*AutoPostSummary, error) {
	return s.autoPostExcept(ctx, id)
}

// autoPostExcept is the body of AutoPost and AutoPostExcept. The nil ID names
// no schedule.
func (s *Service) autoPostExcept(ctx context.Context, except types.ID) (*AutoPostSummary, error) {
	candidates, err := s.repo.ListAutoPostDue(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list auto-post due transactions: %w", err)
	}

	today := types.Today()
	summary := &AutoPostSummary{}
	var failures []error

	for _, st := range candidates {
		if st.ID == except {
			continue
		}
		due := st.NextDate
		result, occurrences, err := s.autoPostCandidate(ctx, st.ID, today)
		if err != nil {
			err = fmt.Errorf("schedule %s, due %s: %w", st.ID, due, err)
			if s.tx != nil {
				return nil, err
			}
			// A cancel is one failure, not one for each schedule that is left.
			if stopped := ctx.Err(); stopped != nil {
				failures = append(failures, stopped)
				break
			}
			failures = append(failures, err)
			continue
		}

		// Count only what committed. A failed schedule's rows rolled back
		// with it, so its occurrences must not reach PostedCount: the undo
		// step and the "Auto-posted N" notice both read it.
		summary.PostedCount += occurrences
		if result.Skipped {
			summary.SkippedCount++
		}

		// Report on the same occurrence count the persist used. Undo reaches a
		// candidate's posted rows only through summary.Results, and it already
		// looks at both Transactions and TransferIDs — so a candidate whose only
		// output was an investment↔investment pair must appear here, or its undo
		// entry silently has nothing to undo.
		if occurrences > 0 || result.Skipped {
			summary.Results = append(summary.Results, result)
		}
	}

	return summary, errors.Join(failures...)
}

// CountAutoPostDue returns the number of schedules that AutoPost would post
// now. It only reads, so a command that does not write can tell the user about
// them. It leaves out a schedule that AutoPost would skip (a closed account,
// no estimate, a paid-off loan): it stays due on each open, and a notice of it
// would never end.
//
// A schedule that cannot be checked is not counted. Its error is joined into
// the returned error, together with the count of the others.
func (s *Service) CountAutoPostDue(ctx context.Context) (int, error) {
	candidates, err := s.repo.ListAutoPostDue(ctx)
	if err != nil {
		return 0, fmt.Errorf("failed to list auto-post due transactions: %w", err)
	}
	count := 0
	var failures []error
	for _, st := range candidates {
		posts, err := s.wouldAutoPost(ctx, st)
		if err != nil {
			failures = append(failures, fmt.Errorf("schedule %s, due %s: %w", st.ID, st.NextDate, err))
			continue
		}
		if posts {
			count++
		}
	}
	return count, errors.Join(failures...)
}

// wouldAutoPost reports whether AutoPost would post the next occurrence of the
// due schedule st, and not skip it.
func (s *Service) wouldAutoPost(ctx context.Context, st *Transaction) (bool, error) {
	reason, err := s.autoPostRefusal(ctx, st)
	if err != nil || reason != "" {
		return false, err
	}
	if _, priced, err := s.autoPostAmount(ctx, st); err != nil || !priced {
		return false, err
	}
	if s.isLoanShaped(ctx, st) {
		_, err := s.ComputeLoanSplits(ctx, st, st.NextDate)
		if isLoanComputationError(err) {
			return false, nil
		}
		return err == nil, err
	}
	return true, nil
}

// autoPostCandidate posts every overdue occurrence of the due schedule id, or
// skips it with a reason, in one transaction. It reads the schedule again in
// that transaction: a post, an edit or a delete that came after the list of
// due schedules was read can have left nothing to post. It returns the result and the
// number of occurrences that it posted. An error means that st could not
// post: its transaction rolled back, so it wrote nothing, and the result is
// not valid.
func (s *Service) autoPostCandidate(ctx context.Context, id types.ID, today types.Date) (AutoPostResult, int, error) {
	result := AutoPostResult{
		ScheduledTransactionID: id,
	}

	// One transaction per candidate: every overdue occurrence's posted rows
	// AND the schedule's next_date advance commit together, so a failure
	// mid-candidate rolls back only this schedule — the other candidates'
	// already-committed posts are untouched. Everything reachable inside the
	// closure runs on the tx-bound copy b: b.txnSvc (its
	// CreateTransfer/CreateWithSplits join this tx), b.txnRepo,
	// b.buildMultiLineTransaction / b.finalizeLoanPayoff (loan balance reads
	// on the bound accountRepo see prior in-tx occurrences), and
	// b.estimateAmountForSchedule (routes through b.q()). The skip-with-reason
	// paths break the loop and return nil so the tx still commits the
	// completion mark; only hard errors roll back, and AutoPost reports them
	// and goes on with the next candidate.
	// occurrences counts what this candidate actually posted. It is NOT
	// len(result.Transactions): an occurrence can post real rows and still
	// contribute nothing to that list. It is declared outside the closure
	// because the persist gate and the caller's reporting gate both read it.
	occurrences := 0

	postErr := s.RunInTx(ctx, func(b *Service) error {
		st, err := b.repo.GetByID(ctx, id)
		if _, gone := errors.AsType[*dberrors.NotFoundError](err); gone {
			return nil
		}
		if err != nil {
			return err
		}
		if !st.AutoPost || st.IsCompleted() || !b.isAutoPostDue(st, today) {
			return nil
		}

		// Capture schedule state before any modifications (deep copy for undo).
		// Splits is a slice of pointers, so a struct copy alone would share the
		// lines with the live schedule.
		beforeSchedule := *st
		beforeSchedule.Splits = st.Splits.Clone()
		result.BeforeSchedule = &beforeSchedule

		// Skip, and don't error the batch, a schedule that no post can write;
		// it is left due and unadvanced.
		reason, err := b.autoPostRefusal(ctx, st)
		if err != nil {
			return err
		}
		if reason != "" {
			result.Skipped = true
			result.SkipReason = reason
		}

		// Post all overdue occurrences for this scheduled transaction
		for !result.Skipped && !st.IsCompleted() && b.isAutoPostDue(st, today) {
			// Price this occurrence before writing anything: a variable-amount
			// schedule with no usable estimate is a skip, not a failure, and a
			// skip must not roll the candidate back. A failed read is a
			// failure.
			amount, priced, err := b.autoPostAmount(ctx, st)
			if err != nil {
				return err
			}
			if !priced {
				result.Skipped = true
				result.SkipReason = "variable amount with no estimate available"
				break
			}

			posted, err := b.postOccurrence(ctx, st, st.NextDate, amount)
			if err != nil {
				// A loan-recompute failure (paid off, negative-am, missing APR,
				// missing interest line) skips this schedule with a reason — it
				// must never abort the rest of the batch.
				if isLoanComputationError(err) {
					result.Skipped = true
					result.SkipReason = loanSkipReason(err)
					// A paid-off loan is terminal: mark it completed so it stops
					// surfacing as due.
					if errors.Is(err, ErrLoanPaidOff) {
						st.MarkCompleted()
					}
					break
				}
				return err
			}

			// Record the transfer_id so undo removes the PAIR. Undoing a
			// leg-at-a-time is refused by transaction.Service and would orphan
			// the counterpart regardless.
			if !posted.transferID.IsNil() {
				result.TransferIDs = append(result.TransferIDs, posted.transferID)
			}
			// posted.txn is nil only for an inv↔inv transfer occurrence, which
			// has no regular-ledger row. Its transfer_id is already recorded
			// above, so undo can still reach it; appending nil would make undo
			// panic on a nil dereference.
			if posted.txn != nil {
				result.Transactions = append(result.Transactions, posted.txn)
			}
			// Count OCCURRENCES, not posted rows. An investment↔investment
			// transfer occurrence writes both its legs to the investment ledger
			// and so contributes no regular row at all; keying the persist
			// below off result.Transactions meant its advance was never
			// written, and the transfer re-posted on every file open.
			occurrences++

			// Advance the schedule. A false return means this occurrence was
			// the last one the schedule allows.
			advanced := st.AdvanceSchedule()
			// Payoff completion: a loan-shaped schedule whose balance reached
			// zero (e.g. a clamped final payment) is marked completed, which
			// also stops the loop.
			if err := b.finalizeLoanPayoff(ctx, st); err != nil {
				return fmt.Errorf("auto-post created transaction but failed to finalize loan payoff: %w", err)
			}
			// Stop on the schedule's own terminal signal as well as on the loop
			// condition above. The two are deliberately independent: the loop
			// condition asks IsCompleted, and if that ever disagrees with
			// AdvanceSchedule again this loop must still terminate rather than
			// spin inside an open transaction.
			if !advanced {
				break
			}
		}

		// Persist schedule mutations. A posted occurrence advanced the schedule;
		// a paid-off skip marked it completed. Other skips (closed account,
		// no-estimate, non-terminal loan errors) leave the schedule untouched
		// and due, so they are not persisted.
		if occurrences > 0 || (result.Skipped && st.IsCompleted()) {
			if err := b.repo.Update(ctx, st); err != nil {
				return fmt.Errorf("failed to update schedule after auto-post: %w", err)
			}
		}
		return nil
	})
	if postErr != nil {
		return result, 0, postErr
	}
	return result, occurrences, nil
}

// autoPostRefusal returns the reason that auto-post skips st before it posts
// any occurrence, or "" when no such reason exists. It only reads.
func (s *Service) autoPostRefusal(ctx context.Context, st *Transaction) (string, error) {
	// Skip — don't error the batch — a schedule that references a closed
	// account; it is left due and unadvanced (decision 8).
	if cerr := s.ensureNoClosedAccounts(ctx, st); cerr != nil {
		if _, ok := errors.AsType[*ClosedAccountError](cerr); !ok {
			return "", cerr
		}
		return "references a closed account", nil
	}

	// Skip, for the same reason, a schedule that joins two currencies. The
	// transfer owner refuses each post of it, and that refusal is not a
	// skip, so it aborted the batch. Create and Update refuse such a
	// schedule, but one saved before they did still exists.
	if cerr := s.ensureOneCurrency(ctx, st); cerr != nil {
		if _, ok := errors.AsType[*account.CurrencyMismatchError](cerr); !ok {
			return "", cerr
		}
		return "transfer between accounts in different currencies", nil
	}

	// Skip, for the same reason, a schedule whose transfer, or a transfer
	// line of it, carries a system category. transfer.Service.Create and
	// CreateWithSplits refuse each post of it, and that refusal is not a
	// skip. Create and Update refuse such a schedule, but one saved before
	// they did still exists.
	if cerr := s.validateTransferCategories(ctx, st); cerr != nil {
		if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](cerr); !ok {
			return "", cerr
		}
		return "transfer with a system category", nil
	}

	// Skip, for the same reason, a schedule whose next occurrence is dated
	// before the opening date of an account that it posts to. Each post of
	// it refuses that date (a split line's counterpart since HIGH-08), and
	// that refusal is not a skip. The check runs before any write: a skip
	// returned from inside the post would commit the rows that it wrote
	// before the refusal.
	if cerr := s.ensureNextNotBeforeOpening(ctx, st, st.NextDate); cerr != nil {
		if _, ok := errors.AsType[*account.DateBeforeOpeningError](cerr); !ok {
			return "", cerr
		}
		return "occurrence before an account's opening date", nil
	}

	// Skip, for the same reason, a schedule that posts a register row in
	// an investment account, or that has a fixed amount of $0. A post of
	// it is refused (transaction.Service refuses such a row since
	// HIGH-23), and that refusal is not a skip. Create and Update refuse
	// such a schedule, but one saved before they did still exists.
	if cerr := s.ensureRegisterAccount(ctx, st); cerr != nil {
		if _, ok := errors.AsType[*transaction.NotRegularAccountError](cerr); !ok {
			return "", cerr
		}
		return "register row in an investment account", nil
	}
	if s.ensureNonZeroAmount(st) != nil {
		return "amount of $0", nil
	}

	// Skip — again, don't error the batch — a transfer schedule carrying a
	// category its pair cannot store. Posting it can only fail at the transfer
	// owner, and that refusal is neither a closed-account nor a loan error, so
	// it used to abort the entire batch: one unpostable schedule stopped every
	// other schedule from posting that day. HealTransferCategories clears the
	// cause on file open; this guards the window in which changing an account's
	// type creates a fresh one mid-session.
	if cerr := s.ensureTransferStoresCategory(ctx, st); cerr != nil {
		if _, ok := errors.AsType[*TransferCategoryUnsupportedError](cerr); !ok {
			return "", cerr
		}
		return "investment-to-investment transfer cannot carry a category", nil
	}
	return "", nil
}

// autoPostAmount decides what one AUTO-POSTED occurrence should pay, and reports
// whether it could be priced at all.
//
// It is the auto-post twin of manualAmount, and differs from it in exactly the
// two ways the two engines are allowed to differ. It estimates against the
// IN-MEMORY schedule — which earlier occurrences of this catch-up have already
// advanced — and through the bound receiver, so the estimate sees the rows those
// occurrences just posted; a manual post re-reads the stored row instead. And an
// unpriceable schedule reports false rather than raising AmountRequiredError,
// because a batch skips what it cannot post and keeps going.
//
// A failed read of the payee's rows is returned as an error, not reported as
// unpriceable: a skip "with no estimate available" hid a locked or damaged
// file behind a reason that sends the user to the schedule.
//
// A nil amount means "use the template's own", which is the answer for every
// shape that is not a variable-amount single-line schedule. An estimate of $0
// is no estimate (estimateAmountForSchedule gives nil for it): a post cannot
// write a $0 row.
func (b *Service) autoPostAmount(ctx context.Context, st *Transaction) (*types.Money, bool, error) {
	if st.IsTransfer() || len(st.Splits) > 0 || st.HasAmount() {
		return nil, true, nil
	}
	estimated, err := b.estimateAmountForSchedule(ctx, st)
	if err != nil {
		return nil, false, fmt.Errorf("failed to estimate the amount of schedule %s: %w", st.ID, err)
	}
	return estimated, estimated != nil, nil
}

// isAutoPostDue checks if a scheduled transaction should be auto-posted based on lead days.
func (s *Service) isAutoPostDue(st *Transaction, today types.Date) bool {
	effectiveDate := st.NextDate.AddDays(-st.PostLeadDays)
	return !effectiveDate.After(today)
}
