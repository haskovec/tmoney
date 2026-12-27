package cli

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/config/configtest"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/spf13/cobra"
)

// These tests pin HIGH-45: a path that starts with "~" names a file in the
// home folder wherever the CLI takes a path. Each test gives itself a home,
// a config folder and a working folder, all temporary, so that no test reads
// or writes the real ones, and checks that no command makes a folder "~" in
// the working folder.

// isolateHome gives the test a temporary home folder, with the config folder
// in it, and a temporary working folder. It returns both, the working folder
// as os.Getwd names it.
func isolateHome(t *testing.T) (home, work string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Chdir(t.TempDir())
	work, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	return home, work
}

// assertEmptyFolder fails the test for each entry of dir: a command that read
// a "~" path as it is made a folder "~" in the working folder.
func assertEmptyFolder(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("the working folder has %q; want nothing", e.Name())
	}
}

// stubRunProgram makes launchTUI record the absolute path of the file that
// it opens, in place of a run of the TUI, which needs a terminal.
func stubRunProgram(t *testing.T) *[]string {
	t.Helper()
	var opened []string
	orig := runProgram
	runProgram = func(database *db.DB, _ *config.Config, _ string) error {
		path, err := filepath.Abs(database.Path())
		if err != nil {
			t.Error(err)
		}
		opened = append(opened, path)
		return nil
	}
	t.Cleanup(func() { runProgram = orig })
	return &opened
}

// lastFile reads the last file of the config on disk.
func lastFile(t *testing.T) string {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg.LastFile
}

// TestLaunchTUI_TildePaths starts the TUI on "~/data/fin.tdb" each way that
// the path can come: a positional argument, -f, --file= and the last file of
// the config. Each start opens a new database at <home>/data/fin.tdb, makes
// no folder "~" in the working folder, and keeps the expanded path as the
// last file. Before, the os read the path as it was: the start made a folder
// "~" with a new, empty database in the working folder, and the config kept
// "~/data/fin.tdb".
func TestLaunchTUI_TildePaths(t *testing.T) {
	for _, tc := range []struct {
		name     string
		args     []string
		inConfig bool
	}{
		{name: "argument", args: []string{"~/data/fin.tdb"}},
		{name: "-f", args: []string{"-f", "~/data/fin.tdb"}},
		{name: "--file=", args: []string{"--file=~/data/fin.tdb"}},
		{name: "config", inConfig: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home, work := isolateHome(t)
			configtest.EnableSave(t)
			opened := stubRunProgram(t)
			want := filepath.Join(home, "data", "fin.tdb")
			if tc.inConfig {
				cfg, err := config.Load()
				if err != nil {
					t.Fatal(err)
				}
				cfg.LastFile = "~/data/fin.tdb" // as an older tmoney kept it
				if err := cfg.Save(); err != nil {
					t.Fatal(err)
				}
			}

			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			if err := ExecuteWith(tc.args, stdout, stderr); err != nil {
				t.Fatalf("ExecuteWith(%q): %v", tc.args, err)
			}
			if !slices.Equal(*opened, []string{want}) {
				t.Errorf("the TUI opened %q, want [%q]", *opened, want)
			}
			if _, err := os.Stat(want); err != nil {
				t.Errorf("no database at %s: %v", want, err)
			}
			if got := lastFile(t); got != want {
				t.Errorf("the config's last file = %q, want %q", got, want)
			}
			assertEmptyFolder(t, work)
		})
	}
}

// TestLaunchTUI_ResumeTildePath: a resume of "~/fin.tdb" opens the file in
// the home folder, and when it is not there, the error names the expanded
// path and nothing is made.
func TestLaunchTUI_ResumeTildePath(t *testing.T) {
	home, work := isolateHome(t)
	opened := stubRunProgram(t)
	want := filepath.Join(home, "fin.tdb")
	args := []string{"-f", "~/fin.tdb", "--resume", "dashboard"}

	err := ExecuteWith(args, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "cannot resume: "+want+" does not exist") {
		t.Fatalf("resume of a missing ~/fin.tdb: err = %v, want \"cannot resume: %s does not exist\"", err, want)
	}
	if len(*opened) != 0 {
		t.Fatalf("the failed resume opened %q", *opened)
	}

	database, _ := dbtest.NewFileIn(t, home, "fin.tdb")
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	if err := ExecuteWith(args, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("resume of ~/fin.tdb: %v", err)
	}
	if !slices.Equal(*opened, []string{want}) {
		t.Errorf("the resume opened %q, want [%q]", *opened, want)
	}
	assertEmptyFolder(t, work)
}

