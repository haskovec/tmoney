package scheduled

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"testing/quick"
	"time"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestAverageToCents pins the rounding rule of a variable-amount estimate: the
// mean of the amounts, rounded to the cent, half away from zero, as
// types.Money.Format rounds. No amounts, or a mean that rounds to $0.00, give
// no estimate: a $0 row is not a valid transaction.
func TestAverageToCents(t *testing.T) {
	tests := []struct {
		name    string
		amounts []string
		want    string // "" means no estimate
	}{
		{"one amount", []string{"-42.17"}, "-42.17"},
		{"exact mean", []string{"-100.00", "-120.00", "-110.00"}, "-110.00"},
		{"thirds round to the cent", []string{"-100.00", "-100.00", "-101.00"}, "-100.33"},
		{"two thirds round away from zero", []string{"-100.00", "-101.00", "-101.00"}, "-100.67"},
		{"positive half cent rounds up", []string{"0.12", "0.13"}, "0.13"},
		{"negative half cent rounds down", []string{"-0.12", "-0.13"}, "-0.13"},
		{"four places", []string{"-10.0049"}, "-10.00"},
		{"four places at a half cent", []string{"-10.0050"}, "-10.01"},
		{"mean of four-place amounts", []string{"-33.3333", "-33.3333", "-33.3334"}, "-33.33"},
		{"no amounts", nil, ""},
		{"mean of zero", []string{"-25.00", "25.00"}, ""},
		{"mean below half a cent", []string{"-0.0049"}, ""},
		{"mean of half a cent", []string{"-0.0050"}, "-0.01"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			amounts := make([]types.Money, len(tt.amounts))
			for i, a := range tt.amounts {
				amounts[i] = types.MustNewMoney(a)
			}
			got := averageToCents(amounts)
			if tt.want == "" {
				if got != nil {
					t.Fatalf("averageToCents(%v) = %s, want no estimate", tt.amounts, got)
				}
				return
			}
			if got == nil {
				t.Fatalf("averageToCents(%v) = no estimate, want %s", tt.amounts, tt.want)
			}
			if !got.Equal(types.MustNewMoney(tt.want)) {
				t.Errorf("averageToCents(%v) = %s, want %s", tt.amounts, got, tt.want)
			}
		})
	}
}

// TestAverageToCents_Property checks the rule on random amounts at the 4
// places that transactions.amount keeps: the estimate has at most 2 places,
// it is within half a cent of the exact mean, a mean exactly half a cent from
// two cents goes to the one away from zero, and there is no estimate exactly
// when there are no amounts or the estimate would be $0.00.
func TestAverageToCents_Property(t *testing.T) {
	halfCent := alpacadecimal.New(5, -3)
	prop := func(raw []int32) bool {
		amounts := make([]types.Money, len(raw))
		sum := alpacadecimal.Zero
		for i, r := range raw {
			// Up to ±$214,748.3647 at 4 places.
			amounts[i] = types.NewMoneyFromDecimal(alpacadecimal.New(int64(r), -4))
			sum = sum.Add(amounts[i].Decimal())
		}
		got := averageToCents(amounts)
		if len(raw) == 0 {
			return got == nil
		}
		// The exact mean, compared without a division: n·estimate against the sum.
		n := alpacadecimal.NewFromInt(int64(len(raw)))
		if got == nil {
			// No estimate: the mean is strictly inside (-half cent, +half cent).
			return sum.Abs().LessThan(halfCent.Mul(n))
		}
		est := got.Decimal()
		if est.IsZero() || !est.Equal(est.Round(2)) {
			return false
		}
		diff := est.Mul(n).Sub(sum) // n · (estimate − mean)
		bound := halfCent.Mul(n)
		switch diff.Abs().Cmp(bound) {
		case 1:
			return false // more than half a cent from the mean
		case 0:
			// Exactly half a cent: the estimate is the cent away from zero.
			return est.Abs().Mul(n).GreaterThan(sum.Abs())
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 5000}); err != nil {
		t.Fatal(err)
	}
}

// estimateRow is one row of the model ledger of TestEstimate_Property.
type estimateRow struct {
	date   types.Date
	amount types.Money
	void   bool
}

// expectedEstimate is the model of the estimate: the newest count rows that
// are not void, by date, averaged and rounded with averageToCents.
func expectedEstimate(rows []estimateRow, count int) *types.Money {
	live := make([]estimateRow, 0, len(rows))
	for _, r := range rows {
		if !r.void {
			live = append(live, r)
		}
	}
	slices.SortFunc(live, func(a, b estimateRow) int { return b.date.Time().Compare(a.date.Time()) })
	amounts := make([]types.Money, 0, count)
	for _, r := range live[:min(count, len(live))] {
		amounts = append(amounts, r.amount)
	}
	return averageToCents(amounts)
}

