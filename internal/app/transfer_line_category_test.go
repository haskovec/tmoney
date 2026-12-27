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

// systemCategories returns the two system categories that a file can have:
// Value Adjustment, which each file open makes, and Transfer, which an older
// file can have. The test writes the Transfer row itself, because no
// production path makes it now.
func systemCategories(t *testing.T, e *currencyEnv) []*category.Category {
	t.Helper()
	transferCat := category.NewSystemCategory("Transfer", category.TypeExpense)
	if err := category.NewRepository(e.db).Create(t.Context(), transferCat); err != nil {
		t.Fatalf("setup: Transfer category: %v", err)
	}
	if _, err := e.svc.Category.EnsureValueAdjustmentCategory(t.Context()); err != nil {
		t.Fatalf("setup: Value Adjustment category: %v", err)
	}
	valueAdj, err := e.svc.Category.GetByName(t.Context(), category.ValueAdjustmentCategoryName, nil)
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
			if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](e.svc.Scheduled.Create(t.Context(), st)); !ok {
				t.Fatal("Create of a schedule with a system category on its transfer line was not refused with *transaction.SystemCategoryTransferError")
			}
			if after := tablesStateNoTimes(t, e.db); after != before {
				t.Fatalf("the refused Create wrote:%s", stateDiff(before, after))
			}

			st = e.lineSchedule(from, to)
			st.Splits[1].CategoryID = types.NullableID{ID: e.groceries.ID, Valid: true}
			if err := e.svc.Scheduled.Create(t.Context(), st); err != nil {
				t.Fatalf("Create with a non-system category on the transfer line: %v", err)
			}
			stored, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			for _, sp := range stored.Splits {
				if sp.IsTransfer() {
					sp.CategoryID = types.NullableID{ID: cat.ID, Valid: true}
				}
			}
			before = tablesStateNoTimes(t, e.db)
			if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](e.svc.Scheduled.Update(t.Context(), stored)); !ok {
				t.Fatal("Update to a system category on the transfer line was not refused with *transaction.SystemCategoryTransferError")
			}
			if after := tablesStateNoTimes(t, e.db); after != before {
				t.Fatalf("the refused Update wrote:%s", stateDiff(before, after))
			}
		})
	}
}

// legacyShapes are the two places where a schedule can carry the category of
// a transfer: the parent of a one-line transfer schedule, and a transfer line
// of a multi-line schedule.
var legacyShapes = []string{"transfer", "split line"}

// legacySystemCategorySchedule writes a schedule of shape whose transfer
// carries cat, past the check of Create, as a file saved before that check
// can hold it: a one-line transfer from before the service checked it, or a
// transfer line from before HIGH-08.
// Each of prepare runs on the schedule before Create.
func legacySystemCategorySchedule(t *testing.T, e *currencyEnv, shape string, from, to *account.Account, cat *category.Category, prepare ...func(*scheduled.Transaction)) *scheduled.Transaction {
	t.Helper()
	st := e.lineSchedule(from, to)
	query := `UPDATE scheduled_split_items SET category_id = CAST(? AS UUID)
		 WHERE scheduled_transaction_id = CAST(? AS UUID) AND transfer_account_id IS NOT NULL`
	if shape == "transfer" {
		st = transferSchedule(from, to)
		query = `UPDATE scheduled_transactions SET category_id = CAST(? AS UUID) WHERE id = CAST(? AS UUID)`
	}
	for _, p := range prepare {
		p(st)
	}
	if err := e.svc.Scheduled.Create(t.Context(), st); err != nil {
		t.Fatalf("setup: schedule: %v", err)
	}
	if _, err := e.db.Conn().ExecContext(t.Context(), query, cat.ID.String(), st.ID.String()); err != nil {
		t.Fatalf("setup: give the transfer a system category: %v", err)
	}
	stored, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	return stored
}

