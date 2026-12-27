package app

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestSchedulePost_SingleLineRowRules_Property checks that a post of a plain
// (single-line) schedule writes only a row that transaction.Service.Create
// accepts (HIGH-23). The post wrote the row through the repository, past the
// rules of Create, so a manual post with an earlier date, or with an amount
// or an estimate of $0, and any post of a schedule in an investment account,
// wrote a row that no other path can write. It also left an uncategorized row
// without its payee's default category, which the same post through the
// preview (PostWithEdits) gave it.
//
// Each case saves a random plain schedule with Recreate, past the save checks,
// as a file saved before them can hold it: a checking or an investment
// account with a random opening date, a fixed amount, a fixed amount of $0 or
// a variable amount (with no history, a history that gives an estimate, or a
// history that gives an estimate of $0), a payee with or without a default
// category, and a category or none. It then posts the schedule through one of
// the four doors (Post, PostWithDate with a random date, PostWithEdits with
// a random date, and AutoPost), sometimes with an amount override. A model
// gives the outcome:
//
//   - A manual post refuses, in this order, a variable amount with no
//     estimate or an estimate of $0 (*scheduled.AmountRequiredError), a row
//     of $0 (a validation error on the amount), an investment account
//     (*transaction.NotRegularAccountError) and a date before the opening
//     date (*account.DateBeforeOpeningError). A refusal writes nothing.
//   - AutoPost skips, with a reason, the same schedules: a next date before
//     the opening date, an investment account, a fixed amount of $0, and a
//     variable amount with no estimate or an estimate of $0. A skip writes
//     nothing, and the batch goes on.
//   - Any other post writes one row in the account, with the date and the
//     amount of the post and the schedule's category, else its payee's
//     default category, and moves the schedule on.
func TestSchedulePost_SingleLineRowRules_Property(t *testing.T) {
	seeds, cases := uint64(6), 30
	if testing.Short() {
		seeds = 2
	}
	reached := map[string]int{}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			e := newCurrencyEnv(t)
			fx := newSinglePostFixture(t, e)
			rng := rand.New(rand.NewPCG(seed, 0x51a6))
			for i := range cases {
				reached[runSinglePostCase(t, e, fx, rng, i)]++
			}
		})
	}
	// Each outcome of the model must come up, or the test checks less than
	// it says.
	if !testing.Short() && !t.Failed() {
		for _, outcome := range []string{
			"Post: post", "PostWithDate: post", "PostWithEdits: post", "AutoPost: post",
			"Post: amount required", "Post: zero amount", "Post: not regular",
			"PostWithDate: zero amount", "PostWithDate: not regular", "PostWithDate: before opening",
			"PostWithEdits: zero amount", "PostWithEdits: not regular", "PostWithEdits: before opening",
			"AutoPost: occurrence before an account's opening date",
			"AutoPost: register row in an investment account",
			"AutoPost: amount of $0",
			"AutoPost: variable amount with no estimate available",
		} {
			if reached[outcome] == 0 {
				t.Errorf("no case reached %q: %v", outcome, reached)
			}
		}
	}
}

// singlePostFixture holds the payees and the category that the cases share.
type singlePostFixture struct {
	rent        *category.Category
	withDefault *payee.Payee // default category: e.groceries
	noDefault   *payee.Payee
}

func newSinglePostFixture(t *testing.T, e *currencyEnv) *singlePostFixture {
	t.Helper()
	fx := &singlePostFixture{rent: category.NewCategory("Rent", category.TypeExpense)}
	if err := e.svc.Category.Create(t.Context(), fx.rent); err != nil {
		t.Fatalf("setup: create category: %v", err)
	}
	fx.withDefault = payee.NewPayee("Cedar Market")
	fx.withDefault.DefaultCategoryID = types.NullableID{ID: e.groceries.ID, Valid: true}
	fx.noDefault = payee.NewPayee("Contoso Utilities")
	for _, p := range []*payee.Payee{fx.withDefault, fx.noDefault} {
		if err := payee.NewRepository(e.db).Create(t.Context(), p); err != nil {
			t.Fatalf("setup: create payee: %v", err)
		}
	}
	return fx
}