// randomEstimateAmount gives a nonzero amount at 2 places or, one time in
// four, at 4 places (an import can store those), mostly money out.
func randomEstimateAmount(rng *rand.Rand) types.Money {
	exp, maxUnits := int32(-2), 30_000 // up to $300.00
	if rng.IntN(4) == 0 {
		exp, maxUnits = -4, 3_000_000
	}
	units := int64(1 + rng.IntN(maxUnits))
	if rng.IntN(5) != 0 {
		units = -units
	}
	return types.NewMoneyFromDecimal(alpacadecimal.New(units, exp))
}

// TestEstimate_Property gives random ledgers to variable-amount schedules and
// checks that the manual post and the auto-post write the model's estimate, or
// refuse (manual) and skip (auto) when the model has none. Each ledger mixes
// cleared, uncleared and reconciled rows with void rows ($0, as a void leaves
// them), and rows of the same payee in another account and of another payee in
// the same account, which the estimate must not read. Each case has its own
// account and payee, so the cases share one database. The seed of each case
// is its number, so every run checks the same ledgers and a failure names
// the case that gives it again.
func TestEstimate_Property(t *testing.T) {
	svc, accountRepo, payeeRepo, _ := createTestScheduledTransactionService(t)
	txnRepo := transaction.NewRepository(svc.db)

	base := types.NewDate(2024, time.January, 1)
	write := func(acctID, payeeID types.ID, date types.Date, amount types.Money, status transaction.Status) {
		t.Helper()
		txn := transaction.NewTransactionWithPayee(acctID, date, amount, payeeID)
		txn.Status = status
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("write row: %v", err)
		}
	}
	liveStatuses := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared, transaction.StatusReconciled}

	for c := range 40 {
		rng := rand.New(rand.NewPCG(uint64(c), 24))
		acct := createTestAccountForScheduled(t, accountRepo, fmt.Sprintf("Checking %d", c))
		other := createTestAccountForScheduled(t, accountRepo, fmt.Sprintf("Savings %d", c))
		py := payee.NewPayee(fmt.Sprintf("Utility %d", c))
		otherPayee := payee.NewPayee(fmt.Sprintf("Grocer %d", c))
		for _, p := range []*payee.Payee{py, otherPayee} {
			if err := payeeRepo.Create(t.Context(), p); err != nil {
				t.Fatalf("create payee: %v", err)
			}
		}

		// The rows of the payee in the account, each on its own date in a
		// 60-day window, so the order by date is the only order.
		var rows []estimateRow
		for _, day := range rng.Perm(60)[:rng.IntN(9)] {
			r := estimateRow{date: base.AddDays(day), amount: randomEstimateAmount(rng)}
			status := liveStatuses[rng.IntN(len(liveStatuses))]
			if rng.IntN(3) == 0 {
				r.void, r.amount, status = true, types.ZeroMoney, transaction.StatusVoid
			}
			write(acct.ID, py.ID, r.date, r.amount, status)
			rows = append(rows, r)
		}
		// Rows that the estimate must not read, dated after all of the above.
		for range rng.IntN(3) {
			write(other.ID, py.ID, base.AddDays(60+rng.IntN(30)), randomEstimateAmount(rng), transaction.StatusCleared)
			write(acct.ID, otherPayee.ID, base.AddDays(60+rng.IntN(30)), randomEstimateAmount(rng), transaction.StatusCleared)
		}

		count := 1 + rng.IntN(6)
		newSchedule := func(next types.Date, auto bool) *Transaction {
			st := NewTransaction(acct.ID, FrequencyMonthly, next)
			st.SetPayee(py.ID)
			st.SetAmountEstimateCount(count)
			st.SetOccurrences(1)
			st.SetAutoPost(auto)
			if err := svc.Create(t.Context(), st); err != nil {
				t.Fatalf("create schedule: %v", err)
			}
			return st
		}

		// Auto-post first. Its occurrence is dated before every row, so a row
		// that it posts is the oldest row of the ledger.
		autoSt := newSchedule(base.AddDays(-1-c), true)
		want := expectedEstimate(rows, count)
		if got, err := svc.EstimateAmount(t.Context(), autoSt.ID); err != nil || !sameEstimate(got, want) {
			t.Fatalf("case %d: EstimateAmount = %v, %v; want %v (rows %v, count %d)", c, got, err, want, rows, count)
		}
		summary, err := svc.AutoPost(t.Context())
		if err != nil {
			t.Fatalf("case %d: AutoPost: %v", c, err)
		}
		result := resultFor(summary, autoSt.ID)
		switch {
		case want == nil:
			if result == nil || !result.Skipped || len(result.Transactions) != 0 {
				t.Fatalf("case %d: auto-post with no estimate = %+v, want a skip", c, result)
			}
		case result == nil || result.Skipped || len(result.Transactions) != 1:
			t.Fatalf("case %d: auto-post = %+v, want one row of %s", c, result, want)
		default:
			if got := result.Transactions[0].Amount; !got.Equal(*want) {
				t.Fatalf("case %d: auto-posted %s, want %s", c, got, want)
			}
			rows = append(rows, estimateRow{date: autoSt.NextDate, amount: *want})
		}

		// Then a manual post, which sees the auto-posted row too.
		manualSt := newSchedule(base.AddDays(90), false)
		want = expectedEstimate(rows, count)
		posted, err := svc.Post(t.Context(), manualSt.ID, nil)
		if want == nil {
			if _, ok := errors.AsType[*AmountRequiredError](err); !ok {
				t.Fatalf("case %d: manual post with no estimate = %v, %v; want AmountRequiredError", c, posted, err)
			}
			continue
		}
		if err != nil {
			t.Fatalf("case %d: manual post: %v", c, err)
		}
		if !posted.Amount.Equal(*want) {
			t.Fatalf("case %d: manually posted %s, want %s", c, posted.Amount, want)
		}
	}
}

