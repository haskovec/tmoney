package transaction_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	transactiondom "github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// categoryPathFixture is a file with a Checking account and two
// subcategories named Groceries, under Food and under Shopping.
type categoryPathFixture struct {
	dbPath            string
	acctID            types.ID
	foodGroceries     types.ID
	shoppingGroceries types.ID
}

func newCategoryPathFixture(t *testing.T) categoryPathFixture {
	t.Helper()
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	defer database.Close()

	acct := account.NewAccount("Checking", account.TypeChecking, "USD",
		types.MustNewMoney("1000.00"), types.MustParseDate("2026-01-01"))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	catRepo := category.NewRepository(database)
	f := categoryPathFixture{dbPath: dbPath, acctID: acct.ID}
	for parentName, id := range map[string]*types.ID{"Food": &f.foodGroceries, "Shopping": &f.shoppingGroceries} {
		parent := category.NewCategory(parentName, category.TypeExpense)
		if err := catRepo.Create(t.Context(), parent); err != nil {
			t.Fatalf("create %s: %v", parentName, err)
		}
		child := category.NewSubcategory("Groceries", parent.ID, category.TypeExpense)
		if err := catRepo.Create(t.Context(), child); err != nil {
			t.Fatalf("create %s:Groceries: %v", parentName, err)
		}
		*id = child.ID
	}
	return f
}

// rows gives the transactions of the account and the splits of each, read
// from a handle that it closes before it returns, so the next command can
// open the file.
func (f categoryPathFixture) rows(t *testing.T) ([]*transactiondom.Transaction, map[types.ID][]*transactiondom.Split) {
	t.Helper()
	database, err := db.Open(t.Context(), f.dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer database.Close()
	svc := app.NewServices(database)
	rows, err := svc.Transaction.ListByAccount(t.Context(), f.acctID)
	if err != nil {
		t.Fatalf("list transactions: %v", err)
	}
	splits := map[types.ID][]*transactiondom.Split{}
	for _, r := range rows {
		if splits[r.ID], err = svc.Transaction.GetSplits(t.Context(), r.ID); err != nil {
			t.Fatalf("GetSplits: %v", err)
		}
	}
	return rows, splits
}

// TestTransactionAdd_CategoryPath: `--category "Parent:Subcategory"` names
// the subcategory under that parent (HIGH-44: it said "not found"), also with
// spaces around the ':'.
func TestTransactionAdd_CategoryPath(t *testing.T) {
	for ref, want := range map[string]func(categoryPathFixture) types.ID{
		"Food:Groceries":       func(f categoryPathFixture) types.ID { return f.foodGroceries },
		"Shopping : Groceries": func(f categoryPathFixture) types.ID { return f.shoppingGroceries },
	} {
		t.Run(ref, func(t *testing.T) {
			f := newCategoryPathFixture(t)
			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			if err := cli.ExecuteWith([]string{"transaction", "add", "--file", f.dbPath,
				"--account", "Checking", "--amount", "-25.00", "--category", ref}, stdout, stderr); err != nil {
				t.Fatalf("transaction add --category %q: %v\nstderr=%s", ref, err, stderr)
			}
			rows, _ := f.rows(t)
			if len(rows) != 1 {
				t.Fatalf("rows = %d, want 1", len(rows))
			}
			if got := rows[0].CategoryID; !got.Valid || got.ID != want(f) {
				t.Errorf("category = %v, want %s", got, want(f))
			}
		})
	}
}

// TestTransactionAdd_SplitLineCategoryPath: a --split line names its category
// by path too.
func TestTransactionAdd_SplitLineCategoryPath(t *testing.T) {
	f := newCategoryPathFixture(t)
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"transaction", "add", "--file", f.dbPath, "--account", "Checking",
		"--split", "Food:Groceries=-30.00:milk", "--split", "Shopping:Groceries=-20.00"}, stdout, stderr); err != nil {
		t.Fatalf("transaction add --split: %v\nstderr=%s", err, stderr)
	}
	rows, splits := f.rows(t)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	got := map[string]types.ID{}
	for _, sp := range splits[rows[0].ID] {
		got[sp.Amount.Decimal().StringFixed(2)] = sp.CategoryID
	}
	if got["-30.00"] != f.foodGroceries || got["-20.00"] != f.shoppingGroceries || len(got) != 2 {
		t.Errorf("split categories = %v, want -30.00 on %s and -20.00 on %s", got, f.foodGroceries, f.shoppingGroceries)
	}
}

// TestTransactionEdit_CategoryPath: `transaction edit --category` takes a path.
func TestTransactionEdit_CategoryPath(t *testing.T) {
	f := newCategoryPathFixture(t)
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"transaction", "add", "--file", f.dbPath,
		"--account", "Checking", "--amount", "-25.00"}, stdout, stderr); err != nil {
		t.Fatalf("transaction add: %v\nstderr=%s", err, stderr)
	}
	rows, _ := f.rows(t)
	if len(rows) != 1 {
		t.Fatalf("rows = %d, want 1", len(rows))
	}
	if _, err := runEdit(t, "--txn-id", rows[0].ID.String(), "--category", "Shopping:Groceries", "--file", f.dbPath); err != nil {
		t.Fatalf("transaction edit --category: %v", err)
	}
	txn, _, closeDB := reload(t, f.dbPath, rows[0].ID)
	defer closeDB()
	if !txn.CategoryID.Valid || txn.CategoryID.ID != f.shoppingGroceries {
		t.Errorf("category = %v, want %s", txn.CategoryID, f.shoppingGroceries)
	}
}

// TestTransactionAdd_AmbiguousCategoryRefused: a name that two subcategories
// have is refused, the error names both paths, and nothing is written. Before
// HIGH-44 the first match in name order was taken with no word.
func TestTransactionAdd_AmbiguousCategoryRefused(t *testing.T) {
	f := newCategoryPathFixture(t)
	for _, args := range [][]string{
		{"--amount", "-25.00", "--category", "Groceries"},
		{"--split", "Groceries=-25.00"},
	} {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		err := cli.ExecuteWith(append([]string{"transaction", "add", "--file", f.dbPath, "--account", "Checking"}, args...), stdout, stderr)
		if err == nil {
			t.Fatalf("transaction add %v: got no error, want an ambiguous category", args)
		}
		for _, want := range []string{`category "Groceries" is ambiguous`, `"Food:Groceries"`, `"Shopping:Groceries"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("transaction add %v error = %q, want it to hold %q", args, err, want)
			}
		}
	}
	if rows, _ := f.rows(t); len(rows) != 0 {
		t.Errorf("rows = %d, want 0: a refused add writes nothing", len(rows))
	}
}