// TestLegacySystemCategorySchedule_UndoWritesBack checks that the undo of a
// delete, a skip and an edit of a schedule saved with a system category on its
// transfer writes it back as it was, for a one-line transfer and for a
// transfer line. Recreate and Revert do not check the category, as they do not
// check the currency (HIGH-05): a refused undo stays on top of the undo stack.
func TestLegacySystemCategorySchedule_UndoWritesBack(t *testing.T) {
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
		{"edit that clears the category", func(e *currencyEnv, st *scheduled.Transaction) undo.Command {
			after := *st
			after.CategoryID = types.NullableID{}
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
		for _, shape := range legacyShapes {
			for _, cmd := range commands {
				t.Run(cat.Name+"/"+shape+"/"+cmd.name, func(t *testing.T) {
					from := e.account(t, account.TypeChecking, "USD")
					to := e.account(t, account.TypeSavings, "USD")
					st := legacySystemCategorySchedule(t, e, shape, from, to, cat)
					saved := tablesStateNoTimes(t, e.db)

					m := undo.NewManager()
					if err := m.Execute(t.Context(), cmd.make(e, st)); err != nil {
						t.Fatalf("%s: %v", cmd.name, err)
					}
					if _, err := m.Undo(t.Context()); err != nil {
						t.Fatalf("undo of the %s: %v", cmd.name, err)
					}
					if after := tablesStateNoTimes(t, e.db); after != saved {
						t.Errorf("the undo did not write the schedule back as it was:%s", stateDiff(saved, after))
					}
				})
			}
		}
	}
}

// TestAutoPost_SkipsSystemCategorySchedule checks that a schedule saved with
// a system category on its transfer, a one-line transfer or a transfer line,
// is skipped with a reason, and does not stop the batch: each post of it is
// refused (by transfer.Service.Create or by CreateWithSplits), and a refusal
// that is not a skip aborted every other schedule's post too. The schedule is
// not advanced and posts nothing. Each case has its own file: a schedule that
// one case leaves due would be in the batch of the next.
func TestAutoPost_SkipsSystemCategorySchedule(t *testing.T) {
	autoPost := func(st *scheduled.Transaction) {
		st.SetOccurrences(1)
		st.SetAutoPost(true)
		st.SetPostLeadDays(0)
	}
	for _, catIndex := range []int{0, 1} {
		for _, shape := range legacyShapes {
			e := newCurrencyEnv(t)
			cat := systemCategories(t, e)[catIndex]
			t.Run(cat.Name+"/"+shape, func(t *testing.T) {
				from := e.account(t, account.TypeChecking, "USD")
				to := e.account(t, account.TypeSavings, "USD")
				other := e.account(t, account.TypeSavings, "USD")

				legacy := legacySystemCategorySchedule(t, e, shape, from, to, cat, autoPost)
				good := transferSchedule(from, other)
				autoPost(good)
				if err := e.svc.Scheduled.Create(t.Context(), good); err != nil {
					t.Fatalf("setup: schedule: %v", err)
				}

				if n, err := e.svc.Scheduled.CountAutoPostDue(t.Context()); err != nil || n != 1 {
					t.Errorf("CountAutoPostDue() = %d, error %v; want 1", n, err)
				}
				summary, err := e.svc.Scheduled.AutoPost(t.Context())
				if err != nil {
					t.Fatalf("AutoPost error = %v, want nil: the schedule is a skip", err)
				}
				var skipped, posted bool
				for _, r := range summary.Results {
					switch r.ScheduledTransactionID {
					case legacy.ID:
						skipped = r.Skipped && r.SkipReason == "transfer with a system category"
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
				rows, err := e.svc.Transaction.ListByAccount(t.Context(), to.ID)
				if err != nil {
					t.Fatalf("ListByAccount: %v", err)
				}
				if len(rows) != 0 {
					t.Errorf("the target account holds %d rows, want 0", len(rows))
				}
				after, err := e.svc.Scheduled.GetByID(t.Context(), legacy.ID)
				if err != nil {
					t.Fatalf("GetByID: %v", err)
				}
				if after.NextDate.String() != legacy.NextDate.String() {
					t.Errorf("the skipped schedule moved from %s to %s", legacy.NextDate, after.NextDate)
				}
			})
		}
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
			if err := e.svc.Account.Create(t.Context(), late); err != nil {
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
			}
			// Create refuses the early schedule now. Recreate writes it as a
			// file saved before that check, or before the account's opening
			// date moved later, can hold it.
			if err := e.svc.Scheduled.Recreate(t.Context(), early); err != nil {
				t.Fatalf("setup: early schedule: %v", err)
			}
			if err := e.svc.Scheduled.Create(t.Context(), good); err != nil {
				t.Fatalf("setup: schedule: %v", err)
			}

			summary, err := e.svc.Scheduled.AutoPost(t.Context())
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
			rows, err := e.svc.Transaction.ListByAccount(t.Context(), from.ID)
			if err != nil {
				t.Fatalf("ListByAccount: %v", err)
			}
			if len(rows) != 1 {
				t.Errorf("the funding account holds %d rows, want 1 (the other schedule's leg)", len(rows))
			}
			after, err := e.svc.Scheduled.GetByID(t.Context(), early.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if after.NextDate.String() != early.NextDate.String() {
				t.Errorf("the skipped schedule moved from %s to %s", early.NextDate, after.NextDate)
			}
		})
	}
}
