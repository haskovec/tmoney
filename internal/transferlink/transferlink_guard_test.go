package transferlink

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

func (e *linkTestEnv) newAccount(t *testing.T, name string, typ account.Type) *account.Account {
	t.Helper()
	a := account.NewAccount(name, typ, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := e.accountRepo.Create(t.Context(), a); err != nil {
		t.Fatalf("create account %q: %v", name, err)
	}
	return a
}

// valueAdjustment returns the Value Adjustment system category, made if the
// database does not have it.
func (e *linkTestEnv) valueAdjustment(t *testing.T) *category.Category {
	t.Helper()
	cat, err := e.catRepo.GetByName(t.Context(), category.ValueAdjustmentCategoryName, nil)
	if err == nil {
		return cat
	}
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Fatalf("look up %q: %v", category.ValueAdjustmentCategoryName, err)
	}
	cat = category.NewSystemCategory(category.ValueAdjustmentCategoryName, category.TypeExpense)
	if err := e.catRepo.Create(t.Context(), cat); err != nil {
		t.Fatalf("create %q: %v", category.ValueAdjustmentCategoryName, err)
	}
	return cat
}

// TestFindUnlinked_SkipsSystemCategoryRows pins that a row with a system
// category is not a candidate. A Value Adjustment in an asset account is a
// revaluation, not half of a transfer: paired with a payment of the same amount,
// it was a clean candidate, and the link labeled both legs with the system
// category, which no transfer may carry.
func TestFindUnlinked_SkipsSystemCategoryRows(t *testing.T) {
	env := newLinkTestEnv(t)
	house := env.newAccount(t, "House", account.TypeAsset)
	revaluation := env.newTxn(t, house.ID, "15000.00", env.valueAdjustment(t))
	payment := env.newTxn(t, env.checking.ID, "-15000.00", nil)

	res, err := env.svc.FindUnlinked(t.Context(), DefaultMaxDateDiffDays)
	if err != nil {
		t.Fatalf("FindUnlinked: %v", err)
	}
	if len(res.Clean) != 0 || len(res.Ambiguous) != 0 {
		t.Fatalf("candidates = %d clean, %d ambiguous; want none", len(res.Clean), len(res.Ambiguous))
	}
	if res.Scanned != 1 {
		t.Errorf("Scanned = %d, want 1 (the payment, not the revaluation)", res.Scanned)
	}
	for _, id := range []types.ID{revaluation.ID, payment.ID} {
		row, err := env.txnRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("reload %s: %v", id, err)
		}
		if row.TransferID.Valid {
			t.Errorf("row %s was linked", id)
		}
	}
}

