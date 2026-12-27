package transaction_test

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
	"github.com/haskovec/tmoney/internal/payee"
	transactiondom "github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// newPayeeFile is a file for the new-payee tests: Checking opens on
// 2026-01-01, Old Card is closed, Food is a category, Corner Shop is a payee,
// and Checking has one plain row that `transaction edit` can change.
type newPayeeFile struct {
	path  string
	rowID types.ID
}

// newPayeeOpening is the opening date of Checking in newPayeeFile.
var newPayeeOpening = types.NewDate(2026, 1, 1)

func setupNewPayeeFile(t *testing.T) newPayeeFile {
	t.Helper()
	database, path := dbtest.NewFile(t, "new-payee.tdb")
	defer database.Close()
	svc := app.NewServices(database)
	// The seed of the open (the paycheck and Value Adjustment categories)
	// runs here, so the command's own open adds no category.
	if err := svc.Prepare(t.Context()); err != nil {
		t.Fatalf("setup: prepare: %v", err)
	}

	checking := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), newPayeeOpening)
	closed := account.NewAccount("Old Card", account.TypeCreditCard, "USD", types.ZeroMoney, newPayeeOpening)
	closed.Close(newPayeeOpening)
	for _, a := range []*account.Account{checking, closed} {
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
	row := transactiondom.NewTransaction(checking.ID, types.NewDate(2026, 2, 1), types.MustNewMoney("-12.50"))
	if err := svc.Transaction.Create(t.Context(), row); err != nil {
		t.Fatalf("setup: create row: %v", err)
	}
	return newPayeeFile{path: path, rowID: row.ID}
}

// newPayeeState is what a refused command must leave as it was.
type newPayeeState struct {
	payees, categories, rows, splits int
	row                              string
}

func readNewPayeeState(t *testing.T, f newPayeeFile) newPayeeState {
	t.Helper()
	database, err := db.Open(t.Context(), f.path)
	if err != nil {
		t.Fatalf("open %s: %v", f.path, err)
	}
	defer database.Close()
	var s newPayeeState
	for _, c := range []struct {
		dst   *int
		table string
	}{{&s.payees, "payees"}, {&s.categories, "categories"}, {&s.rows, "transactions"}, {&s.splits, "transaction_splits"}} {
		if err := database.Conn().QueryRowContext(t.Context(), "SELECT count(*) FROM "+c.table).Scan(c.dst); err != nil {
			t.Fatalf("count %s: %v", c.table, err)
		}
	}
	row, err := transactiondom.NewRepository(database).GetByID(t.Context(), f.rowID)
	if err != nil {
		t.Fatalf("read row: %v", err)
	}
	s.row = fmt.Sprintf("%s %s %v %v %s %s", row.Date, row.Amount, row.PayeeID, row.CategoryID, row.Memo.String, row.Status)
	return s
}

// TestNewPayee_RefusedWriteLeavesNothing_Property runs `transaction add`
// (plain and split) and `transaction edit` with a payee that is or is not on
// file, together with each set of other inputs that each can refuse the write:
// a category that is not on file, a date before the account's opening date,
// and (for add) a closed account. A refused command must leave the file as it
// was: no new payee, category, row or split, and the edited row unchanged. A
// command that is not refused creates the payee once and gives it to the row.
// The payee used to be created before the rest of the command was checked, so
// each refusal left it in the file.
func TestNewPayee_RefusedWriteLeavesNothing_Property(t *testing.T) {
	type input struct {
		verb                                     string
		badCategory, badDate, closed, knownPayee bool
	}
	var inputs []input
	for _, verb := range []string{"add", "add-split", "edit"} {
		for bits := range 16 {
			in := input{verb: verb, badCategory: bits&1 != 0, badDate: bits&2 != 0, closed: bits&4 != 0, knownPayee: bits&8 != 0}
			if verb == "edit" && in.closed {
				continue // the edited row is in Checking
			}
			inputs = append(inputs, in)
		}
	}
	// Every input, in a random order; -short runs a random third of them.
	rng := rand.New(rand.NewPCG(2029, 29))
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
			f := setupNewPayeeFile(t)
			before := readNewPayeeState(t, f)

			categoryName := "Food"
			if in.badCategory {
				categoryName = "No Such Category"
			}
			date := "2026-03-01"
			if in.badDate {
				date = "2025-12-01"
			}
			acctName := "Checking"
			if in.closed {
				acctName = "Old Card"
			}

			var args []string
			switch in.verb {
			case "add":
				args = []string{"transaction", "add", "--account", acctName, "--amount", "-20",
					"--payee", payeeName, "--category", categoryName, "--date", date}
			case "add-split":
				args = []string{"transaction", "add", "--account", acctName,
					"--payee", payeeName, "--split", "Food=-15", "--split", categoryName + "=-5", "--date", date}
			case "edit":
				args = []string{"transaction", "edit", "--txn-id", f.rowID.String(),
					"--payee", payeeName, "--category", categoryName, "--date", date, "--status", "cleared"}
			}
			args = append(args, "--file", f.path)

			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			err := cli.ExecuteWith(args, stdout, stderr)
			after := readNewPayeeState(t, f)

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
			assertRowsHavePayee(t, f, payeeName, in.verb)
		})
	}
}

// assertRowsHavePayee checks that the written row names the payee: the edited
// row for edit, else the one row that is not the fixture's.
func assertRowsHavePayee(t *testing.T, f newPayeeFile, payeeName, verb string) {
	t.Helper()
	database, err := db.Open(t.Context(), f.path)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer database.Close()
	p, err := payee.NewRepository(database).GetByName(t.Context(), payeeName)
	if err != nil {
		t.Fatalf("payee %q: %v", payeeName, err)
	}
	var n int
	q := "SELECT count(*) FROM transactions WHERE payee_id = ? AND id <> ?"
	if verb == "edit" {
		q = "SELECT count(*) FROM transactions WHERE payee_id = ? AND id = ?"
	}
	if err := database.Conn().QueryRowContext(t.Context(), q, p.ID.String(), f.rowID.String()).Scan(&n); err != nil {
		t.Fatalf("count rows: %v", err)
	}
	if n != 1 {
		t.Fatalf("rows with payee %q: got %d, want 1", payeeName, n)
	}
}
