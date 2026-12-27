package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/cli/cmdutil"
	"github.com/haskovec/tmoney/internal/ctxtest"
)

// runIn runs a command in ctx.
func runIn(ctx context.Context, args ...string) (stdout, stderr string, err error) {
	var out, errOut bytes.Buffer
	err = execute(ctx, args, &out, &errOut, func(ctx context.Context) (context.Context, context.CancelFunc) {
		return ctx, func() {}
	})
	return out.String(), errOut.String(), err
}

// interruptFile is a file on which each command below has work to do. Its first
// command posts the schedules that are due.
func interruptFile(t *testing.T) (path, scheduleID string) {
	t.Helper()
	path, due := autoPostFile(t)
	for _, args := range [][]string{
		{"account", "add", "--name", "Alder Brokerage", "--type", "investment", "--opening-date", "2020-01-01"},
		{"account", "add", "--name", "Fir Savings", "--type", "savings", "--opening-date", "2020-01-01"},
		{"investment", "deposit", "--account", "Alder Brokerage", "--amount", "5000", "--date", "2020-01-02"},
		{"investment", "buy", "--account", "Alder Brokerage", "--ticker", "ACME", "--date", "2020-01-03", "--shares", "10", "--amount", "100"},
		{"transaction", "add", "--account", "Cedar Checking", "--amount=-31", "--date", "2024-02-01"},
		{"transaction", "add", "--account", "Fir Savings", "--amount", "31", "--date", "2024-02-01"},
		{"transaction", "add", "--account", "Cedar Checking", "--amount=-32", "--date", "2024-03-01"},
		{"transaction", "add", "--account", "Fir Savings", "--amount", "32", "--date", "2024-03-01"},
		{"investment", "split", "--ticker", "ACME", "--ratio", "2:1", "--date", "2020-08-31"},
	} {
		if _, stderr, err := runCommand(t, append([]string{"-f", path}, args...)...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
	}
	return path, due.ID.String()
}

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	content, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

var idOrTime = regexp.MustCompile(`[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}|\d{4}-\d\d-\d\d \d\d:\d\d:\d\d[.\d]*(\+\d\d)?`)

// plainRows is fileRows without what differs between two runs of a command:
// the new IDs and the times.
func plainRows(t *testing.T, path string) map[string][]string {
	t.Helper()
	state := fileRows(t, path)
	for table, rows := range state {
		for i, row := range rows {
			rows[i] = idOrTime.ReplaceAllString(row, "?")
		}
		slices.Sort(state[table])
	}
	return state
}

func sameRows(a, b map[string][]string) bool { return len(changedTables(a, b)) == 0 }

// newInvestmentID returns the ID of the investment transaction of a type that
// is in the file at path, but not in the file at old.
func newInvestmentID(t *testing.T, path, typ, old string) string {
	t.Helper()
	var oldRows []string
	if old != "" {
		oldRows = fileRows(t, old)["investment_transactions"]
	}
	for _, row := range fileRows(t, path)["investment_transactions"] {
		if strings.Contains(strings.ToLower(row), typ) && !slices.Contains(oldRows, row) {
			return regexp.MustCompile(`'id': '?([0-9a-f-]{36})`).FindStringSubmatch(row)[1]
		}
	}
	t.Fatalf("no new %s in %s", typ, path)
	return ""
}

// A cancel at each point of enable-lots and disable-lots for all accounts.
// The error says how far the command came, and does not point to an error
// above it: there is none.
func TestACancelOfLotsForAllAccounts_SaysWhereItStopped(t *testing.T) {
	noLots, _ := autoPostFile(t) // with two investment accounts
	lots := filepath.Join(t.TempDir(), "lots.tdb")
	run := func(path string, args ...string) {
		t.Helper()
		if _, stderr, err := runCommand(t, append([]string{"-f", path}, args...)...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
	}
	run(noLots, "investment", "disable-lots", "--all", "--confirm")
	copyFile(t, noLots, lots)
	run(lots, "investment", "enable-lots", "--all", "--confirm")

	stoppedAt := regexp.MustCompile(`^interrupted: stopped after (\d) of 2 accounts: context canceled$`)
	accountLine := regexp.MustCompile(`: (lot tracking|preview)`)
	for _, tc := range []struct {
		name, file string
		args       []string
	}{
		{"enable", noLots, []string{"investment", "enable-lots", "--all", "--confirm"}},
		{"enable preview", noLots, []string{"investment", "enable-lots", "--all"}},
		{"disable", lots, []string{"investment", "disable-lots", "--all", "--confirm"}},
		{"disable preview", lots, []string{"investment", "disable-lots", "--all"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seen := map[string]bool{}
			for n := 1; ; n++ {
				path := filepath.Join(t.TempDir(), "fin.tdb")
				copyFile(t, tc.file, path)
				stdout, _, err := runIn(ctxtest.CancelAtCheck(t, n), append([]string{"-f", path}, tc.args...)...)
				if err == nil {
					break // the command makes fewer than n checks
				}
				if strings.Contains(err.Error(), "see above") {
					t.Errorf("cancel at check %d: error = %q, but no error is above it", n, err)
				}
				m := stoppedAt.FindStringSubmatch(err.Error())
				if m == nil {
					continue // the cancel came before the first account or after the last one
				}
				seen[m[1]] = true
				if !errors.Is(err, context.Canceled) {
					t.Errorf("cancel at check %d: error = %v, want context.Canceled in it", n, err)
				}
				if done := strconv.Itoa(len(accountLine.FindAllString(stdout, -1))); done != m[1] {
					t.Errorf("cancel at check %d: error = %q after %s accounts:\n%s", n, err, done, stdout)
				}
			}
			if !seen["0"] || !seen["1"] {
				t.Errorf("stopped after %v accounts, want 0 and 1", seen)
			}
		})
	}
}

// A cancel at each point of a command that writes. The command fails and says
// that it was interrupted. It did all of its change or nothing of it, it says
// so when the change is saved, and a file that it changed has an auto-backup.
// An import and a link of transfers write row by row: they keep a part.
func TestACancelledWrite_IsAllOrNothing(t *testing.T) {
	due, _ := autoPostFile(t) // two schedules are due
	posted, scheduleID := interruptFile(t)
	dir := t.TempDir()
	statement := filepath.Join(dir, "bank.csv")
	if err := os.WriteFile(statement, []byte("Date,Payee,Amount\n2024-01-02,Corner Shop,-3.00\n2024-01-03,Book Shop,-4.00\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	euro := filepath.Join(dir, "euro.tdb")
	copyFile(t, posted, euro)
	for _, args := range [][]string{
		{"account", "add", "--name", "Hazel Brokerage", "--type", "investment", "--currency", "EUR", "--opening-date", "2020-01-01"},
		{"investment", "deposit", "--account", "Hazel Brokerage", "--amount", "500", "--date", "2020-01-02"},
	} {
		if _, stderr, err := runCommand(t, append([]string{"-f", euro}, args...)...); err != nil {
			t.Fatalf("%v: %v\n%s", args, err, stderr)
		}
	}
	buyID := newInvestmentID(t, posted, "buy", "")
	euroID := newInvestmentID(t, euro, "deposit", posted)

	const autoPosted = "only the schedules"
	for _, tc := range []struct {
		name string
		file string
		part string // in the output when a cancel keeps a part of the change; "" when it must not
		args []string
	}{
		{"auto-post", due, autoPosted, []string{"category", "add", "--name", "Fictional Snacks", "--type", "expense"}},
		{"buy with catch-up", posted, "", []string{"investment", "buy", "--account", "Alder Brokerage", "--ticker", "ACME", "--date", "2020-02-03", "--shares", "4", "--amount", "40", "--catch-up-splits"}},
		{"edit with a status", posted, "", []string{"investment", "edit", "--txn-id", buyID, "--memo", "Fictional", "--status", "cleared"}},
		{"edit of the status only", euro, "", []string{"investment", "edit", "--txn-id", euroID, "--status", "cleared"}},
		{"transaction add", posted, "", []string{"transaction", "add", "--account", "Cedar Checking", "--amount=-7.50", "--date", "2024-01-02", "--payee", "Corner Shop"}},
		{"schedule post", posted, "", []string{"scheduled", "post", scheduleID}},
		{"schedule skip", posted, "", []string{"scheduled", "skip", scheduleID}},
		{"reconcile start", posted, "", []string{"reconcile", "start", "--account", "Cedar Checking", "--statement-date", "2024-01-31", "--statement-balance", "995"}},
		{"import", posted, "Created:   1", []string{"import", statement, "--account", "Cedar Checking", "--confirm"}},
		{"link transfers", posted, "Linked:    1 pairs", []string{"transfer", "link", "--confirm"}},
		{"enable lots", posted, "enabled", []string{"investment", "enable-lots", "--all", "--confirm"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := plainRows(t, tc.file)
			done := filepath.Join(t.TempDir(), "done.tdb")
			copyFile(t, tc.file, done)
			args := func(path string) []string { return append([]string{"-f", path}, tc.args...) }
			fullOut, stderr, err := runCommand(t, args(done)...)
			if err != nil {
				t.Fatalf("not cancelled: %v\n%s", err, stderr)
			}
			full := plainRows(t, done)
			if sameRows(before, full) {
				t.Fatal("the command changed nothing")
			}

			untouched, whole, parts := 0, 0, 0
			for n := 1; ; n++ {
				path := filepath.Join(t.TempDir(), "fin.tdb")
				copyFile(t, tc.file, path)
				stdout, stderr, err := runIn(ctxtest.CancelAtCheck(t, n), args(path)...)
				if err == nil {
					break // the command makes fewer than n checks
				}
				interrupted, ok := errors.AsType[*InterruptedError](err)
				if !ok {
					t.Fatalf("cancel at check %d: error = %v, want an *InterruptedError", n, err)
				}
				if strings.Contains(stderr, "warning") {
					t.Errorf("cancel at check %d: stderr = %q, want no warning", n, stderr)
				}
				after := plainRows(t, path)
				changed := !sameRows(before, after)
				backups, _ := filepath.Glob(filepath.Join(filepath.Dir(path), "*"+backup.AutoBackupInfix+"*"))
				if changed != (len(backups) == 1) {
					t.Errorf("cancel at check %d (%v): changed = %v with %d auto-backups", n, err, changed, len(backups))
				}
				switch {
				case !changed:
					untouched++
					if interrupted.Saved {
						t.Errorf("cancel at check %d: %v, but nothing is saved", n, err)
					}
				case sameRows(full, after):
					whole++
					if !interrupted.Saved {
						t.Errorf("cancel at check %d: %v, but the change is saved", n, err)
					}
					if idOrTime.ReplaceAllString(stdout, "?") != idOrTime.ReplaceAllString(fullOut, "?") {
						t.Errorf("cancel at check %d after the save: output\n%s\nwant\n%s", n, stdout, fullOut)
					}
				case tc.part != "":
					parts++
					if tc.part != autoPosted && (!interrupted.Saved || !strings.Contains(stdout, tc.part)) {
						t.Errorf("cancel at check %d: %v, output\n%s\nwant that a part is saved", n, err, stdout)
					}
				default:
					t.Errorf("cancel at check %d (%v): a part of the change is on file: %v", n, err, changedTables(before, after))
				}
			}
			if untouched == 0 {
				t.Error("no cancel came before the change")
			}
			if whole == 0 || (parts == 0) != (tc.part == "") {
				t.Errorf("%d cancels before the change, %d in it, %d after it", untouched, parts, whole)
			}
		})
	}
}

// A command that finished its work before the cancel still fails, and does
// not ask the user to run it again.
func TestACancelAfterTheWork(t *testing.T) {
	path, _ := autoPostFile(t)
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"account", "list"}, "Error: interrupted\n"},
		{[]string{"category", "add", "--name", "Fictional Snacks", "--type", "expense"}, "Error: interrupted, but the change is saved. Do not run the command again\n"},
	} {
		ctx, cancel := context.WithCancel(t.Context())
		out := writerFunc(func(p []byte) (int, error) { cancel(); return len(p), nil })
		err := execute(ctx, append([]string{"-f", path}, tc.args...), out, io.Discard, context.WithCancel)
		var stderr bytes.Buffer
		if code := Exit(err, &stderr); code != 130 || stderr.String() != tc.want {
			t.Errorf("%v: exit %d, stderr %q; want 130, %q", tc.args, code, stderr.String(), tc.want)
		}
	}
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// A command gets the context that Ctrl-C cancels. The TUI does not: it reads
// Ctrl-C itself, and a cancel of its context would stop its saves.
func TestOnlyACommandIsCancelable(t *testing.T) {
	defer SwapTUILauncher(func(string) error { return nil })()
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{nil, false},
		{[]string{"fin.tdb"}, false},
		{[]string{"-f", "fin.tdb"}, false},
		{[]string{"version"}, true},
		{[]string{"-f", "fin.tdb", "theme", "list"}, true},
	} {
		got := false
		err := execute(t.Context(), tc.args, io.Discard, io.Discard, func(ctx context.Context) (context.Context, context.CancelFunc) {
			got = true
			return context.WithCancel(ctx)
		})
		if err != nil || got != tc.want {
			t.Errorf("%v: cancelable = %v, error %v; want %v", tc.args, got, err, tc.want)
		}
	}
}

func TestInterruptedError_KeepsTheErrorOfTheCommand(t *testing.T) {
	outErr := &cmdutil.OutputError{Err: io.ErrShortWrite}
	err := &InterruptedError{Err: outErr}
	if got := err.Error(); got != "interrupted: the output is not complete: short write" || !errors.Is(err, io.ErrShortWrite) {
		t.Errorf("error = %q, want it to keep the output error", got)
	}
}
