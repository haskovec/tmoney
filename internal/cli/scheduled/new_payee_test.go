package scheduled_test

import (
	"bytes"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	scheduleddom "github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// newPayeeScheduleFile is a file for the new-payee tests: Checking opens on
// 2026-01-01, Late Savings on 2026-07-01, Old Card is closed, Food is a
// category, Corner Shop is a payee, and Checking has one monthly schedule,
// next on 2026-03-01, that `scheduled edit` can change.
type newPayeeScheduleFile struct {
	path    string
	schedID types.ID
}

func setupNewPayeeScheduleFile(t *testing.T) newPayeeScheduleFile {
	t.Helper()
	database, path := dbtest.NewFile(t, "new-payee-schedule.tdb")
	defer database.Close()
	svc := app.NewServices(database)
	// The seed of the open runs here, so the command's own open adds no
	// category.
	if err := svc.Prepare(t.Context()); err != nil {
		t.Fatalf("setup: prepare: %v", err)
	}

	opening := types.NewDate(2026, 1, 1)
	checking := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), opening)
	late := account.NewAccount("Late Savings", account.TypeSavings, "USD", types.ZeroMoney, types.NewDate(2026, 7, 1))
	closed := account.NewAccount("Old Card", account.TypeCreditCard, "USD", types.ZeroMoney, opening)
	closed.Close(opening)
	for _, a := range []*account.Account{checking, late, closed} {
		if err := svc.Account.Create(t.Context(), a); err != nil {
			t.Fatalf("setup: create account %s: %v", a.Name, err)
		}
	}
	if err := svc.Category.Create(t.Context(), category.NewCategory("Food", category.TypeExpense)); err != nil {
		t.Fatalf("setup: create category: %v", err)
	}
	if _, _, err := svc.Payee.GetOrCreate(t.Context(), "Corner Shop"); err != nil {
		t.Fatalf("setup: create payee: %v", err)
	}
	st := scheduleddom.NewTransactionWithAmount(checking.ID, scheduleddom.FrequencyMonthly,
		types.NewDate(2026, 3, 1), types.MustNewMoney("-80"))
	if err := svc.Scheduled.Create(t.Context(), st); err != nil {
		t.Fatalf("setup: create schedule: %v", err)
	}
	return newPayeeScheduleFile{path: path, schedID: st.ID}
}

// newPayeeScheduleState is what a refused command must leave as it was.
type newPayeeScheduleState struct {
	payees, categories, schedules int
	sched                         string
}

func readNewPayeeScheduleState(t *testing.T, f newPayeeScheduleFile) newPayeeScheduleState {
	t.Helper()
	database, err := db.Open(t.Context(), f.path)
	if err != nil {
		t.Fatalf("open %s: %v", f.path, err)
	}
	defer database.Close()
	var s newPayeeScheduleState
	for _, c := range []struct {
		dst   *int
		table string
	}{{&s.payees, "payees"}, {&s.categories, "categories"}, {&s.schedules, "scheduled_transactions"}} {
		if err := database.Conn().QueryRowContext(t.Context(), "SELECT count(*) FROM "+c.table).Scan(c.dst); err != nil {
			t.Fatalf("count %s: %v", c.table, err)
		}
	}
	st, err := scheduleddom.NewRepository(database).GetByID(t.Context(), f.schedID)
	if err != nil {
		t.Fatalf("read schedule: %v", err)
	}
	s.sched = fmt.Sprintf("%s %s %s %v %v", st.AccountID, st.StartDate, st.NextDate, st.PayeeID, st.CategoryID)
	return s
}