// TestLink_StaleCandidate_Refused changes one row of a clean candidate after
// the scan, in each way that makes the pair no transfer, and pins that Link
// refuses the candidate and writes nothing of it. The check used to read the
// candidate's structs, which still showed the rows as the scan saw them.
func TestLink_StaleCandidate_Refused(t *testing.T) {
	cases := []struct {
		name   string
		change func(t *testing.T, env *linkTestEnv, from, to *transaction.Transaction)
		want   func(err error) bool
	}{
		{
			name: "to row voided",
			change: func(t *testing.T, env *linkTestEnv, _, to *transaction.Transaction) {
				if err := env.txnRepo.UpdateStatus(t.Context(), to.ID, transaction.StatusVoid); err != nil {
					t.Fatalf("void: %v", err)
				}
			},
			want: isErr[*transfer.NotLinkableError],
		},
		{
			name: "from row linked to another row",
			change: func(t *testing.T, env *linkTestEnv, from, _ *transaction.Transaction) {
				third := env.newAccount(t, "Credit Union", account.TypeChecking)
				other := env.newTxn(t, third.ID, "100.00", nil)
				if _, err := env.linker.LinkExisting(t.Context(), from.ID, other.ID); err != nil {
					t.Fatalf("link to another row: %v", err)
				}
			},
			want: isErr[*transfer.NotLinkableError],
		},
		{
			name: "to row given splits",
			change: func(t *testing.T, env *linkTestEnv, _, to *transaction.Transaction) {
				food := env.newCategory(t, "Food")
				for _, amount := range []string{"60.00", "40.00"} {
					if err := env.splitRepo.Create(t.Context(), transaction.NewSplit(to.ID, food.ID, types.MustNewMoney(amount))); err != nil {
						t.Fatalf("create split: %v", err)
					}
				}
			},
			want: isErr[*transfer.NotLinkableError],
		},
		{
			name: "to account closed",
			change: func(t *testing.T, env *linkTestEnv, _, _ *transaction.Transaction) {
				env.savings.Active = false
				if err := env.accountRepo.Update(t.Context(), env.savings); err != nil {
					t.Fatalf("close savings: %v", err)
				}
			},
			want: isErr[*account.AccountClosedError],
		},
		{
			name: "to amount edited",
			change: func(t *testing.T, env *linkTestEnv, _, to *transaction.Transaction) {
				row, err := env.txnRepo.GetByID(t.Context(), to.ID)
				if err != nil {
					t.Fatalf("reload to: %v", err)
				}
				row.Amount = types.MustNewMoney("90.00")
				if err := env.txnRepo.Update(t.Context(), row); err != nil {
					t.Fatalf("edit amount: %v", err)
				}
			},
			want: isErr[*transfer.UnmatchedAmountsError],
		},
		{
			name: "to row given a system category",
			change: func(t *testing.T, env *linkTestEnv, _, to *transaction.Transaction) {
				row, err := env.txnRepo.GetByID(t.Context(), to.ID)
				if err != nil {
					t.Fatalf("reload to: %v", err)
				}
				row.SetCategory(env.valueAdjustment(t).ID)
				if err := env.txnRepo.Update(t.Context(), row); err != nil {
					t.Fatalf("re-categorize: %v", err)
				}
			},
			want: isErr[*transaction.SystemCategoryTransferError],
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newLinkTestEnv(t)
			bills := env.newCategory(t, "Bills")
			from := env.newTxn(t, env.checking.ID, "-100.00", bills)
			to := env.newTxn(t, env.savings.ID, "100.00", nil)

			res, err := env.svc.FindUnlinked(t.Context(), DefaultMaxDateDiffDays)
			if err != nil {
				t.Fatalf("FindUnlinked: %v", err)
			}
			if len(res.Clean) != 1 {
				t.Fatalf("expected 1 clean candidate, got %d", len(res.Clean))
			}
			tc.change(t, env, from, to)
			fromBefore, toBefore := env.render(t, from.ID), env.render(t, to.ID)

			linked, errs := env.svc.Link(t.Context(), res.Clean)
			if linked != 0 || len(errs) != 1 {
				t.Fatalf("Link = %d linked, errors %v; want 0 linked and 1 error", linked, errs)
			}
			if !tc.want(errs[0]) {
				t.Errorf("Link error = %v, want the refusal for %q", errs[0], tc.name)
			}
			if got := env.render(t, from.ID); got != fromBefore {
				t.Errorf("from row written:\nbefore %s\nafter  %s", fromBefore, got)
			}
			if got := env.render(t, to.ID); got != toBefore {
				t.Errorf("to row written:\nbefore %s\nafter  %s", toBefore, got)
			}
			if c := res.Clean[0]; c.From.TransferID.Valid || c.To.TransferID.Valid {
				t.Errorf("a refused candidate's structs got a transfer link")
			}
		})
	}
}

// TestLink_CategoryFromRowsAtLink re-categorizes a row of a clean candidate
// after the scan, and pins that the link takes the pair's category from the
// rows as they are at the link. The scan saw only the To row categorized, so a
// choice made from the scan put the To row's category over the From row's new
// one; the outflow (From) row's category wins.
func TestLink_CategoryFromRowsAtLink(t *testing.T) {
	env := newLinkTestEnv(t)
	bills := env.newCategory(t, "Bills")
	groceries := env.newCategory(t, "Groceries")
	from := env.newTxn(t, env.checking.ID, "-100.00", nil)
	to := env.newTxn(t, env.savings.ID, "100.00", bills)

	res, err := env.svc.FindUnlinked(t.Context(), DefaultMaxDateDiffDays)
	if err != nil {
		t.Fatalf("FindUnlinked: %v", err)
	}
	if len(res.Clean) != 1 {
		t.Fatalf("expected 1 clean candidate, got %d", len(res.Clean))
	}
	row, err := env.txnRepo.GetByID(t.Context(), from.ID)
	if err != nil {
		t.Fatalf("reload from: %v", err)
	}
	row.SetCategory(groceries.ID)
	if err := env.txnRepo.Update(t.Context(), row); err != nil {
		t.Fatalf("re-categorize from: %v", err)
	}

	linked, errs := env.svc.Link(t.Context(), res.Clean)
	if linked != 1 || len(errs) != 0 {
		t.Fatalf("Link = %d linked, errors %v; want 1 linked", linked, errs)
	}
	want := types.NullableID{ID: groceries.ID, Valid: true}
	for _, id := range []types.ID{from.ID, to.ID} {
		row, err := env.txnRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("reload %s: %v", id, err)
		}
		assertCategory(t, row, want, id.String())
	}
}

