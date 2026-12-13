package app

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// The tests in this file check the schedule side of HIGH-08: a transfer line
// is a transfer, so it cannot carry a system category (Transfer, Value
// Adjustment). transaction.Service.CreateWithSplits refuses such a line, so a
// schedule that holds one could never post.

// systemCategories returns the two system categories of a new file.
func systemCategories(t *testing.T, e *currencyEnv) []*category.Category {
	t.Helper()
	if err := e.svc.Category.SeedDefaultCategories(); err != nil {
		t.Fatalf("setup: seed categories: %v", err)
	}
	transferCat, err := e.svc.Category.GetTransferCategory()
	if err != nil {
		t.Fatalf("setup: Transfer category: %v", err)
	}
	valueAdj, err := e.svc.Category.GetValueAdjustmentCategory()
	if err != nil {
		t.Fatalf("setup: Value Adjustment category: %v", err)
	}
	return []*category.Category{transferCat, valueAdj}
}

// TestScheduledTransferLine_SystemCategoryRefused checks that Create and
// Update refuse a schedule whose transfer line carries a system category, and
// write nothing, and that a non-system category on the line is accepted.
func TestScheduledTransferLine_SystemCategoryRefused(t *testing.T) {
	e := newCurrencyEnv(t)
	for _, cat := range systemCategories(t, e) {
		t.Run(cat.Name, func(t *testing.T) {
			from := e.account(t, account.TypeChecking, "USD")
			to := e.account(t, account.TypeSavings, "USD")

			st := e.lineSchedule(from, to)
			st.Splits[1].CategoryID = types.NullableID{ID: cat.ID, Valid: true}
			before := tablesStateNoTimes(t, e.db)
			if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](e.svc.Scheduled.Create(st)); !ok {
				t.Fatal("Create of a schedule with a system category on its transfer line was not refused with *transaction.SystemCategoryTransferError")
			}
			if after := tablesStateNoTimes(t, e.db); after != before {
				t.Fatalf("the refused Create wrote:%s", stateDiff(before, after))
			}

			st = e.lineSchedule(from, to)
			st.Splits[1].CategoryID = types.NullableID{ID: e.groceries.ID, Valid: true}
			if err := e.svc.Scheduled.Create(st); err != nil {
				t.Fatalf("Create with a non-system category on the transfer line: %v", err)
			}
			stored, err := e.svc.Scheduled.GetByID(st.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			for _, sp := range stored.Splits {
				if sp.IsTransfer() {
					sp.CategoryID = types.NullableID{ID: cat.ID, Valid: true}
				}
			}
			before = tablesStateNoTimes(t, e.db)
			if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](e.svc.Scheduled.Update(stored)); !ok {
				t.Fatal("Update to a system category on the transfer line was not refused with *transaction.SystemCategoryTransferError")
			}
			if after := tablesStateNoTimes(t, e.db); after != before {
				t.Fatalf("the refused Update wrote:%s", stateDiff(before, after))
			}
		})
	}
}

