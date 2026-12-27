package payee_test

import (
	"bytes"
	"strings"
	"testing"

	categorydom "github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	payeedom "github.com/haskovec/tmoney/internal/payee"
)

// payeeFile makes a file with the payee Corner Market and the category
// Food:Groceries, and returns its path and the ID of the payee.
func payeeFile(t *testing.T) (path, id string) {
	t.Helper()
	database, path := dbtest.NewFile(t, "test.tdb")
	defer database.Close()
	cats := categorydom.NewRepository(database)
	food := categorydom.NewCategory("Food", categorydom.TypeExpense)
	for _, c := range []*categorydom.Category{food, categorydom.NewSubcategory("Groceries", food.ID, categorydom.TypeExpense)} {
		if err := cats.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	p := payeedom.NewPayee("Corner Market")
	if err := payeedom.NewRepository(database).Create(t.Context(), p); err != nil {
		t.Fatal(err)
	}
	return path, p.ID.String()
}

func run(path string, args ...string) (string, error) {
	var out, errOut bytes.Buffer
	err := cli.ExecuteWith(append([]string{"-f", path, "payee"}, args...), &out, &errOut)
	return out.String(), err
}

// listed returns the row of the payee in `payee list`.
func listed(t *testing.T, path string) string {
	t.Helper()
	out, err := run(path, "list")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(out) {
		if strings.HasPrefix(line, "Corner Market") {
			return strings.Join(strings.Fields(line), " ")
		}
	}
	t.Fatalf("the list does not show the payee:\n%s", out)
	return ""
}

func TestPayeeEdit_SetsAndClearsTheDefaultCategory(t *testing.T) {
	path, id := payeeFile(t)
	if got := listed(t, path); got != "Corner Market -" {
		t.Errorf("a new payee: row = %q", got)
	}
	for _, ref := range []string{"Corner Market", id} {
		out, err := run(path, "edit", "--name", ref, "--default-category", "Food:Groceries")
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out, "Default category: Food:Groceries") {
			t.Errorf("output = %q", out)
		}
		if got := listed(t, path); got != "Corner Market Food:Groceries" {
			t.Errorf("after the set: row = %q", got)
		}
		if _, err := run(path, "edit", "--name", ref, "--default-category", ""); err != nil {
			t.Fatal(err)
		}
		if got := listed(t, path); got != "Corner Market -" {
			t.Errorf("after the clear: row = %q", got)
		}
	}
	if out, err := run(path, "list", "--show-ids"); err != nil || !strings.Contains(out, id) {
		t.Errorf("list --show-ids: error = %v, output = %q", err, out)
	}
}

func TestPayeeEdit_Refuses(t *testing.T) {
	path, _ := payeeFile(t)
	if _, err := run(path, "edit", "--name", "Corner Market", "--default-category", "Food"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "Corner Market"}, "--default-category"},
		{[]string{"--name", "Nobody", "--default-category", "Food"}, `payee "Nobody" not found`},
		{[]string{"--name", "", "--default-category", "Food"}, "not found"},
		{[]string{"--name", "Corner Market", "--default-category", "Nothing"}, `category "Nothing" not found`},
		{[]string{"--name", "Corner Market", "--default-category", categorydom.ValueAdjustmentCategoryName}, "system category"},
	} {
		_, err := run(path, append([]string{"edit"}, tc.args...)...)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("payee edit %q: error = %v, want %q", tc.args, err, tc.want)
		}
	}
	if got := listed(t, path); got != "Corner Market Food" {
		t.Errorf("after the refused edits: row = %q", got)
	}
}

// A payee of an older file can have a system category as its default: the list
// shows it, and an empty --default-category clears it.
func TestPayeeEdit_ClearsAStoredSystemCategory(t *testing.T) {
	path, _ := payeeFile(t)
	if _, err := run(path, "edit", "--name", "Corner Market", "--default-category", "Food:Groceries"); err != nil {
		t.Fatal(err)
	}
	database, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = database.Conn().ExecContext(t.Context(), "UPDATE categories SET system_category = true WHERE name = 'Groceries'")
	database.Close()
	if err != nil {
		t.Fatal(err)
	}
	if got := listed(t, path); got != "Corner Market Food:Groceries" {
		t.Errorf("row = %q, want the stored category", got)
	}
	if _, err := run(path, "edit", "--name", "Corner Market", "--default-category", ""); err != nil {
		t.Fatal(err)
	}
	if got := listed(t, path); got != "Corner Market -" {
		t.Errorf("after the clear: row = %q", got)
	}
}