// sameEstimate compares two estimates, either of which may be "none".
func sameEstimate(a, b *types.Money) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

// resultFor finds the auto-post result of one schedule.
func resultFor(summary *AutoPostSummary, id types.ID) *AutoPostResult {
	for i := range summary.Results {
		if summary.Results[i].ScheduledTransactionID == id {
			return &summary.Results[i]
		}
	}
	return nil
}

// TestEstimateAmount_SkipsVoidRows is the defect of HIGH-24 by example: two
// charges and a voided one. The void's $0 used to pull the average of the
// last three rows to -73.33; the estimate is the mean of the two charges.
func TestEstimateAmount_SkipsVoidRows(t *testing.T) {
	svc, accountRepo, payeeRepo, _ := createTestScheduledTransactionService(t)
	acct := createTestAccountForScheduled(t, accountRepo, "Checking")
	py := payee.NewPayee("Electric Company")
	if err := payeeRepo.Create(t.Context(), py); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	seedEstimateRows(t, svc, acct, py, []seedRow{
		{"2024-01-15", "-100.00", transaction.StatusCleared},
		{"2024-02-15", "-120.00", transaction.StatusCleared},
		{"2024-03-15", "0", transaction.StatusVoid},
	})

	st := NewTransaction(acct.ID, FrequencyMonthly, types.NewDate(2024, time.April, 15))
	st.SetPayee(py.ID)
	st.SetAmountEstimateCount(3)
	if err := svc.Create(t.Context(), st); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	got, err := svc.EstimateAmount(t.Context(), st.ID)
	if err != nil {
		t.Fatalf("EstimateAmount() error = %v", err)
	}
	if want := types.MustNewMoney("-110.00"); got == nil || !got.Equal(want) {
		t.Fatalf("EstimateAmount() = %v, want %s", got, want)
	}
}

// TestEstimateAmount_OnlyVoidRows_NoEstimate: a payee whose only rows are
// void has no estimate, so a manual post asks for an amount and the
// auto-post skips the schedule. The average of the voids used to post a $0
// row.
func TestEstimateAmount_OnlyVoidRows_NoEstimate(t *testing.T) {
	svc, accountRepo, payeeRepo, _ := createTestScheduledTransactionService(t)
	acct := createTestAccountForScheduled(t, accountRepo, "Checking")
	py := payee.NewPayee("Gym")
	if err := payeeRepo.Create(t.Context(), py); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	seedEstimateRows(t, svc, acct, py, []seedRow{
		{"2024-01-15", "0", transaction.StatusVoid},
		{"2024-02-15", "0", transaction.StatusVoid},
	})

	newSched := func(auto bool) *Transaction {
		st := NewTransaction(acct.ID, FrequencyMonthly, types.NewDate(2024, time.March, 15))
		st.SetPayee(py.ID)
		st.SetAmountEstimateCount(2)
		st.SetAutoPost(auto)
		if err := svc.Create(t.Context(), st); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
		return st
	}

	manual := newSched(false)
	if got, err := svc.EstimateAmount(t.Context(), manual.ID); err != nil || got != nil {
		t.Fatalf("EstimateAmount() = %v, %v; want no estimate", got, err)
	}
	var amountErr *AmountRequiredError
	if _, err := svc.Post(t.Context(), manual.ID, nil); !errors.As(err, &amountErr) {
		t.Fatalf("Post() error = %v, want AmountRequiredError", err)
	}

	auto := newSched(true)
	summary, err := svc.AutoPost(t.Context())
	if err != nil {
		t.Fatalf("AutoPost() error = %v", err)
	}
	r := resultFor(summary, auto.ID)
	if r == nil || !r.Skipped || len(r.Transactions) != 0 {
		t.Fatalf("auto-post result = %+v, want a skip", r)
	}
}

