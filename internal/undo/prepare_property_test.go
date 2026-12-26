package undo_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// prepareFixture is a file for the PrepareCommand tests: Contoso Checking
// opens on 2025-01-01 and holds one plain row and one monthly schedule;
// Northwind Traders is a payee and Groceries a category.
type prepareFixture struct {
	env      *scheduledTestEnv
	accounts *account.Service
	payees   *payee.Service
	cats     *category.Service
	checking *account.Account
	row      *transaction.Transaction
	sched    *scheduled.Transaction
	groc     *category.Category
}

var prepareOpening = types.NewDate(2025, time.January, 1)

func newPrepareFixture(t *testing.T) prepareFixture {
	t.Helper()
	env := createScheduledTestEnv(t)
	f := prepareFixture{
		env:      env,
		accounts: account.NewService(env.accountRepo, env.database),
		payees:   payee.NewService(env.payeeRepo, env.database),
		cats:     category.NewService(env.categoryRepo, env.database),
	}
	f.checking = account.NewAccount("Contoso Checking", account.TypeChecking, "USD", types.MustNewMoney("900"), prepareOpening)
	if err := env.accountRepo.Create(f.checking); err != nil {
		t.Fatalf("create account: %v", err)
	}
	f.groc = category.NewCategory("Groceries", category.TypeExpense)
	if err := env.categoryRepo.Create(f.groc); err != nil {
		t.Fatalf("create category: %v", err)
	}
	if _, _, err := f.payees.GetOrCreate("Northwind Traders"); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	f.row = transaction.NewTransaction(f.checking.ID, types.NewDate(2025, time.March, 1), types.MustNewMoney("-40"))
	if err := env.txnSvc.Create(f.row); err != nil {
		t.Fatalf("create row: %v", err)
	}
	f.sched = scheduled.NewTransactionWithAmount(f.checking.ID, scheduled.FrequencyMonthly,
		types.NewDate(2025, time.June, 1), types.MustNewMoney("-100"))
	if err := env.scheduledSvc.Create(f.sched); err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	return f
}

// prepareKinds names each Joinable command that a dialog or the CLI wraps in a
// PrepareCommand. build returns the command and the setter of its payee; date
// is the date of what it writes, and a date before the opening date makes the
// write refused.
var prepareKinds = []struct {
	name  string
	build func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID))
}{
	{"create row", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		txn := transaction.NewTransaction(f.checking.ID, date, types.MustNewMoney("-20"))
		return undo.NewCreateTransactionCommand(f.env.txnSvc, txn), txn.SetPayee
	}},
	{"create split row", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		txn := transaction.NewTransaction(f.checking.ID, date, types.MustNewMoney("-30"))
		splits := []*transaction.Split{
			transaction.NewSplitWithMemo(txn.ID, f.groc.ID, types.MustNewMoney("-20"), ""),
			transaction.NewSplitWithMemo(txn.ID, f.groc.ID, types.MustNewMoney("-10"), "bags"),
		}
		return undo.NewCreateTransactionWithSplitsCommand(f.env.txnSvc, txn, splits), txn.SetPayee
	}},
	{"edit row", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		edited := *f.row
		edited.Date = date
		return undo.NewEditTransactionCommand(f.env.txnSvc, &edited), edited.SetPayee
	}},
	{"edit row to splits", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		edited := *f.row
		edited.Date = date
		edited.Amount = types.MustNewMoney("-30")
		splits := []*transaction.Split{
			transaction.NewSplitWithMemo(edited.ID, f.groc.ID, types.MustNewMoney("-25"), ""),
			transaction.NewSplitWithMemo(edited.ID, f.groc.ID, types.MustNewMoney("-5"), ""),
		}
		return undo.NewEditTransactionWithSplitsCommand(f.env.txnSvc, &edited, splits), edited.SetPayee
	}},
	{"create schedule", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		st := scheduled.NewTransactionWithAmount(f.checking.ID, scheduled.FrequencyMonthly, date, types.MustNewMoney("-50"))
		return undo.NewCreateScheduledTransactionCommand(f.env.scheduledSvc, st), st.SetPayee
	}},
	{"edit schedule", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		st := f.sched.Clone()
		st.StartDate, st.NextDate = date, date
		return undo.NewEditScheduledTransactionCommand(f.env.scheduledSvc, st), st.SetPayee
	}},
	{"post schedule", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		parent := transaction.NewTransaction(f.checking.ID, date, types.MustNewMoney("-100"))
		return undo.NewPostScheduledTransactionWithEditsCommand(f.env.database, f.env.scheduledSvc, f.env.txnSvc,
			f.sched.ID, parent, nil), parent.SetPayee
	}},
	{"create loan compound", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		loan := account.NewAccount("Fabrikam Loan", account.TypeLoan, "USD", types.MustNewMoney("-5000"), prepareOpening)
		st := scheduled.NewTransactionWithAmount(f.checking.ID, scheduled.FrequencyMonthly, date, types.MustNewMoney("-250"))
		return undo.NewCompoundCommand("Create loan",
			undo.NewCreateAccountCommand(f.accounts, loan),
			undo.NewCreateScheduledTransactionCommand(f.env.scheduledSvc, st),
		), st.SetPayee
	}},
	{"edit loan compound", func(t *testing.T, f prepareFixture, date types.Date) (undo.Joinable, func(types.ID)) {
		acct := *f.checking
		acct.Name = "Contoso Checking Renamed"
		st := f.sched.Clone()
		st.StartDate, st.NextDate = date, date
		return undo.NewCompoundCommand("Edit loan",
			undo.NewEditAccountCommand(f.accounts, &acct),
			undo.NewEditScheduledTransactionCommand(f.env.scheduledSvc, st),
		), st.SetPayee
	}},
}