// render writes out the fields of a row that a link could write.
func (e *linkTestEnv) render(t *testing.T, id types.ID) string {
	t.Helper()
	row, err := e.txnRepo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("reload %s: %v", id, err)
	}
	return fmt.Sprintf("%s %s %s %v %v %v %s", row.Amount.String(), row.Status, row.Date,
		row.CategoryID, row.TransferID, row.TransferAccountID, row.UpdatedAt)
}

func isErr[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

// newAccountIn is newAccount in the given currency.
func (e *linkTestEnv) newAccountIn(t *testing.T, name string, typ account.Type, currency string) *account.Account {
	t.Helper()
	a := account.NewAccount(name, typ, currency, types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := e.accountRepo.Create(t.Context(), a); err != nil {
		t.Fatalf("create account %q: %v", name, err)
	}
	return a
}

// TestFindUnlinked_OneCurrencyOnly pins that a candidate joins two accounts of
// one currency (HIGH-05). -100 USD and +100 EUR sum to zero only as numbers:
// they were a clean candidate, and the link made a transfer at a rate of 1.
// The other-currency row is not a candidate at all, so it does not make the
// same-currency pair ambiguous either. Codes that differ only in case are one
// currency.
func TestFindUnlinked_OneCurrencyOnly(t *testing.T) {
	for _, partner := range []string{"USD", "usd", "EUR", "JPY"} {
		t.Run("partner "+partner, func(t *testing.T) {
			env := newLinkTestEnv(t)
			other := env.newAccountIn(t, "Other", account.TypeSavings, partner)
			out := env.newTxn(t, env.checking.ID, "-100.00", nil)
			in := env.newTxn(t, other.ID, "100.00", nil)

			res, err := env.svc.FindUnlinked(t.Context(), DefaultMaxDateDiffDays)
			if err != nil {
				t.Fatalf("FindUnlinked: %v", err)
			}
			if len(res.Ambiguous) != 0 {
				t.Errorf("ambiguous = %d, want 0", len(res.Ambiguous))
			}
			if !account.SameCurrency(env.checking, other) {
				if len(res.Clean) != 0 {
					t.Errorf("clean = %d, want 0: USD and %s are two currencies", len(res.Clean), partner)
				}
				return
			}
			if len(res.Clean) != 1 || res.Clean[0].From.ID != out.ID || res.Clean[0].To.ID != in.ID {
				t.Fatalf("clean = %+v, want the one pair %s -> %s", res.Clean, out.ID, in.ID)
			}
		})
	}

	t.Run("other-currency row beside a same-currency pair", func(t *testing.T) {
		env := newLinkTestEnv(t)
		euro := env.newAccountIn(t, "Euro Savings", account.TypeSavings, "EUR")
		out := env.newTxn(t, env.checking.ID, "-100.00", nil)
		in := env.newTxn(t, env.savings.ID, "100.00", nil)
		env.newTxn(t, euro.ID, "100.00", nil)

		res, err := env.svc.FindUnlinked(t.Context(), DefaultMaxDateDiffDays)
		if err != nil {
			t.Fatalf("FindUnlinked: %v", err)
		}
		if len(res.Ambiguous) != 0 {
			t.Errorf("ambiguous = %d, want 0: the EUR row is no candidate", len(res.Ambiguous))
		}
		if len(res.Clean) != 1 || res.Clean[0].From.ID != out.ID || res.Clean[0].To.ID != in.ID {
			t.Fatalf("clean = %+v, want the one USD pair", res.Clean)
		}
	})
}