var (
	singlePostDoors   = []string{"Post", "PostWithDate", "PostWithEdits", "AutoPost"}
	singlePostAmounts = []string{"fixed", "zero", "variable"}
	// singlePostHistories are the rows of the payee that a variable amount
	// estimates from (the last two). Each average is exact to the cent.
	singlePostHistories = map[string][]string{
		"none":     nil,
		"estimate": {"-50.00", "-70.00"},
		"zero":     {"-50.00", "50.00"},
	}
	singlePostHistoryKinds = []string{"none", "estimate", "zero"}
)

// runSinglePostCase draws one case, runs it and checks it against the model.
// It gives the door and the outcome of the model ("post", or the refusal or
// the skip).
func runSinglePostCase(t *testing.T, e *currencyEnv, fx *singlePostFixture, rng *rand.Rand, i int) string {
	t.Helper()
	day := func(spread int) types.Date { return curDate.AddDays(rng.IntN(2*spread+1) - spread) }
	door := singlePostDoors[rng.IntN(len(singlePostDoors))]
	amountKind := singlePostAmounts[rng.IntN(len(singlePostAmounts))]
	history := "none"
	if amountKind == "variable" {
		history = singlePostHistoryKinds[rng.IntN(len(singlePostHistoryKinds))]
	}
	ownType := account.TypeChecking
	if rng.IntN(4) == 0 {
		ownType = account.TypeInvestment
	}
	next := day(2)
	date := next
	if door == "PostWithDate" || door == "PostWithEdits" {
		date = day(4)
	}

	// A payee is required for a variable amount: the estimate reads its rows.
	var p *payee.Payee
	switch rng.IntN(3) {
	case 0:
		p = fx.withDefault
	case 1:
		p = fx.noDefault
	}
	if amountKind == "variable" && p == nil {
		p = fx.noDefault
	}
	withCategory := rng.IntN(2) == 0

	var override *types.Money
	if door != "AutoPost" {
		switch rng.IntN(3) {
		case 0:
			m := types.ZeroMoney
			override = &m
		case 1:
			m := types.MustNewMoney("-25.00")
			override = &m
		}
	}

	own := e.openingDateAccount(t, ownType, day(3))
	var st *scheduled.Transaction
	switch amountKind {
	case "fixed":
		st = scheduled.NewTransactionWithAmount(own.ID, scheduled.FrequencyMonthly, next, types.MustNewMoney("-100.00"))
	case "zero":
		st = scheduled.NewTransactionWithAmount(own.ID, scheduled.FrequencyMonthly, next, types.ZeroMoney)
	default:
		st = scheduled.NewTransaction(own.ID, scheduled.FrequencyMonthly, next)
		st.SetAmountEstimateCount(2)
	}
	if p != nil {
		st.SetPayee(p.ID)
	}
	if withCategory {
		st.SetCategory(fx.rent.ID)
	}
	if door == "AutoPost" {
		st.SetAutoPost(true)
		st.SetPostLeadDays(0)
		st.SetOccurrences(1)
	}
	if err := e.svc.Scheduled.Recreate(t.Context(), st); err != nil {
		t.Fatalf("case %d: setup: Recreate: %v", i, err)
	}
	// The payee's history, written past the service, so that it can be in
	// an investment account too, as a file saved before HIGH-23 can hold it.
	for _, amt := range singlePostHistories[history] {
		row := transaction.NewTransaction(own.ID, curOpen.AddDays(-30), types.MustNewMoney(amt))
		row.SetPayee(p.ID)
		if err := transaction.NewRepository(e.db).Create(t.Context(), row); err != nil {
			t.Fatalf("case %d: setup: history row: %v", i, err)
		}
	}

	// The model.
	var estimate *types.Money
	if history == "estimate" {
		m := types.MustNewMoney("-60.00")
		estimate = &m
	}
	stored := st.Amount.Money
	var amount types.Money
	want := "" // the refusal or the skip; "" is a post
	switch door {
	case "AutoPost":
		switch {
		case next.Before(own.OpeningDate):
			want = "occurrence before an account's opening date"
		case ownType.IsInvestmentType():
			want = "register row in an investment account"
		case amountKind == "zero":
			want = "amount of $0"
		case amountKind == "variable" && estimate == nil:
			want = "variable amount with no estimate available"
		case amountKind == "variable":
			amount = *estimate
		default:
			amount = stored
		}
	default:
		switch {
		case override != nil:
			amount = *override
		case amountKind == "variable" && estimate == nil:
			if door == "PostWithEdits" {
				// The preview asks the user for the amount.
				amount = types.MustNewMoney("-25.00")
			} else {
				want = "amount required"
			}
		case amountKind == "variable":
			amount = *estimate
		default:
			amount = stored
		}
		switch {
		case want != "":
		case amount.IsZero():
			want = "zero amount"
		case ownType.IsInvestmentType():
			want = "not regular"
		case date.Before(own.OpeningDate):
			want = "before opening"
		}
	}
	var wantCategory types.NullableID
	switch {
	case withCategory:
		wantCategory = types.NullableID{ID: fx.rent.ID, Valid: true}
	case p != nil && p.HasDefaultCategory():
		wantCategory = p.DefaultCategoryID
	}

	desc := fmt.Sprintf("case %d: %s of a %s schedule (history %s, override %v) in a %s account that opens %s, next %s, date %s, payee %v, category %v",
		i, door, amountKind, history, override, ownType, own.OpeningDate, next, date, p != nil, withCategory)

	before := tablesState(t, e.db)
	rowsBefore := accountRows(t, e, own.ID)
	// A refusal and a skip write nothing. The schedules of earlier cases
	// that AutoPost skipped are skipped again, and write nothing either.
	assertNothingWritten := func(what string) {
		t.Helper()
		if after := tablesState(t, e.db); after != before {
			t.Fatalf("%s: the %s wrote:\nbefore:\n%s\nafter:\n%s", desc, what, before, after)
		}
		assertScheduleKept(t, e, desc, st)
	}

	if door == "AutoPost" {
		result, err := autoPostResult(e, st.ID)
		if err != nil {
			t.Fatalf("%s: %v", desc, err)
		}
		if want != "" {
			if !result.Skipped || result.SkipReason != want {
				t.Fatalf("%s: result %+v, want a skip with reason %q", desc, result, want)
			}
			assertNothingWritten("skip")
			return door + ": " + want
		}
		if result.Skipped {
			t.Fatalf("%s: skipped (%q), want a post", desc, result.SkipReason)
		}
	} else {
		err := postSingleThrough(e, door, st, date, amount, override)
		if want != "" {
			if !refusedAs(err, want) {
				t.Fatalf("%s: error = %v, want refusal %q", desc, err, want)
			}
			assertNothingWritten("refused post")
			return door + ": " + want
		}
		if err != nil {
			t.Fatalf("%s: error = %v, want a post", desc, err)
		}
	}

	rows := accountRows(t, e, own.ID)
	if len(rows) != len(rowsBefore)+1 {
		t.Fatalf("%s: the post wrote %d row(s), want 1", desc, len(rows)-len(rowsBefore))
	}
	posted := newRow(rows, rowsBefore)
	if !posted.Date.Equal(date) || !posted.Amount.Equal(amount) || !sameID(posted.CategoryID, wantCategory) {
		t.Fatalf("%s: posted row date %s, amount %s, category %v; want %s, %s, %v",
			desc, posted.Date, posted.Amount, posted.CategoryID, date, amount, wantCategory)
	}
	after, gerr := e.svc.Scheduled.GetByID(t.Context(), st.ID)
	if gerr != nil {
		t.Fatalf("%s: GetByID: %v", desc, gerr)
	}
	if after.NextDate.Equal(st.NextDate) && !after.IsCompleted() {
		t.Fatalf("%s: the post did not move the schedule on", desc)
	}
	return door + ": post"
}