// prepareState returns the rows of each table that a PrepareCommand can
// write, without their timestamps: a redo writes some rows again. names are
// the payees and categories; ledger is the rest.
func prepareState(t *testing.T, database *db.DB) (names, ledger string) {
	t.Helper()
	stamps := []string{"created_at", "updated_at"}
	dump := func(tables ...string) string {
		var b strings.Builder
		for _, table := range tables {
			fmt.Fprintf(&b, "%s:\n", table)
			for _, row := range tableRows(t, database, table, stamps) {
				fmt.Fprintf(&b, "  %s\n", row)
			}
		}
		return b.String()
	}
	return dump("payees", "categories"),
		dump("accounts", "transactions", "transaction_splits", "scheduled_transactions", "scheduled_split_items")
}

// TestPrepareCommand_Property runs each Joinable command that a dialog or a
// CLI command wraps, through a PrepareCommand whose prepare creates a payee
// (new or on file) and a new category and gives the payee to the command, for
// each outcome: the write is refused (a date before the opening date), prepare
// fails after its writes, or all succeeds. A refusal must leave every table as
// it was, the payee and the category too. A success must write the payee once
// and the command's rows with it; Undo must give back the ledger as it was and
// keep the payee and the category; Redo must give the state after the write,
// and a second Undo the state after the first.
func TestPrepareCommand_Property(t *testing.T) {
	t.Parallel()
	errPrepare := errors.New("prepare refused")
	for _, kind := range prepareKinds {
		for _, outcome := range []string{"written", "refused", "prepare fails"} {
			for _, known := range []bool{false, true} {
				name := fmt.Sprintf("%s/%s/known=%v", kind.name, outcome, known)
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					f := newPrepareFixture(t)
					date := types.NewDate(2025, time.May, 1)
					if outcome == "refused" {
						date = prepareOpening.AddDays(-31)
					}
					payeeName := "Tailspin Toys"
					if known {
						payeeName = "Northwind Traders"
					}
					beforeNames, beforeLedger := prepareState(t, f.env.database)

					var payeeID types.ID
					cmd := undo.NewPrepareCommand(f.env.database, func(tx db.Queryer) (undo.Joinable, error) {
						py, _, err := f.payees.InTx(tx).GetOrCreate(payeeName)
						if err != nil {
							return nil, err
						}
						payeeID = py.ID
						if err := f.cats.InTx(tx).Create(category.NewCategory("Fresh Category", category.TypeExpense)); err != nil {
							return nil, err
						}
						if outcome == "prepare fails" {
							return nil, errPrepare
						}
						inner, set := kind.build(t, f, date)
						set(py.ID)
						return inner, nil
					})
					m := undo.NewManager()
					err := m.Execute(cmd)

					if outcome != "written" {
						if err == nil {
							t.Fatal("Execute() = nil, want a refusal")
						}
						if outcome == "prepare fails" && !errors.Is(err, errPrepare) {
							t.Fatalf("Execute() = %v, want the error of prepare", err)
						}
						names, ledger := prepareState(t, f.env.database)
						if names != beforeNames || ledger != beforeLedger {
							t.Fatalf("a refused write changed the file:\nnames before:\n%s\nafter:\n%s\nledger before:\n%s\nafter:\n%s",
								beforeNames, names, beforeLedger, ledger)
						}
						if m.CanUndo() {
							t.Fatal("the refused command is on the undo stack")
						}
						return
					}
					if err != nil {
						t.Fatalf("Execute(): %v", err)
					}
					afterNames, afterLedger := prepareState(t, f.env.database)
					wantPayees := 2 // Northwind Traders and the new one
					if known {
						wantPayees = 1
					}
					if got := countRows(t, f.env.database, "payees", ""); got != wantPayees {
						t.Fatalf("payees after the write: got %d, want %d", got, wantPayees)
					}
					if n := countRows(t, f.env.database, "categories", "name = 'Fresh Category'"); n != 1 {
						t.Fatalf("new categories: got %d, want 1", n)
					}
					named := countRows(t, f.env.database, "transactions", "payee_id = '"+payeeID.String()+"'") +
						countRows(t, f.env.database, "scheduled_transactions", "payee_id = '"+payeeID.String()+"'")
					if named == 0 {
						t.Fatal("no row or schedule names the payee that prepare gave")
					}
					if got := cmd.Description(); got == "Write" {
						t.Fatalf("Description() = %q after the write, want the command's own", got)
					}

					for round := range 2 {
						if _, err := m.Undo(); err != nil {
							t.Fatalf("Undo() round %d: %v", round, err)
						}
						names, ledger := prepareState(t, f.env.database)
						if ledger != beforeLedger {
							t.Fatalf("round %d: Undo did not give back the ledger:\ngot:\n%s\nwant:\n%s", round, ledger, beforeLedger)
						}
						if names != afterNames {
							t.Fatalf("round %d: Undo changed the payees or the categories:\ngot:\n%s\nwant:\n%s", round, names, afterNames)
						}
						if _, err := m.Redo(); err != nil {
							t.Fatalf("Redo() round %d: %v", round, err)
						}
						names, ledger = prepareState(t, f.env.database)
						if names != afterNames || ledger != afterLedger {
							t.Fatalf("round %d: Redo did not give the state after the write:\nledger got:\n%s\nwant:\n%s", round, ledger, afterLedger)
						}
					}
				})
			}
		}
	}
}