// legacySystemLineSchedule writes a schedule whose transfer line carries cat,
// past the check of Create, as a file saved before HIGH-08 can hold it.
func legacySystemLineSchedule(t *testing.T, e *currencyEnv, from, to *account.Account, cat *category.Category) *scheduled.Transaction {
	t.Helper()
	st := e.lineSchedule(from, to)
	if err := e.svc.Scheduled.Create(st); err != nil {
		t.Fatalf("setup: schedule: %v", err)
	}
	if _, err := e.db.Conn().Exec(
		`UPDATE scheduled_split_items SET category_id = CAST(? AS UUID)
		 WHERE scheduled_transaction_id = CAST(? AS UUID) AND transfer_account_id IS NOT NULL`,
		cat.ID.String(), st.ID.String()); err != nil {
		t.Fatalf("setup: give the transfer line a system category: %v", err)
	}
	stored, err := e.svc.Scheduled.GetByID(st.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return stored
}

// TestLegacySystemCategoryLineSchedule_UndoWritesBack checks that the undo of
// a delete, a skip and an edit of a schedule saved with a system category on
// its transfer line writes it back as it was. Recreate and Revert do not check
// the category, as they do not check the currency (HIGH-05): a refused undo
// stays on top of the undo stack.
func TestLegacySystemCategoryLineSchedule_UndoWritesBack(t *testing.T) {
	commands := []struct {
		name string
		make func(e *currencyEnv, st *scheduled.Transaction) undo.Command
	}{
		{"delete", func(e *currencyEnv, st *scheduled.Transaction) undo.Command {
			return undo.NewDeleteScheduledTransactionCommand(e.svc.Scheduled, st.ID)
		}},
		{"skip", func(e *currencyEnv, st *scheduled.Transaction) undo.Command {
			return undo.NewSkipScheduledTransactionCommand(e.svc.Scheduled, st.ID)
		}},
		{"edit that clears the line's category", func(e *currencyEnv, st *scheduled.Transaction) undo.Command {
			after := *st
			after.Splits = st.Splits.Clone()
			for _, sp := range after.Splits {
				if sp.IsTransfer() {
					sp.CategoryID = types.NullableID{}
				}
			}
			return undo.NewEditScheduledTransactionCommand(e.svc.Scheduled, &after)
		}},
	}
	e := newCurrencyEnv(t)
	for _, cat := range systemCategories(t, e) {
		for _, cmd := range commands {
			t.Run(cat.Name+"/"+cmd.name, func(t *testing.T) {
				from := e.account(t, account.TypeChecking, "USD")
				to := e.account(t, account.TypeSavings, "USD")
				st := legacySystemLineSchedule(t, e, from, to, cat)
				saved := tablesStateNoTimes(t, e.db)

				m := undo.NewManager()
				if err := m.Execute(cmd.make(e, st)); err != nil {
					t.Fatalf("%s: %v", cmd.name, err)
				}
				if _, err := m.Undo(); err != nil {
					t.Fatalf("undo of the %s: %v", cmd.name, err)
				}
				if after := tablesStateNoTimes(t, e.db); after != saved {
					t.Errorf("the undo did not write the schedule back as it was:%s", stateDiff(saved, after))
				}
			})
		}
	}
}

// TestAutoPost_SkipsSystemCategoryLineSchedule checks that a schedule saved
// with a system category on its transfer line is skipped with a reason, and
// does not stop the batch: each post of it is refused by CreateWithSplits,
// and a refusal that is not a skip aborted every other schedule's post too.
// The schedule is not advanced and posts nothing.
func TestAutoPost_SkipsSystemCategoryLineSchedule(t *testing.T) {
	e := newCurrencyEnv(t)
	for _, cat := range systemCategories(t, e) {
		t.Run(cat.Name, func(t *testing.T) {
			from := e.account(t, account.TypeChecking, "USD")
			to := e.account(t, account.TypeSavings, "USD")
			other := e.account(t, account.TypeSavings, "USD")

			legacy := legacySystemLineSchedule(t, e, from, to, cat)
			good := transferSchedule(from, other)
			for _, st := range []*scheduled.Transaction{legacy, good} {
				st.SetOccurrences(1)
				st.SetAutoPost(true)
				st.SetPostLeadDays(0)
			}
			if err := e.svc.Scheduled.Revert(legacy); err != nil {
				t.Fatalf("setup: make the legacy schedule auto-post: %v", err)
			}
			if err := e.svc.Scheduled.Create(good); err != nil {
				t.Fatalf("setup: schedule: %v", err)
			}

			summary, err := e.svc.Scheduled.AutoPost()
			if err != nil {
				t.Fatalf("AutoPost error = %v, want nil: the schedule is a skip", err)
			}
			var skipped, posted bool
			for _, r := range summary.Results {
				switch r.ScheduledTransactionID {
				case legacy.ID:
					skipped = r.Skipped && r.SkipReason == "transfer line with a system category"
				case good.ID:
					posted = !r.Skipped && len(r.TransferIDs) == 1
				}
			}
			if !skipped {
				t.Errorf("the schedule was not skipped with its reason: %+v", summary.Results)
			}
			if !posted {
				t.Errorf("the other schedule did not post: %+v", summary.Results)
			}
			rows, err := e.svc.Transaction.ListByAccount(to.ID)
			if err != nil {
				t.Fatalf("ListByAccount: %v", err)
			}
			if len(rows) != 0 {
				t.Errorf("the target account holds %d rows, want 0", len(rows))
			}
			after, err := e.svc.Scheduled.GetByID(legacy.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if after.NextDate.String() != legacy.NextDate.String() {
				t.Errorf("the skipped schedule moved from %s to %s", legacy.NextDate, after.NextDate)
			}
		})
	}
}

// TestAutoPost_SkipsOccurrenceBeforeOpening checks that AutoPost skips, with a
// reason, a schedule whose next occurrence is dated before the opening date
// of an account that it posts to, and does not stop the batch. A post of it
// refuses that date: the leg of a transfer, and since HIGH-08 the
// counterpart of a split's transfer line on either ledger. A refusal that is
// not a skip aborted every other schedule's post too. The schedule is not
// advanced and posts nothing.
func TestAutoPost_SkipsOccurrenceBeforeOpening(t *testing.T) {
	for _, shape := range []string{"bank split line", "investment split line", "transfer"} {
		t.Run(shape, func(t *testing.T) {
			e := newCurrencyEnv(t)
			from := e.account(t, account.TypeChecking, "USD")
			other := e.account(t, account.TypeSavings, "USD")
			targetType := account.TypeSavings
			if shape == "investment split line" {
				targetType = account.TypeInvestment
			}
			late := account.NewAccount("Opens Later", targetType, "USD", types.ZeroMoney, curDate.AddDays(10))
			if err := e.svc.Account.Create(late); err != nil {
				t.Fatalf("setup: create account: %v", err)
			}

			early := e.lineSchedule(from, late)
			if shape == "transfer" {
				early = transferSchedule(from, late)
			}
			good := transferSchedule(from, other)
			for _, st := range []*scheduled.Transaction{early, good} {
				st.SetOccurrences(1)
				st.SetAutoPost(true)
				st.SetPostLeadDays(0)
				if err := e.svc.Scheduled.Create(st); err != nil {
					t.Fatalf("setup: schedule: %v", err)
				}
			}

			summary, err := e.svc.Scheduled.AutoPost()
			if err != nil {
				t.Fatalf("AutoPost error = %v, want nil: the schedule is a skip", err)
			}
			var skipped, posted bool
			for _, r := range summary.Results {
				switch r.ScheduledTransactionID {
				case early.ID:
					skipped = r.Skipped && r.SkipReason == "occurrence before an account's opening date"
				case good.ID:
					posted = !r.Skipped && len(r.TransferIDs) == 1
				}
			}
			if !skipped {
				t.Errorf("the schedule was not skipped with its reason: %+v", summary.Results)
			}
			if !posted {
				t.Errorf("the other schedule did not post: %+v", summary.Results)
			}
			rows, err := e.svc.Transaction.ListByAccount(from.ID)
			if err != nil {
				t.Fatalf("ListByAccount: %v", err)
			}
			if len(rows) != 1 {
				t.Errorf("the funding account holds %d rows, want 1 (the other schedule's leg)", len(rows))
			}
			after, err := e.svc.Scheduled.GetByID(early.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if after.NextDate.String() != early.NextDate.String() {
				t.Errorf("the skipped schedule moved from %s to %s", early.NextDate, after.NextDate)
			}
		})
	}
}
