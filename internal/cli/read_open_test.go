package cli

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// A command that only reads does not auto-post: it changes no row of the file,
// and says on stderr how many schedules are due. A command that writes
// auto-posts first (MED-19).

const (
	dueNotice  = "2 schedules are due to auto-post\n"
	postNotice = "Auto-posted 2 scheduled transaction(s)\n"
)

// autoPostFile makes a file with two monthly auto-post schedules that are due
// (one only by its lead days) and one row for each kind of read command. It
// runs the open-time repairs once, so the file is healthy. It returns the path
// and the schedule that is due today.
func autoPostFile(t *testing.T) (string, *scheduled.Transaction) {
	t.Helper()
	isolateHome(t)
	database, path := dbtest.NewFile(t, "due.tdb")
	defer database.Close()
	svc := app.NewServices(database)
	if err := svc.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	opened := types.MustParseDate("2020-01-01")
	checking := account.NewAccount("Cedar Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), opened)
	must(svc.Account.Create(t.Context(), checking))
	brokerage := account.NewAccount("Birch Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, opened)
	must(svc.Account.Create(t.Context(), brokerage))
	hsa := account.NewAccount("Cedar HSA", account.TypeHSAInvestment, "USD", types.ZeroMoney, opened)
	must(svc.Account.Create(t.Context(), hsa))
	must(investment.NewRepository(database).Create(t.Context(), investment.NewTransaction(hsa.ID, opened, investment.TransactionTypeDeposit, types.MustNewMoney("250"))))
	sec := security.NewSecurity("ACME", "Acme Corp", security.TypeStock)
	must(svc.Security.Create(t.Context(), sec))
	must(price.NewRepository(database).Create(t.Context(), price.NewPrice(sec.ID, opened, types.MustNewMoney("10"), price.SourceManual)))
	must(svc.Transaction.Create(t.Context(), transaction.NewTransaction(checking.ID, opened, types.MustNewMoney("-5"))))

	today := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-12.34"))
	today.SetAutoPost(true)
	must(svc.Scheduled.Create(t.Context(), today))
	lead := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly, types.Today().AddDays(3), types.MustNewMoney("-20"))
	lead.SetAutoPost(true)
	lead.SetPostLeadDays(3)
	must(svc.Scheduled.Create(t.Context(), lead))
	return path, today
}

// fileRows returns every row of every table of the file, by table.
func fileRows(t *testing.T, path string) map[string][]string {
	t.Helper()
	database, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	column := func(query string) []string {
		rows, err := database.Conn().QueryContext(t.Context(), query)
		if err != nil {
			t.Fatalf("%s: %v", query, err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var s string
			if err := rows.Scan(&s); err != nil {
				t.Fatal(err)
			}
			out = append(out, s)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		return out
	}
	state := map[string][]string{}
	for _, table := range column(`SELECT table_name FROM duckdb_tables() WHERE NOT internal`) {
		state[table] = column(fmt.Sprintf(`SELECT CAST(t AS VARCHAR) FROM %q t ORDER BY 1`, table))
	}
	if len(state["scheduled_transactions"]) == 0 || len(state["transactions"]) == 0 {
		t.Fatalf("the file has no schedule or no transaction: %d tables", len(state))
	}
	return state
}

// changedTables names the tables that differ.
func changedTables(before, after map[string][]string) []string {
	var changed []string
	for table, rows := range after {
		if !slices.Equal(rows, before[table]) {
			changed = append(changed, table)
		}
	}
	slices.Sort(changed)
	return changed
}

// runCommand runs a command and returns what it wrote to stdout and to stderr,
// with the notices of the open.
func runCommand(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	var out, errOut bytes.Buffer
	err = ExecuteWith(args, &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestReadCommands_DoNotChangeTheFile(t *testing.T) {
	path, _ := autoPostFile(t)
	statement := filepath.Join(t.TempDir(), "bank.csv")
	if err := os.WriteFile(statement, []byte("Date,Payee,Amount\n2024-01-02,Corner Shop,-3.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	before := fileRows(t, path)

	for _, args := range [][]string{
		{"account", "list"},
		{"account", "balance"},
		{"account", "show", "Cedar Checking"},
		{"category", "list"},
		{"payee", "list"},
		{"payee", "alias", "list"},
		{"transaction", "list", "--account", "Cedar Checking"},
		{"transaction", "search", "shop"},
		{"scheduled", "list"},
		{"scheduled", "list", "--due"},
		{"reconcile", "status", "--account", "Cedar Checking"},
		{"security", "list"},
		{"security", "show", "ACME"},
		{"price", "list", "ACME"},
		{"price", "current", "ACME"},
		{"investment", "list", "--account", "Birch Brokerage"},
		{"investment", "portfolio", "--account", "Birch Brokerage"},
		{"investment", "actions"},
		{"loan", "list"},
		{"report", "net-worth"},
		{"report", "holdings"},
		{"report", "allocation"},
		{"report", "spending", "--year", "2020"},
		{"export", filepath.Join(t.TempDir(), "out.csv")},
		// These write only with --confirm.
		{"import", statement, "--account", "Cedar Checking"},
		{"transfer", "link"},
		{"price", "cleanup"},
		{"investment", "enable-lots", "--all"},
		{"investment", "disable-lots", "--all"},
		{"account", "delete", "Birch Brokerage"},
		{"account", "edit", "--name", "Cedar HSA", "--type", "hsa"},
	} {
		t.Run(strings.Join(args[:2], " "), func(t *testing.T) {
			stdout, stderr, err := runCommand(t, append([]string{"-f", path}, args...)...)
			if err != nil {
				t.Fatalf("error = %v\nstderr = %s", err, stderr)
			}
			if stderr != dueNotice {
				t.Errorf("stderr = %q, want only %q", stderr, dueNotice)
			}
			if strings.Contains(stdout, "auto-post\n") || strings.Contains(stdout, "Auto-posted") {
				t.Errorf("stdout holds the auto-post notice:\n%s", stdout)
			}
			if changed := changedTables(before, fileRows(t, path)); len(changed) > 0 {
				t.Errorf("the command changed %v", changed)
			}
		})
	}
}

// The due list shows a due auto-post schedule: before, the open of the list
// posted it first.
func TestScheduledListDue_ShowsAutoPostSchedules(t *testing.T) {
	path, _ := autoPostFile(t)
	stdout, _, err := runCommand(t, "-f", path, "scheduled", "list", "--due")
	if err != nil || !strings.Contains(stdout, "12.34") {
		t.Errorf("error = %v; the due list does not show the schedule of today:\n%s", err, stdout)
	}
}

// A command that writes auto-posts, with the notice on stderr. A command that
// then fails still shows what the auto-post wrote.
func TestWriteCommands_AutoPostOnOpen(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		fail bool
	}{
		{"saves", []string{"category", "add", "--name", "Garden", "--type", "expense"}, false},
		{"confirmed", []string{"transfer", "link", "--confirm"}, false},
		{"refused", []string{"account", "delete", "No Such Account", "--confirm"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := autoPostFile(t)
			before := fileRows(t, path)
			stdout, stderr, err := runCommand(t, append([]string{"-f", path}, tc.args...)...)
			if (err != nil) != tc.fail {
				t.Fatalf("error = %v, want an error: %v", err, tc.fail)
			}
			if !strings.Contains(stderr, postNotice) || strings.Contains(stdout, "Auto-posted") {
				t.Errorf("stdout = %q, stderr = %q; want %q on stderr only", stdout, stderr, postNotice)
			}
			if got, want := len(fileRows(t, path)["transactions"]), len(before["transactions"])+2; got != want {
				t.Errorf("the file holds %d transactions, want %d", got, want)
			}
		})
	}
}

// A command that auto-posted makes exactly one auto-backup, which holds the
// posted rows, also when it then fails or finds nothing to do. It keeps its own
// error. A command that posted nothing and wrote nothing makes none.
func TestWriteCommands_OneBackupAfterAutoPost(t *testing.T) {
	saves := []string{"category", "add", "--name", "Garden", "--type", "expense"}
	fails := []string{"account", "delete", "No Such Account", "--confirm"}
	nothing := []string{"transfer", "link", "--confirm"}
	noPrices := filepath.Join(t.TempDir(), "prices.csv")
	if err := os.WriteFile(noPrices, []byte("ticker,date,price\nACME,2020-01-01,11\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		args    []string
		due     bool
		wantErr string
		backups int
	}{
		{"saves", saves, true, "", 1},
		{"moves rows", []string{"account", "edit", "--name", "Cedar HSA", "--type", "hsa", "--confirm"}, true, "", 1},
		{"type that moves no row", []string{"account", "edit", "--name", "Cedar Checking", "--type", "savings"}, true, "", 1},
		{"fails", fails, true, "No Such Account", 1},
		{"nothing to do", nothing, true, "", 1},
		{"reads", []string{"account", "list"}, true, "", 0},
		{"fails, none due", fails, false, "No Such Account", 0},
		{"nothing to do, none due", nothing, false, "", 0},
		{"no price imported, none due", []string{"price", "import", noPrices}, false, "", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, _ := autoPostFile(t)
			if !tc.due {
				postDue(t, path)
			}
			_, stderr, err := runCommand(t, append([]string{"-f", path}, tc.args...)...)
			if (err != nil) != (tc.wantErr != "") || err != nil && !strings.Contains(err.Error(), tc.wantErr) {
				t.Errorf("error = %v, want %q", err, tc.wantErr)
			}
			if strings.Contains(stderr, "warning") {
				t.Errorf("stderr = %q, want no warning", stderr)
			}
			if posted := strings.Contains(stderr, postNotice); posted != (tc.due && tc.name != "reads") {
				t.Errorf("stderr = %q; auto-posted: %v", stderr, posted)
			}
			backups, err := backup.ListBackups(path)
			if err != nil {
				t.Fatal(err)
			}
			// The move of rows also makes a manual backup, before it.
			backups = slices.DeleteFunc(backups, func(b backup.BackupInfo) bool { return b.Type != backup.BackupTypeAuto })
			if len(backups) != tc.backups {
				t.Fatalf("the command made %d auto-backups, want %d", len(backups), tc.backups)
			}
			if tc.backups == 1 {
				if changed := changedTables(fileRows(t, path), fileRows(t, backups[0].Path)); len(changed) > 0 {
					t.Errorf("the backup differs from the file in %v", changed)
				}
			}
		})
	}
}

// The end of the command finds its database for each form of --file: it
// compares the path of the open file with the flag, so both must stay the same
// text.
func TestWriteCommands_OneBackupForEachFormOfFile(t *testing.T) {
	path, _ := autoPostFile(t)
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, file, onDisk string }{
		{"relative", "due.tdb", "due.tdb"},
		{"dot", "./due.tdb", "due.tdb"},
		{"dot dot", "../home/./due.tdb", "due.tdb"},
		{"home", "~/due.tdb", "due.tdb"},
		{"home not clean", "~//sub/../due.tdb", "due.tdb"},
		{"name with a tilde", "~due.tdb", "~due.tdb"},
		{"symlink", "link.tdb", "due.tdb"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := filepath.Join(t.TempDir(), "home")
			if err := os.MkdirAll(filepath.Join(home, "sub"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("HOME", home)
			t.Setenv("USERPROFILE", home)
			t.Chdir(home)
			if err := os.WriteFile(tc.onDisk, content, 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.name == "symlink" {
				if err := os.Symlink(tc.onDisk, tc.file); err != nil {
					t.Skipf("no symlink on this system: %v", err)
				}
			}
			_, stderr, err := runCommand(t, "-f", tc.file, "account", "delete", "No Such Account", "--confirm")
			if err == nil || !strings.Contains(err.Error(), "No Such Account") {
				t.Errorf("error = %v, want the unknown account", err)
			}
			if stderr != postNotice {
				t.Errorf("stderr = %q, want only %q", stderr, postNotice)
			}
			if backups, _ := filepath.Glob("*" + backup.AutoBackupInfix + "*"); len(backups) != 1 {
				t.Errorf("auto-backups = %q, want one", backups)
			}
		})
	}
}

// The auto-post of `account edit` can write the first row of the account that
// changes ledgers. The command plans again after it: without --confirm it
// shows that plan and keeps the type, and with --confirm it moves the row.
func TestAccountEditType_PlansAgainAfterAutoPost(t *testing.T) {
	for _, confirm := range []bool{false, true} {
		t.Run(fmt.Sprintf("confirm %v", confirm), func(t *testing.T) {
			path, due := autoPostFile(t)
			database, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			accounts := account.NewRepository(database)
			brokerage, err := accounts.GetByName(t.Context(), "Birch Brokerage")
			if err != nil {
				t.Fatal(err)
			}
			st := scheduled.NewTransactionWithAmount(due.AccountID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-75"))
			st.SetTransfer(brokerage.ID)
			st.SetAutoPost(true)
			if err := app.NewServices(database).Scheduled.Create(t.Context(), st); err != nil {
				t.Fatal(err)
			}
			_ = database.Close()

			args := []string{"-f", path, "account", "edit", "--name", "Birch Brokerage", "--type", "savings"}
			wantOut, wantType, wantRows := "Re-run with --confirm", account.TypeInvestment, 1
			if confirm {
				args = append(args, "--confirm")
				wantOut, wantType, wantRows = "Moved 1 row(s)", account.TypeSavings, 0
			}
			stdout, stderr, err := runCommand(t, args...)
			if err != nil || !strings.Contains(stderr, "Auto-posted 3 scheduled") || !strings.Contains(stdout, wantOut) {
				t.Errorf("error = %v\nstderr = %s\nstdout = %s\nwant %q", err, stderr, stdout, wantOut)
			}

			if database, err = db.Open(t.Context(), path); err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			got, err := account.NewRepository(database).GetByName(t.Context(), "Birch Brokerage")
			if err != nil || got.Type != wantType {
				t.Errorf("type = %v (error %v), want %v", got.Type, err, wantType)
			}
			rows, err := investment.NewRepository(database).ListByAccount(t.Context(), brokerage.ID, investment.TransactionFilter{})
			if err != nil || len(rows) != wantRows {
				t.Errorf("the investment ledger holds %d rows of the account (error %v), want %d", len(rows), err, wantRows)
			}
		})
	}
}

// postDue auto-posts the due schedules of the file.
func postDue(t *testing.T, path string) {
	t.Helper()
	database, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	if _, err := app.NewServices(database).Scheduled.AutoPost(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// A command that acts on one schedule acts on the occurrence that is due now.
// The auto-post of the open leaves out that schedule, and posts the others.
// Before, it posted the due occurrence first: a post then paid the next month
// too, and a skip posted what the user wanted to skip.
func TestScheduleCommands_ActOnTheDueOccurrence(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    func(id string) []string
		posts   int // rows that the named schedule posts
		advance bool
	}{
		{"post", func(id string) []string { return []string{"scheduled", "post", id} }, 1, true},
		{"skip", func(id string) []string { return []string{"scheduled", "skip", id} }, 0, true},
		{"edit", func(id string) []string { return []string{"scheduled", "edit", "--id", id, "--amount", "-99"} }, 0, false},
		{"delete", func(id string) []string { return []string{"scheduled", "delete", id} }, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path, st := autoPostFile(t)
			before := fileRows(t, path)
			_, stderr, err := runCommand(t, append([]string{"-f", path}, tc.args(st.ID.String())...)...)
			if err != nil {
				t.Fatalf("error = %v\nstderr = %s", err, stderr)
			}
			if !strings.Contains(stderr, "Auto-posted 1 scheduled transaction(s)\n") {
				t.Errorf("stderr = %q, want the post of the other schedule", stderr)
			}
			added := len(fileRows(t, path)["transactions"]) - len(before["transactions"])
			if want := 1 + tc.posts; added != want {
				t.Errorf("the command added %d transactions, want %d", added, want)
			}

			database, err := db.Open(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			got, err := scheduled.NewRepository(database).GetByID(t.Context(), st.ID)
			if tc.name == "delete" {
				if err == nil {
					t.Error("the schedule is still on file")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			want := st.NextDate
			if tc.advance {
				want = st.CalculateNextDate()
			}
			if !got.NextDate.Equal(want) {
				t.Errorf("next date = %s, want %s", got.NextDate, want)
			}
		})
	}
}

// TestGuard_CommandsOpenForWhatTheyDo: a command that makes an auto-backup
// writes data, so it must not open the file only for a read; a command that
// makes none must open it for a read. A command with --confirm shows a preview
// without it, so it must not post before it knows that it writes.
func TestGuard_CommandsOpenForWhatTheyDo(t *testing.T) {
	opens := map[string]int{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() && d.Name() == "cmdutil" {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		var open string
		backup, confirm := false, false
		calls := map[string]bool{}
		ast.Inspect(file, func(n ast.Node) bool {
			if lit, ok := n.(*ast.BasicLit); ok && lit.Value == `"confirm"` {
				confirm = true
			}
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			if pkg, ok := sel.X.(*ast.Ident); !ok || pkg.Name != "cmdutil" {
				return true
			}
			calls[sel.Sel.Name] = true
			switch name := sel.Sel.Name; {
			case strings.HasPrefix(name, "OpenFor"):
				open = name
			case name == "AutoBackupAfterModification":
				backup = true
			}
			return true
		})
		if open == "" {
			return nil
		}
		opens[open]++
		if backup == (open == "OpenForRead") {
			t.Errorf("%s: %s, and makes an auto-backup: %v", path, open, backup)
		}
		if confirm != (open == "OpenForConfirm" || open == "OpenForDecision") {
			t.Errorf("%s: %s, and has --confirm: %v", path, open, confirm)
		}
		if open == "OpenForDecision" && (!calls["NoticeAutoPostDue"] || !calls["AutoPost"]) {
			t.Errorf("%s: OpenForDecision, but not both NoticeAutoPostDue and AutoPost", path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if opens["OpenForRead"] == 0 || opens["OpenForWrite"] == 0 {
		t.Errorf("the guard found no commands: %v", opens)
	}
}

// A command that auto-posts and is then refused gets its backup at its end. A
// failure of that backup is a warning on the stderr of the command, and the
// error stays that of the command.
func TestWriteCommands_WarnOfAFailedBackupAtTheEnd(t *testing.T) {
	posted, _ := autoPostFile(t)
	// The name of a backup is longer than this name, and is too long for a file.
	path := filepath.Join(filepath.Dir(posted), strings.Repeat("f", 231)+".tdb")
	if err := os.Rename(posted, path); err != nil {
		t.Fatal(err)
	}

	_, stderr, err := runCommand(t, "account", "delete", "No Such Account", "--confirm", "--file", path)

	if err == nil || !strings.Contains(err.Error(), "No Such Account") {
		t.Errorf("error = %v, want that of the unknown account", err)
	}
	if !strings.HasPrefix(stderr, postNotice+"warning: auto-backup failed: ") {
		t.Errorf("stderr = %q, want the post notice and a warning that the backup failed", stderr)
	}
}

// Only Execute names the streams of the process: a command writes to the
// writers of its cobra command, so ExecuteWith gets all that it prints. The
// check for the terminal's stdout in cmdutil/output.go writes nothing.
func TestGuard_CommandsWriteToTheirWriters(t *testing.T) {
	allowed := map[string]int{"root.go": 2, filepath.Join("cmdutil", "output.go"): 1}
	found := map[string]int{}
	err := filepath.WalkDir(".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if sel, ok := n.(*ast.SelectorExpr); ok {
				switch pkg, _ := sel.X.(*ast.Ident); {
				case pkg == nil:
				case pkg.Name == "os" && (sel.Sel.Name == "Stdout" || sel.Sel.Name == "Stderr"),
					pkg.Name == "fmt" && strings.HasPrefix(sel.Sel.Name, "Print"):
					found[path]++
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !maps.Equal(found, allowed) {
		t.Errorf("uses of os.Stdout, os.Stderr and fmt.Print* by file: %v, want %v", found, allowed)
	}
}
