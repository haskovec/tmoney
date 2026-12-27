package cli

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// aliasTestFile makes a file with an account and the payees "Contoso Market"
// and "Fabrikam", and returns its path and the account.
func aliasTestFile(t *testing.T, dir string) (string, *account.Account) {
	t.Helper()
	database, dbPath := dbtest.NewFileIn(t, dir, "test.tdb")
	defer database.Close()
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	for _, name := range []string{"Contoso Market", "Fabrikam"} {
		if err := payee.NewRepository(database).Create(t.Context(), payee.NewPayee(name)); err != nil {
			t.Fatalf("create payee: %v", err)
		}
	}
	return dbPath, acct
}

// aliasRun runs a command and returns its output.
func aliasRun(t *testing.T, args ...string) (string, error) {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith(args, stdout, stderr)
	return stdout.String(), err
}

// mustAliasRun is aliasRun for a command that must succeed.
func mustAliasRun(t *testing.T, args ...string) string {
	t.Helper()
	out, err := aliasRun(t, args...)
	if err != nil {
		t.Fatalf("tmoney %s: %v", strings.Join(args, " "), err)
	}
	return out
}

// TestPayeeAlias_UsedByImport: an alias that the command adds gives the payee
// in the preview of an import and in the import, and after the delete the same
// name is a new payee.
func TestPayeeAlias_UsedByImport(t *testing.T) {
	dir := t.TempDir()
	dbPath, acct := aliasTestFile(t, dir)
	csvPath := filepath.Join(dir, "import.csv")
	if err := writeImportTestFile(csvPath, "Date,Amount,Payee\n2024-03-01,-5.00,CONTOSO MKT 0042\n"); err != nil {
		t.Fatalf("write CSV: %v", err)
	}
	preview := []string{"import", csvPath, "--file", dbPath, "--account", "Checking"}
	const newPayee = "New payees: 1 (will be created)\n  CONTOSO MKT 0042\n"
	if out := mustAliasRun(t, preview...); !strings.Contains(out, newPayee) {
		t.Fatalf("preview with no alias does not show the new payee:\n%s", out)
	}

	added := mustAliasRun(t, "payee", "alias", "add", "--file", dbPath, "--payee", "Contoso Market", "--pattern", "contoso mkt")
	if !strings.Contains(added, "Payee: Contoso Market\n") || !strings.Contains(added, "Match: contains\n") {
		t.Errorf("alias add output:\n%s", added)
	}
	if out := mustAliasRun(t, preview...); strings.Contains(out, "New payees") {
		t.Errorf("preview with the alias shows a new payee:\n%s", out)
	}
	mustAliasRun(t, append(preview, "--confirm")...)

	database, err := db.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	payees := payee.NewRepository(database)
	market, err := payees.GetByName(t.Context(), "Contoso Market")
	if err != nil {
		t.Fatal(err)
	}
	if all, err := payees.List(t.Context()); err != nil || len(all) != 2 {
		t.Errorf("%d payees after the import, %v; want 2", len(all), err)
	}
	rows, err := transaction.NewRepository(database).ListByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].PayeeID.ID != market.ID {
		t.Errorf("rows after the import = %+v; want one of Contoso Market", rows)
	}
	database.Close()

	_, rest, _ := strings.Cut(added, "ID: ")
	id, _, _ := strings.Cut(rest, "\n")
	if out := mustAliasRun(t, "payee", "alias", "delete", "--file", dbPath, id); !strings.Contains(out, `Deleted alias "contoso mkt" (contains)`) {
		t.Errorf("alias delete output:\n%s", out)
	}
	if out := mustAliasRun(t, preview...); !strings.Contains(out, newPayee) {
		t.Errorf("preview after the delete does not show the new payee:\n%s", out)
	}
	if _, err := aliasRun(t, "payee", "alias", "delete", "--file", dbPath, id); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Errorf("second delete error = %v, want not found", err)
	}
}

func TestPayeeAlias_List(t *testing.T) {
	dbPath, _ := aliasTestFile(t, t.TempDir())
	list := []string{"payee", "alias", "list", "--file", dbPath}
	if out := mustAliasRun(t, list...); !strings.Contains(out, "No aliases found.") {
		t.Errorf("list with no alias:\n%s", out)
	}
	for _, a := range [][3]string{
		{"Contoso Market", `^cts \d+`, "regex"},
		{"Contoso Market", "cts ", "starts-with"},
		{"Fabrikam", "CTS", "exact"},
	} {
		mustAliasRun(t, "payee", "alias", "add", "--file", dbPath, "--payee", a[0], "--pattern", a[1], "--match", a[2])
	}

	inOrder := func(out string, want ...string) {
		t.Helper()
		rest := out
		for _, w := range want {
			_, after, ok := strings.Cut(rest, w)
			if !ok {
				t.Fatalf("list does not show %q in its place:\n%s", w, out)
			}
			rest = after
		}
	}
	inOrder(mustAliasRun(t, list...), `"CTS"`, "Fabrikam", `"cts "`, "Contoso Market", `"^cts \d+"`, "Contoso Market", "Showing 3 alias(es)")

	out := mustAliasRun(t, append(list, "--payee", "Contoso Market")...)
	inOrder(out, `"cts "`, `"^cts \d+"`, "Showing 2 alias(es)")
	if strings.Contains(out, "Fabrikam") {
		t.Errorf("list of one payee shows another:\n%s", out)
	}
}

func TestPayeeAlias_Refusals(t *testing.T) {
	dbPath, _ := aliasTestFile(t, t.TempDir())
	mustAliasRun(t, "payee", "alias", "add", "--file", dbPath, "--payee", "Contoso Market", "--pattern", "cts")
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"empty pattern", []string{"add", "--payee", "Fabrikam", "--pattern", ""}, "pattern"},
		{"pattern of another payee", []string{"add", "--payee", "Fabrikam", "--pattern", "CTS"}, `payee "Contoso Market" already has the alias "cts"`},
		{"bad regex", []string{"add", "--payee", "Fabrikam", "--pattern", "fab(", "--match", "regex"}, "missing closing"},
		{"bad match type", []string{"add", "--payee", "Fabrikam", "--pattern", "fab", "--match", "ends-with"}, "invalid match type"},
		{"name of another payee", []string{"add", "--payee", "Fabrikam", "--pattern", "Contoso Market", "--match", "exact"}, "name of another payee"},
		{"unknown payee", []string{"add", "--payee", "Nobody", "--pattern", "nob"}, `payee "Nobody" not found`},
		{"list of an unknown payee", []string{"list", "--payee", "Nobody"}, `payee "Nobody" not found`},
		{"delete with a bad ID", []string{"delete", "cts"}, "invalid alias ID"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := aliasRun(t, append([]string{"payee", "alias", "--file", dbPath}, tt.args...)...)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error = %v, want one with %q", err, tt.want)
			}
		})
	}
	if out := mustAliasRun(t, "payee", "alias", "list", "--file", dbPath); !strings.Contains(out, "Showing 1 alias(es)") {
		t.Errorf("the refused commands changed the aliases:\n%s", out)
	}
}