// TestPostVariableAmount_RoundsToCents is the second defect of HIGH-24 by
// example: a mean of -100.3333 used to be posted as is, so the register held
// an amount that no bank statement can match. Both posting paths now write
// -100.33.
func TestPostVariableAmount_RoundsToCents(t *testing.T) {
	for _, auto := range []bool{false, true} {
		t.Run(fmt.Sprintf("auto=%v", auto), func(t *testing.T) {
			svc, accountRepo, payeeRepo, _ := createTestScheduledTransactionService(t)
			acct := createTestAccountForScheduled(t, accountRepo, "Checking")
			py := payee.NewPayee("Water Utility")
			if err := payeeRepo.Create(t.Context(), py); err != nil {
				t.Fatalf("create payee: %v", err)
			}
			seedEstimateRows(t, svc, acct, py, []seedRow{
				{"2024-01-15", "-100.00", transaction.StatusCleared},
				{"2024-02-15", "-100.00", transaction.StatusCleared},
				{"2024-03-15", "-101.00", transaction.StatusUncleared},
			})

			st := NewTransaction(acct.ID, FrequencyMonthly, types.NewDate(2024, time.April, 15))
			st.SetPayee(py.ID)
			st.SetAmountEstimateCount(3)
			st.SetOccurrences(1)
			st.SetAutoPost(auto)
			if err := svc.Create(t.Context(), st); err != nil {
				t.Fatalf("Create() error = %v", err)
			}

			var posted *transaction.Transaction
			if auto {
				summary, err := svc.AutoPost(t.Context())
				if err != nil {
					t.Fatalf("AutoPost() error = %v", err)
				}
				r := resultFor(summary, st.ID)
				if r == nil || len(r.Transactions) != 1 {
					t.Fatalf("auto-post result = %+v, want one row", r)
				}
				posted = r.Transactions[0]
			} else {
				var err error
				if posted, err = svc.Post(t.Context(), st.ID, nil); err != nil {
					t.Fatalf("Post() error = %v", err)
				}
			}
			want := types.MustNewMoney("-100.33")
			if !posted.Amount.Equal(want) {
				t.Errorf("posted %s, want %s", posted.Amount, want)
			}
			stored, err := transaction.NewRepository(svc.db).GetByID(t.Context(), posted.ID)
			if err != nil {
				t.Fatalf("read posted row: %v", err)
			}
			if !stored.Amount.Equal(want) {
				t.Errorf("stored %s, want %s", stored.Amount, want)
			}
		})
	}
}

// seedRow is one past row of a payee for the estimate tests.
type seedRow struct {
	date, amount string
	status       transaction.Status
}

func seedEstimateRows(t *testing.T, svc *Service, acct *account.Account, py *payee.Payee, rows []seedRow) {
	t.Helper()
	txnRepo := transaction.NewRepository(svc.db)
	for _, r := range rows {
		txn := transaction.NewTransactionWithPayee(acct.ID, types.MustParseDate(r.date), types.MustNewMoney(r.amount), py.ID)
		txn.Status = r.status
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("seed %s %s: %v", r.date, r.amount, err)
		}
	}
}

// TestEstimate_ReadErrorIsNotNoEstimate binds the estimate's reads to a closed
// database. Both posting paths took a failed read as "no estimate": the manual
// post said that the schedule needs an amount (AmountRequiredError), and the
// auto-post skipped it "with no estimate available". Both now return the
// error.
func TestEstimate_ReadErrorIsNotNoEstimate(t *testing.T) {
	svc, accountRepo, payeeRepo, _ := createTestScheduledTransactionService(t)
	acct := createTestAccountForScheduled(t, accountRepo, "Checking")
	py := payee.NewPayee("Internet Provider")
	if err := payeeRepo.Create(t.Context(), py); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	st := NewTransaction(acct.ID, FrequencyMonthly, types.NewDate(2024, time.April, 15))
	st.SetPayee(py.ID)
	st.SetAmountEstimateCount(3)
	if err := svc.Create(t.Context(), st); err != nil {
		t.Fatalf("Create() error = %v", err)
	}

	// The schedule repository stays on the live file, so the manual path
	// reads the schedule and fails on the rows of the payee.
	broken := *svc
	broken.tx = dbtest.Closed(t)

	var amountErr *AmountRequiredError
	if _, err := broken.manualAmount(t.Context(), st, nil); err == nil || errors.As(err, &amountErr) {
		t.Errorf("manualAmount() error = %v, want the read error", err)
	}
	if amount, priced, err := broken.autoPostAmount(t.Context(), st); err == nil || priced || amount != nil {
		t.Errorf("autoPostAmount() = %v, %v, %v; want the read error", amount, priced, err)
	}
}