// countRows counts the rows of table that match where (all rows when empty).
func countRows(t *testing.T, database *db.DB, table, where string) int {
	t.Helper()
	q := "SELECT count(*) FROM " + table
	if where != "" {
		q += " WHERE " + where
	}
	var n int
	if err := database.Conn().QueryRow(q).Scan(&n); err != nil {
		t.Fatalf("%s: %v", q, err)
	}
	return n
}

// notJoinable is a step that cannot join a caller's transaction.
type notJoinable struct{}

func (notJoinable) Execute() error      { return nil }
func (notJoinable) Undo() error         { return nil }
func (notJoinable) Description() string { return "Not joinable" }

// TestCompoundCommand_ExecuteInRefusesAStepThatCannotJoin: a compound in a
// PrepareCommand runs its steps in the caller's transaction, so a step that
// cannot join it is refused, and the steps before it roll back with the
// transaction.
func TestCompoundCommand_ExecuteInRefusesAStepThatCannotJoin(t *testing.T) {
	t.Parallel()
	f := newPrepareFixture(t)
	beforeNames, beforeLedger := prepareState(t, f.env.database)
	loan := account.NewAccount("Fabrikam Loan", account.TypeLoan, "USD", types.MustNewMoney("-5000"), prepareOpening)
	cmd := undo.NewPrepareCommand(f.env.database, func(tx db.Queryer) (undo.Joinable, error) {
		return undo.NewCompoundCommand("Create loan", undo.NewCreateAccountCommand(f.accounts, loan), notJoinable{}), nil
	})
	err := cmd.Execute()
	if err == nil || !strings.Contains(err.Error(), "cannot join a transaction") {
		t.Fatalf("Execute() = %v, want the refusal of the step that cannot join", err)
	}
	if names, ledger := prepareState(t, f.env.database); names != beforeNames || ledger != beforeLedger {
		t.Fatalf("the refused compound changed the file:\n%s", ledger)
	}
	if err := cmd.Undo(); err == nil {
		t.Fatal("Undo() before a write = nil, want an error")
	}
}