// postSingleThrough posts st through a manual door. amount is the row amount
// that PostWithEdits writes (the preview builds the row); override is the
// amount that Post and PostWithDate are given.
func postSingleThrough(e *currencyEnv, door string, st *scheduled.Transaction, date types.Date, amount types.Money, override *types.Money) error {
	switch door {
	case "Post":
		_, err := e.svc.Scheduled.Post(context.Background(), st.ID, override)
		return err
	case "PostWithDate":
		_, err := e.svc.Scheduled.PostWithDate(context.Background(), st.ID, date, override)
		return err
	default:
		row := transaction.NewTransaction(st.AccountID, date, amount)
		if st.HasPayee() {
			row.SetPayee(st.PayeeID.ID)
		}
		if st.HasCategory() {
			row.SetCategory(st.CategoryID.ID)
		}
		_, err := e.svc.Scheduled.PostWithEdits(context.Background(), st.ID, row, nil)
		return err
	}
}

// autoPostResult runs AutoPost and gives the result of the schedule id. An
// AutoPost error is a failure: a schedule that cannot post is a skip, and a
// refusal that is not a skip stops every other schedule's post too.
func autoPostResult(e *currencyEnv, id types.ID) (scheduled.AutoPostResult, error) {
	summary, err := e.svc.Scheduled.AutoPost(context.Background())
	if err != nil {
		return scheduled.AutoPostResult{}, fmt.Errorf("AutoPost error = %w, want nil: a schedule that cannot post is a skip", err)
	}
	for _, r := range summary.Results {
		if r.ScheduledTransactionID == id {
			return r, nil
		}
	}
	return scheduled.AutoPostResult{}, fmt.Errorf("AutoPost gave no result for the schedule: %+v", summary.Results)
}

