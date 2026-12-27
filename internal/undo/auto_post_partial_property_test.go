package undo_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestAutoPost_PartialFailure_Property auto-posts random sets of schedules in
// which some schedules fail with an error that is not a skip, and the others
// post or skip. A schedule that fails must not stop the others (HIGH-26).
// Before, the first failure returned a nil summary: the schedules that had
// already committed were not reported and could not be undone, and the
// schedules after the failure did not post.
//
// The kinds of schedule:
//   - posts: a schedule of each shape that the engine posts
//     (randomAutoPostSchedule);
//   - skips: a variable amount whose payee has no rows, so it has no estimate;
//   - fails before it writes: a split schedule whose lines do not add up to
//     its amount, saved past the check of the service, as a schedule saved
//     before the check was. transaction.Service.CreateWithSplits refuses each
//     post of it, and AutoPost does not take that refusal as a skip;
//   - fails after it writes: a weekly transfer out of the account that
//     faultyTransferPort breaks. The port writes the pair of each occurrence,
//     and then fails for the occurrence dated today, so the occurrences
//     before today post, and then the schedule fails.
//
// For each set: the error names each failed schedule and no other; each
// schedule that posted or skipped is in the summary, and no failed one is;
// PostedCount counts only the committed occurrences; a failed schedule wrote
// nothing and did not advance; and an undo of the summary through a Manager
// gives the tables back as they were before the auto-post, a redo as the
// auto-post left them, and a last undo as before again.
func TestAutoPost_PartialFailure_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(16)
	if testing.Short() {
		seeds = 4
	}
	// Each outcome that the test must see at least once over all seeds.
	var failedBeforeAPost, failedAfterAPost atomic.Bool
	t.Run("seeds", func(t *testing.T) {
		for seed := range seeds {
			t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
				t.Parallel()
				seen := runAutoPostPartialFailure(t, seed)
				if seen.failedBeforeAPost {
					failedBeforeAPost.Store(true)
				}
				if seen.failedAfterAPost {
					failedAfterAPost.Store(true)
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	if !failedBeforeAPost.Load() {
		t.Error("no seed had a failed schedule due before a schedule that posts")
	}
	if !failedAfterAPost.Load() {
		t.Error("no seed had a schedule that posted an occurrence and then failed")
	}
}

// partialFailureKind is what a random schedule of the property test does.
type partialFailureKind int

const (
	kindPosts partialFailureKind = iota
	kindSkips
	kindFailsBeforeWrite
	kindFailsAfterWrite
)

func (k partialFailureKind) failed() bool {
	return k == kindFailsBeforeWrite || k == kindFailsAfterWrite
}

// partialFailureSeen reports the outcomes that one seed made.
type partialFailureSeen struct {
	failedBeforeAPost bool // a failed schedule was due before a schedule that posted
	failedAfterAPost  bool // a schedule posted an occurrence before it failed
}

// faultyTransferPort is the transfer owner of the scheduled service, with a
// fault: a transfer out of the account from, dated on or after failFrom,
// fails after the real owner wrote its pair. The pair is in the transaction
// of the schedule, so the rollback of the schedule must remove it.
type faultyTransferPort struct {
	scheduled.TransferPort
	from     types.ID
	failFrom types.Date
}

func (p *faultyTransferPort) CreateTransfer(ctx context.Context,
	q db.Queryer,
	fromAccountID, toAccountID types.ID,
	date types.Date,
	amount types.Money,
	memo string,
	categoryID types.NullableID,
) (types.ID, types.ID, error) {
	transferID, regularLegID, err := p.TransferPort.CreateTransfer(ctx, q, fromAccountID, toAccountID, date, amount, memo, categoryID)
	if err != nil || fromAccountID != p.from || date.Before(p.failFrom) {
		return transferID, regularLegID, err
	}
	return types.NilID, types.NilID, errors.New("fictional fault: the Cedar Bank link is down")
}

// partialFailureSchedule is one schedule of a random set, with what it must do.
type partialFailureSchedule struct {
	st   *scheduled.Transaction
	kind partialFailureKind
	// due is the next date before the auto-post.
	due types.Date
}

func runAutoPostPartialFailure(t *testing.T, seed uint64) partialFailureSeen {
	rng := rand.New(rand.NewPCG(seed, 0x7061727469616c))
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)
	today := types.Today()

	// Faulty: the account whose transfers out fail on and after today.
	// Maple Card: the account of the split schedules whose lines do not add
	// up. Northwind Water: a payee with no rows, so it has no estimate.
	faulty := createTestAccountOfType(t, env.accountRepo, "Contoso Checking", account.TypeChecking).ID
	card := createTestAccountOfType(t, env.accountRepo, "Maple Card", account.TypeCreditCard).ID
	water := payee.NewPayee("Northwind Water")
	if err := env.payeeRepo.Create(t.Context(), water); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	env.scheduledSvc.SetTransferPort(&faultyTransferPort{TransferPort: env.transferSvc, from: faulty, failFrom: today})
	repo := scheduled.NewRepository(env.database)

	var set []partialFailureSchedule
	for range 2 + rng.IntN(6) {
		var st *scheduled.Transaction
		var kind partialFailureKind
		switch n := rng.IntN(20); {
		case n < 9:
			kind = kindPosts
			st = randomAutoPostSchedule(rng, f)
		case n < 12:
			kind = kindSkips
			st = scheduled.NewTransaction(f.checking, scheduled.FrequencyMonthly, today.AddDays(-rng.IntN(61)))
			st.SetPayee(water.ID)
			st.SetAmountEstimateCount(1 + rng.IntN(3))
		case n < 15:
			kind = kindFailsBeforeWrite
			amount, line := randomOutflow(rng), randomOutflow(rng)
			st = scheduled.NewTransactionWithAmount(card, scheduled.FrequencyMonthly, today.AddDays(-rng.IntN(61)), amount)
			st.Splits = scheduled.SplitCollection{
				scheduled.NewCategorizedSplit(st.ID, f.groceries, amount),
				scheduled.NewCategorizedSplit(st.ID, f.groceries, line),
			}
		default:
			kind = kindFailsAfterWrite
			st = scheduled.NewTransactionWithAmount(faulty, scheduled.FrequencyWeekly, today.AddDays(-7*rng.IntN(9)), randomOutflow(rng))
			st.SetTransfer(f.savings)
		}
		st.SetAutoPost(true)
		st.SetPostLeadDays(0)
		if kind == kindFailsBeforeWrite {
			// Saved past the service's check, as a schedule saved before it.
			if err := repo.Create(t.Context(), st); err != nil {
				t.Fatalf("create schedule: %v", err)
			}
			for _, line := range st.Splits {
				if err := repo.SplitRepo().Create(t.Context(), line); err != nil {
					t.Fatalf("create schedule line: %v", err)
				}
			}
		} else if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
			t.Fatalf("Create() schedule: %v", err)
		}
		set = append(set, partialFailureSchedule{st: st, kind: kind, due: st.NextDate})
	}

	var seen partialFailureSeen
	for _, a := range set {
		if a.kind == kindFailsAfterWrite && a.due.Before(today) {
			seen.failedAfterAPost = true
		}
		for _, b := range set {
			if a.kind.failed() && b.kind == kindPosts && a.due.Before(b.due) {
				seen.failedBeforeAPost = true
			}
		}
	}

	before := autoPostState(t, env.database)

	// The count of a read command leaves out what AutoPost skips, and writes
	// nothing.
	want := 0
	for _, s := range set {
		if s.kind != kindSkips {
			want++
		}
	}
	if n, err := env.scheduledSvc.CountAutoPostDue(t.Context()); err != nil || n != want {
		t.Errorf("CountAutoPostDue() = %d, error %v; want %d", n, err, want)
	}
	if got := autoPostState(t, env.database); got != before {
		t.Error("CountAutoPostDue() changed the tables")
	}

	summary, err := env.scheduledSvc.AutoPost(t.Context())
	if summary == nil {
		t.Fatalf("AutoPost() summary = nil, error %v; want the summary of what posted", err)
	}
	after := autoPostState(t, env.database)

	// The error names each failed schedule, and no other.
	var failures int
	for _, s := range set {
		named := err != nil && strings.Contains(err.Error(), s.st.ID.String())
		if s.kind.failed() {
			failures++
			if !named {
				t.Errorf("the error %v does not name the failed schedule %s", err, s.st.ID)
			}
		} else if named {
			t.Errorf("the error %v names schedule %s, which did not fail", err, s.st.ID)
		}
	}
	if (err != nil) != (failures > 0) {
		t.Errorf("AutoPost() error = %v with %d failed schedules", err, failures)
	}

	// Each schedule that posted or skipped is in the summary, once; no failed
	// one is. PostedCount counts only the occurrences that committed.
	results := map[types.ID]scheduled.AutoPostResult{}
	posted, skipped := 0, 0
	for _, r := range summary.Results {
		if _, dup := results[r.ScheduledTransactionID]; dup {
			t.Errorf("schedule %s is in the summary twice", r.ScheduledTransactionID)
		}
		results[r.ScheduledTransactionID] = r
		posted += max(len(r.TransferIDs), len(r.Transactions))
		if r.Skipped {
			skipped++
		}
	}
	if summary.PostedCount != posted {
		t.Errorf("PostedCount = %d, want %d: the occurrences of the results", summary.PostedCount, posted)
	}
	if summary.SkippedCount != skipped {
		t.Errorf("SkippedCount = %d, want %d", summary.SkippedCount, skipped)
	}
	for _, s := range set {
		r, in := results[s.st.ID]
		stored, gerr := env.scheduledSvc.GetByID(t.Context(), s.st.ID)
		if gerr != nil {
			t.Fatalf("GetByID(%s): %v", s.st.ID, gerr)
		}
		switch s.kind {
		case kindPosts:
			if !in || r.Skipped || max(len(r.TransferIDs), len(r.Transactions)) == 0 {
				t.Errorf("schedule %s (posts) = %+v in the summary: %v; want it posted", s.st.ID, r, in)
			}
			if stored.NextDate.Equal(s.due) && !stored.IsCompleted() {
				t.Errorf("schedule %s (posts) did not advance from %s", s.st.ID, s.due)
			}
		case kindSkips:
			if !in || !r.Skipped || r.SkipReason != "variable amount with no estimate available" {
				t.Errorf("schedule %s (skips) = %+v in the summary: %v; want the no-estimate skip", s.st.ID, r, in)
			}
		default:
			if in {
				t.Errorf("failed schedule %s is in the summary: %+v", s.st.ID, r)
			}
			if !stored.NextDate.Equal(s.due) {
				t.Errorf("failed schedule %s advanced from %s to %s", s.st.ID, s.due, stored.NextDate)
			}
		}
	}
	// A failed schedule wrote nothing: only failed schedules post from these
	// two accounts.
	txnRepo := transaction.NewRepository(env.database)
	for _, id := range []types.ID{faulty, card} {
		rows, lerr := txnRepo.ListByAccount(t.Context(), id)
		if lerr != nil {
			t.Fatalf("ListByAccount: %v", lerr)
		}
		if len(rows) != 0 {
			t.Errorf("an account of the failed schedules holds %d rows, want 0", len(rows))
		}
	}

	// The undo of the summary removes every committed post, and only those.
	if summary.PostedCount == 0 {
		assertAutoPostState(t, env.database, before, "after an auto-post that posted nothing")
		return seen
	}
	mgr := undo.NewManager()
	mgr.Push(undo.NewAutoPostCommand(env.database, env.txnSvc, env.transferSvc, env.scheduledSvc, summary))
	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	assertAutoPostState(t, env.database, before, "after the undo")
	if _, err := mgr.Redo(t.Context()); err != nil {
		t.Fatalf("Redo() error = %v", err)
	}
	assertAutoPostState(t, env.database, after, "after the redo")
	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("last Undo() error = %v", err)
	}
	assertAutoPostState(t, env.database, before, "after the last undo")
	return seen
}
