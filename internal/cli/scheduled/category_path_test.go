package scheduled_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/dbtest"
	scheduleddom "github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/types"
)

// seedGroceriesTwice creates a Checking account that opens today, and two
// subcategories named Groceries, under Food and under Shopping. It returns
// the db path and the IDs of Food:Groceries and Shopping:Groceries.
func seedGroceriesTwice(t *testing.T) (dbPath string, acctID, food, shopping types.ID) {
	t.Helper()
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	defer database.Close()
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000.00"), types.Today())
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: create account: %v", err)
	}
	catRepo := category.NewRepository(database)
	ids := map[string]types.ID{}
	for _, parentName := range []string{"Food", "Shopping"} {
		parent := category.NewCategory(parentName, category.TypeExpense)
		if err := catRepo.Create(t.Context(), parent); err != nil {
			t.Fatalf("setup: create %s: %v", parentName, err)
		}
		child := category.NewSubcategory("Groceries", parent.ID, category.TypeExpense)
		if err := catRepo.Create(t.Context(), child); err != nil {
			t.Fatalf("setup: create %s:Groceries: %v", parentName, err)
		}
		ids[parentName] = child.ID
	}
	return dbPath, acct.ID, ids["Food"], ids["Shopping"]
}

// schedulesOf reads the schedules of the account from a new handle, closed
// before it returns.
func schedulesOf(t *testing.T, dbPath string, acctID types.ID) []*scheduleddom.Transaction {
	t.Helper()
	database, repo := reopenScheduled(t, dbPath)
	defer database.Close()
	sts, err := repo.ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("list schedules: %v", err)
	}
	return sts
}

// TestScheduledAddEdit_CategoryPath: `scheduled add --category` and
// `scheduled edit --category` take "Parent:Subcategory" (HIGH-44: both said
// "not found").
func TestScheduledAddEdit_CategoryPath(t *testing.T) {
	dbPath, acctID, food, shopping := seedGroceriesTwice(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"scheduled", "add", "--file", dbPath, "--account", "Checking",
		"--frequency", "monthly", "--amount", "-80.00", "--category", "Food:Groceries"}, stdout, stderr); err != nil {
		t.Fatalf("scheduled add --category Food:Groceries: %v\nstderr=%s", err, stderr)
	}
	sts := schedulesOf(t, dbPath, acctID)
	if len(sts) != 1 {
		t.Fatalf("schedules = %d, want 1", len(sts))
	}
	if got := sts[0].CategoryID; !got.Valid || got.ID != food {
		t.Fatalf("after add: category = %v, want Food:Groceries %s", got, food)
	}

	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"scheduled", "edit", "--file", dbPath, "--id", sts[0].ID.String(),
		"--category", "Shopping : Groceries"}, stdout, stderr); err != nil {
		t.Fatalf("scheduled edit --category Shopping:Groceries: %v\nstderr=%s", err, stderr)
	}
	sts = schedulesOf(t, dbPath, acctID)
	if got := sts[0].CategoryID; !got.Valid || got.ID != shopping {
		t.Errorf("after edit: category = %v, want Shopping:Groceries %s", got, shopping)
	}
}

// TestScheduledAddEdit_AmbiguousCategoryRefused: a name that two
// subcategories have is refused by add and by edit, the error names both
// paths, and nothing changes.
func TestScheduledAddEdit_AmbiguousCategoryRefused(t *testing.T) {
	dbPath, acctID, _, _ := seedGroceriesTwice(t)
	checkErr := func(cmd string, err error) {
		t.Helper()
		if err == nil {
			t.Fatalf("scheduled %s --category Groceries: got no error, want an ambiguous category", cmd)
		}
		for _, want := range []string{`category "Groceries" is ambiguous`, `"Food:Groceries"`, `"Shopping:Groceries"`} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("scheduled %s error = %q, want it to hold %q", cmd, err, want)
			}
		}
	}

	err := cli.ExecuteWith([]string{"scheduled", "add", "--file", dbPath, "--account", "Checking",
		"--frequency", "monthly", "--amount", "-80.00", "--category", "Groceries"}, &bytes.Buffer{}, &bytes.Buffer{})
	checkErr("add", err)
	if sts := schedulesOf(t, dbPath, acctID); len(sts) != 0 {
		t.Fatalf("schedules = %d, want 0: a refused add writes nothing", len(sts))
	}

	if err := cli.ExecuteWith([]string{"scheduled", "add", "--file", dbPath, "--account", "Checking",
		"--frequency", "monthly", "--amount", "-80.00"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("scheduled add: %v", err)
	}
	sts := schedulesOf(t, dbPath, acctID)
	err = cli.ExecuteWith([]string{"scheduled", "edit", "--file", dbPath, "--id", sts[0].ID.String(),
		"--category", "Groceries"}, &bytes.Buffer{}, &bytes.Buffer{})
	checkErr("edit", err)
	if got := schedulesOf(t, dbPath, acctID)[0].CategoryID; got.Valid {
		t.Errorf("category = %v, want none: a refused edit writes nothing", got)
	}
}