// refusedAs reports whether err is the refusal that the model names.
func refusedAs(err error, want string) bool {
	switch want {
	case "amount required":
		_, ok := errors.AsType[*scheduled.AmountRequiredError](err)
		return ok
	case "zero amount":
		verr, ok := errors.AsType[*types.ServiceValidationError](err)
		return ok && slices.ContainsFunc(verr.Errors, func(v types.ValidationError) bool { return v.Field == "amount" })
	case "not regular":
		_, ok := errors.AsType[*transaction.NotRegularAccountError](err)
		return ok
	case "before opening":
		_, ok := errors.AsType[*account.DateBeforeOpeningError](err)
		return ok
	}
	return false
}

// assertScheduleKept fails unless the stored schedule still has st's next
// date and is not completed.
func assertScheduleKept(t *testing.T, e *currencyEnv, desc string, st *scheduled.Transaction) {
	t.Helper()
	after, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
	if err != nil {
		t.Fatalf("%s: GetByID: %v", desc, err)
	}
	if !after.NextDate.Equal(st.NextDate) || after.IsCompleted() {
		t.Fatalf("%s: the schedule moved from %s to %s (completed %v)", desc, st.NextDate, after.NextDate, after.IsCompleted())
	}
}

// accountRows lists the register rows of the account id, past the service.
func accountRows(t *testing.T, e *currencyEnv, id types.ID) []*transaction.Transaction {
	t.Helper()
	rows, err := transaction.NewRepository(e.db).ListByAccount(t.Context(), id)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	return rows
}

// newRow gives the row of rows whose ID is not in before.
func newRow(rows, before []*transaction.Transaction) *transaction.Transaction {
	seen := make(map[types.ID]bool, len(before))
	for _, r := range before {
		seen[r.ID] = true
	}
	for _, r := range rows {
		if !seen[r.ID] {
			return r
		}
	}
	return nil
}

// sameID reports whether a and b hold the same value: both unset, or both set
// to the same ID.
func sameID(a, b types.NullableID) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.ID == b.ID
}