// TestScheduledNewPayee_RefusedWriteLeavesNothing_Property runs `scheduled
// add` and `scheduled edit` with a payee that is or is not on file, together
// with each set of other inputs that each can refuse the write: a category
// that is not on file, a date before the account's opening date (for edit, a
// move to an account that opens after the next date) and a closed account. A
// refused command must leave the file as it was: no new payee, category or
// schedule, and the edited schedule unchanged. A command that is not refused
// creates the payee once and gives it to the schedule. The payee used to be
// created before the rest of the command was checked, so each refusal left it
// in the file.
func TestScheduledNewPayee_RefusedWriteLeavesNothing_Property(t *testing.T) {
	type input struct {
		verb                                     string
		badCategory, badDate, closed, knownPayee bool
	}
	var inputs []input
	for _, verb := range []string{"add", "edit"} {
		for bits := range 16 {
			in := input{verb: verb, badCategory: bits&1 != 0, badDate: bits&2 != 0, closed: bits&4 != 0, knownPayee: bits&8 != 0}
			if verb == "edit" && in.badDate && in.closed {
				continue // both move the schedule; one --account
			}
			inputs = append(inputs, in)
		}
	}
	rng := rand.New(rand.NewPCG(2029, 30))
	rng.Shuffle(len(inputs), func(i, j int) { inputs[i], inputs[j] = inputs[j], inputs[i] })
	if testing.Short() {
		inputs = inputs[:len(inputs)/3]
	}
	for i, in := range inputs {
		payeeName := fmt.Sprintf("New Payee %d", i)
		if in.knownPayee {
			payeeName = "Corner Shop"
		}
		refused := in.badCategory || in.badDate || in.closed

		name := fmt.Sprintf("%s_cat%v_date%v_closed%v_known%v", in.verb, in.badCategory, in.badDate, in.closed, in.knownPayee)
		t.Run(name, func(t *testing.T) {
			f := setupNewPayeeScheduleFile(t)
			before := readNewPayeeScheduleState(t, f)

			categoryName := "Food"
			if in.badCategory {
				categoryName = "No Such Category"
			}
			var args []string
			switch in.verb {
			case "add":
				acctName := "Checking"
				if in.closed {
					acctName = "Old Card"
				}
				date := "2026-03-01"
				if in.badDate {
					date = "2025-12-01"
				}
				args = []string{"scheduled", "add", "--account", acctName, "--frequency", "monthly",
					"--amount", "-25", "--payee", payeeName, "--category", categoryName, "--date", date}
			case "edit":
				args = []string{"scheduled", "edit", "--id", f.schedID.String(),
					"--payee", payeeName, "--category", categoryName, "--memo", "edited"}
				switch {
				case in.closed:
					args = append(args, "--account", "Old Card")
				case in.badDate:
					args = append(args, "--account", "Late Savings")
				}
			}
			args = append(args, "--file", f.path)

			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			err := cli.ExecuteWith(args, stdout, stderr)
			after := readNewPayeeScheduleState(t, f)

			if refused {
				if err == nil {
					t.Fatalf("%v: want a refusal, got none:\n%s", args, stdout)
				}
				if after != before {
					t.Fatalf("%v refused (%v) but changed the file:\nbefore %+v\nafter  %+v", args, err, before, after)
				}
				return
			}
			if err != nil {
				t.Fatalf("%v: %v", args, err)
			}
			wantPayees := before.payees + 1
			if in.knownPayee {
				wantPayees = before.payees
			}
			if after.payees != wantPayees {
				t.Fatalf("payees: got %d, want %d", after.payees, wantPayees)
			}
			if after.categories != before.categories {
				t.Fatalf("categories: got %d, want %d", after.categories, before.categories)
			}
			assertSchedulesHavePayee(t, f, payeeName, in.verb)
		})
	}
}

// assertSchedulesHavePayee checks that the written schedule names the payee:
// the edited schedule for edit, else the one that is not the fixture's.
func assertSchedulesHavePayee(t *testing.T, f newPayeeScheduleFile, payeeName, verb string) {
	t.Helper()
	database, err := db.Open(t.Context(), f.path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer database.Close()
	q := "SELECT count(*) FROM scheduled_transactions s JOIN payees p ON p.id = s.payee_id WHERE p.name = ? AND s.id <> ?"
	if verb == "edit" {
		q = "SELECT count(*) FROM scheduled_transactions s JOIN payees p ON p.id = s.payee_id WHERE p.name = ? AND s.id = ?"
	}
	var n int
	if err := database.Conn().QueryRowContext(t.Context(), q, payeeName, f.schedID.String()).Scan(&n); err != nil {
		t.Fatalf("count schedules: %v", err)
	}
	if n != 1 {
		t.Fatalf("schedules with payee %q: got %d, want 1", payeeName, n)
	}
}