// TestLaunchTUI_RelativeFileReopensFromAnotherFolder: a start on a relative
// path keeps its absolute path as the last file, so a later start with no
// file, in another folder, opens the same file. Before, the config kept
// "rel.tdb", and the second start made a new, empty rel.tdb in the other
// folder.
func TestLaunchTUI_RelativeFileReopensFromAnotherFolder(t *testing.T) {
	_, work := isolateHome(t)
	configtest.EnableSave(t)
	opened := stubRunProgram(t)
	want := filepath.Join(work, "rel.tdb")

	if err := ExecuteWith([]string{"rel.tdb"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("start on rel.tdb: %v", err)
	}
	other := t.TempDir()
	t.Chdir(other)
	if err := ExecuteWith(nil, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("start with no file: %v", err)
	}
	if !slices.Equal(*opened, []string{want, want}) {
		t.Errorf("the starts opened %q, want [%q %q]", *opened, want, want)
	}
	assertEmptyFolder(t, other)
}

// TestCLI_TildeFileArguments runs each command that takes a path with "~"
// paths, in the forms that a shell does not expand: --file=~/x and a quoted
// "~/x" (an argument as typed). Each command works on the file in the home
// folder and makes no folder "~" in the working folder. Before, db backup and
// db restore failed ("no such file"), import and price import could not open
// their file, export and theme generate-from-wal wrote into a folder "~"
// (or failed when there was none), and the config kept "~/fin.tdb".
func TestCLI_TildeFileArguments(t *testing.T) {
	walColors, err := os.ReadFile(filepath.Join("theme", "testdata", "wal-sample-colors.json"))
	if err != nil {
		t.Fatal(err)
	}
	home, work := isolateHome(t)
	configtest.EnableSave(t)
	cache := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", cache)
	if err := os.MkdirAll(filepath.Join(cache, "wal"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "wal", "colors.json"), walColors, 0o600); err != nil {
		t.Fatal(err)
	}

	database, dbPath := dbtest.NewFileIn(t, home, "fin.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), types.MustParseDate("2000-01-01"))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	if err := transaction.NewRepository(database).Create(t.Context(), transaction.NewTransaction(acct.ID, types.MustParseDate("2024-02-01"), types.MustNewMoney("-50.00"))); err != nil {
		t.Fatal(err)
	}
	if err := security.NewRepository(database).Create(t.Context(), security.NewSecurity("FICT", "Fictional Growth Fund", security.TypeMutualFund)); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{
		"bank.csv":   "Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n",
		"prices.csv": "Date,Ticker,Price\n2024-03-01,FICT,20.00\n",
	} {
		if err := os.WriteFile(filepath.Join(home, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	run := func(t *testing.T, args ...string) string {
		t.Helper()
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		if err := ExecuteWith(args, stdout, stderr); err != nil {
			t.Fatalf("ExecuteWith(%q): %v\nstderr: %s", args, err, stderr)
		}
		assertEmptyFolder(t, work)
		return stdout.String()
	}

	out := run(t, "--file=~/fin.tdb", "db", "backup")
	backupPath, ok := strings.CutPrefix(strings.TrimSpace(out), "Backup created: ")
	if !ok || filepath.Dir(backupPath) != home {
		t.Fatalf("db backup printed %q, want a backup in %s", out, home)
	}
	if out := run(t, "--file=~/fin.tdb", "db", "list-backups"); !strings.Contains(out, "1 backup(s) found") {
		t.Errorf("db list-backups does not list the backup:\n%s", out)
	}
	if out := run(t, "--file=~/fin.tdb", "db", "restore", "~/"+filepath.Base(backupPath)); !strings.Contains(out, "Restore complete.") {
		t.Errorf("db restore printed %q, want \"Restore complete.\"", out)
	}
	if out := run(t, "--file=~/fin.tdb", "import", "~/bank.csv", "--account", "Checking"); !strings.Contains(out, "IMPORT PREVIEW") {
		t.Errorf("import printed %q, want a preview", out)
	}
	if out := run(t, "--file=~/fin.tdb", "price", "import", "~/prices.csv"); !strings.Contains(out, "Imported:       1") {
		t.Errorf("price import printed %q, want 1 price imported", out)
	}
	run(t, "--file=~/fin.tdb", "export", "~/out.csv")
	if _, err := os.Stat(filepath.Join(home, "out.csv")); err != nil {
		t.Errorf("export wrote no %s: %v", filepath.Join(home, "out.csv"), err)
	}
	run(t, "theme", "generate-from-wal", "--output", "~/themes/wal.toml")
	if _, err := os.Stat(filepath.Join(home, "themes", "wal.toml")); err != nil {
		t.Errorf("theme generate-from-wal wrote no %s: %v", filepath.Join(home, "themes", "wal.toml"), err)
	}
	run(t, "--file=~/fin.tdb", "account", "list")
	if got := lastFile(t); got != dbPath {
		t.Errorf("the config's last file = %q, want %q", got, dbPath)
	}
}

// TestCLI_TildeWithNoHome: with no home folder, each command refuses a "~"
// path with a *db.HomeUnknownError and writes nothing. Read as it is, the
// path names a folder "~" in the working folder, which no user means.
func TestCLI_TildeWithNoHome(t *testing.T) {
	_, work := isolateHome(t)
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	opened := stubRunProgram(t)

	for _, args := range [][]string{
		{"~/fin.tdb"},
		{"--file=~/fin.tdb"},
		{"--file=~/fin.tdb", "db", "backup"},
		{"--file=~/fin.tdb", "account", "list"},
		{"db", "create", "~/fin.tdb"},
		{"--file=fin.tdb", "db", "restore", "~/backup.tdb"},
		{"--file=fin.tdb", "import", "~/bank.csv", "--account", "Checking"},
		{"--file=fin.tdb", "price", "import", "~/prices.csv"},
		{"--file=fin.tdb", "export", "~/out.csv"},
		{"theme", "generate-from-wal", "--output", "~/wal.toml"},
	} {
		err := ExecuteWith(args, &bytes.Buffer{}, &bytes.Buffer{})
		if _, ok := errors.AsType[*db.HomeUnknownError](err); !ok {
			t.Errorf("ExecuteWith(%q) with no home: err = %v, want a *db.HomeUnknownError", args, err)
		}
	}
	if len(*opened) != 0 {
		t.Errorf("the TUI opened %q", *opened)
	}
	assertEmptyFolder(t, work)
}

// TestFileFlag_ExpandedBeforeASubcommandHook gives a real subcommand (db) a
// child with a persistent pre-run hook of its own, and the child's child one
// more, and runs the deepest with --file=~/fin.tdb. The root's hook still
// expands the flag, and runs first: each hook and the command see the
// expanded path. Without cobra.EnableTraverseRunHooks, cobra runs only the
// hook nearest to the command, which took the place of the root's, and the
// command got "~/fin.tdb" as typed.
func TestFileFlag_ExpandedBeforeASubcommandHook(t *testing.T) {
	home, _ := isolateHome(t)
	want := filepath.Join(home, "fin.tdb")

	root := newRootCmd()
	var dbCmd *cobra.Command
	for _, c := range root.Commands() {
		if c.Name() == "db" {
			dbCmd = c
		}
	}
	if dbCmd == nil {
		t.Fatal("the root has no db command")
	}
	var seen []string
	record := func(who string) func(*cobra.Command, []string) error {
		return func(cmd *cobra.Command, _ []string) error {
			file, err := cmd.Flags().GetString("file")
			seen = append(seen, who+"="+file)
			return err
		}
	}
	outer := &cobra.Command{Use: "fictional-outer", PersistentPreRunE: record("outer hook")}
	inner := &cobra.Command{Use: "fictional-inner", PersistentPreRunE: record("inner hook"), RunE: record("command")}
	outer.AddCommand(inner)
	dbCmd.AddCommand(outer)

	root.SetArgs([]string{"--file=~/fin.tdb", "db", "fictional-outer", "fictional-inner"})
	root.SetOut(&bytes.Buffer{})
	root.SetErr(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	wantSeen := []string{"outer hook=" + want, "inner hook=" + want, "command=" + want}
	if !slices.Equal(seen, wantSeen) {
		t.Errorf("the hooks and the command saw %q, want %q", seen, wantSeen)
	}
}

// TestLaunchTUI_NameWithoutExtension starts the TUI on "~/finances", which
// makes ~/finances.tdb, then with no file, then on "~/finances" again: each
// start opens ~/finances.tdb, and the config's last file is that file. Before,
// the config kept ~/finances, so the start with no file failed ("file already
// exists: ~/finances.tdb"), and so did the second start on "~/finances". A
// file on file without ".tdb" is opened as it is.
func TestLaunchTUI_NameWithoutExtension(t *testing.T) {
	home, work := isolateHome(t)
	configtest.EnableSave(t)
	opened := stubRunProgram(t)
	want := filepath.Join(home, "finances.tdb")

	for _, step := range []struct {
		name string
		args []string
	}{
		{"start on ~/finances", []string{"~/finances"}},
		{"start with no file", nil},
		{"second start on ~/finances", []string{"~/finances"}},
	} {
		*opened = nil
		if err := ExecuteWith(step.args, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
			t.Errorf("%s: %v", step.name, err)
			continue
		}
		if !slices.Equal(*opened, []string{want}) {
			t.Errorf("%s opened %q, want [%q]", step.name, *opened, want)
		}
		if got := lastFile(t); got != want {
			t.Errorf("%s: the config's last file = %q, want %q", step.name, got, want)
		}
	}

	plain := filepath.Join(home, "plain")
	if err := os.Rename(want, plain); err != nil {
		t.Fatal(err)
	}
	*opened = nil
	if err := ExecuteWith([]string{"~/plain"}, &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
		t.Fatalf("start on ~/plain: %v", err)
	}
	if !slices.Equal(*opened, []string{plain}) {
		t.Errorf("the start on ~/plain opened %q, want [%q]", *opened, plain)
	}
	if _, err := os.Stat(plain + ".tdb"); err == nil {
		t.Errorf("the start on ~/plain made %s", plain+".tdb")
	}
	assertEmptyFolder(t, work)
}