// TestPrepareCommand_NilGuards: a PrepareCommand built with a nil input, or
// whose prepare step gives no command and no error, returns an error and
// writes nothing; it used to panic. A command that the prepare step gives as a
// typed nil pointer is no command too. The undo manager does not keep the
// refused command, and its Undo is refused.
func TestPrepareCommand_NilGuards(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		want string
		cmd  func(f prepareFixture) *undo.PrepareCommand
	}{
		{"no prepare step", "no prepare step", func(f prepareFixture) *undo.PrepareCommand {
			return undo.NewPrepareCommand(f.env.database, nil)
		}},
		{"no database", "no database", func(f prepareFixture) *undo.PrepareCommand {
			return undo.NewPrepareCommand(nil, func(db.Queryer) (undo.Joinable, error) {
				return undo.NewCreateTransactionCommand(f.env.txnSvc, f.row), nil
			})
		}},
		{"no command", "gave no command", func(f prepareFixture) *undo.PrepareCommand {
			return undo.NewPrepareCommand(f.env.database, func(tx db.Queryer) (undo.Joinable, error) {
				if _, _, err := f.payees.InTx(tx).GetOrCreate("Tailspin Toys"); err != nil {
					return nil, err
				}
				return nil, nil
			})
		}},
		{"typed nil command", "gave no command", func(f prepareFixture) *undo.PrepareCommand {
			return undo.NewPrepareCommand(f.env.database, func(tx db.Queryer) (undo.Joinable, error) {
				if _, _, err := f.payees.InTx(tx).GetOrCreate("Tailspin Toys"); err != nil {
					return nil, err
				}
				return (*undo.CreateTransactionCommand)(nil), nil
			})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newPrepareFixture(t)
			beforeNames, beforeLedger := prepareState(t, f.env.database)
			cmd := tc.cmd(f)
			m := undo.NewManager()
			err := m.Execute(cmd)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Execute() = %v, want an error with %q", err, tc.want)
			}
			if names, ledger := prepareState(t, f.env.database); names != beforeNames || ledger != beforeLedger {
				t.Fatalf("the refused command changed the file:\n%s\n%s", names, ledger)
			}
			if m.CanUndo() {
				t.Fatal("the refused command is on the undo stack")
			}
			if err := cmd.Undo(); err == nil {
				t.Fatal("Undo() of a command that did not run = nil, want an error")
			}
		})
	}
}

// TestCompoundCommand_ExecuteInRefusesANilStep: a compound in a PrepareCommand
// with a nil step, or a step that is a typed nil pointer, returns an error and
// writes nothing; ExecuteIn used to panic on it. The step before it rolls back
// with the transaction.
func TestCompoundCommand_ExecuteInRefusesANilStep(t *testing.T) {
	t.Parallel()
	for _, step := range []undo.Command{nil, (*undo.CreateAccountCommand)(nil)} {
		t.Run(fmt.Sprintf("%T", step), func(t *testing.T) {
			t.Parallel()
			f := newPrepareFixture(t)
			beforeNames, beforeLedger := prepareState(t, f.env.database)
			loan := account.NewAccount("Fabrikam Loan", account.TypeLoan, "USD", types.MustNewMoney("-5000"), prepareOpening)
			cmd := undo.NewPrepareCommand(f.env.database, func(tx db.Queryer) (undo.Joinable, error) {
				return undo.NewCompoundCommand("Create loan", undo.NewCreateAccountCommand(f.accounts, loan), step), nil
			})
			err := cmd.Execute()
			if err == nil || !strings.Contains(err.Error(), "step 2 is nil") {
				t.Fatalf("Execute() = %v, want the refusal of the nil step", err)
			}
			if names, ledger := prepareState(t, f.env.database); names != beforeNames || ledger != beforeLedger {
				t.Fatalf("the refused compound changed the file:\n%s", ledger)
			}
		})
	}
}
