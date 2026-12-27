package reconcile_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// readStatuses opens the file and reads the status of each row.
func readStatuses(t *testing.T, path string, ids ...types.ID) map[types.ID]transaction.Status {
	t.Helper()
	database, err := db.Open(t.Context(), path)
	if err != nil {
		t.Fatalf("reopen %s: %v", path, err)
	}
	defer database.Close()
	repo := transaction.NewRepository(database)
	out := make(map[types.ID]transaction.Status, len(ids))
	for _, id := range ids {
		txn, err := repo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("read row %s: %v", id, err)
		}
		out[id] = txn.Status
	}
	return out
}

// runReconcile runs one `tmoney reconcile` verb on the file.
func runReconcile(t *testing.T, path string, args ...string) (string, error) {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	args = append(append([]string{"reconcile"}, args...), "--file", path)
	err := cli.ExecuteWith(args, stdout, stderr)
	return stdout.String(), err
}

// markFlowFile is a file with a checking account (opening balance $1,000)
// and a savings account, and these checking rows: two uncleared payments,
// a transfer leg to savings, a void row, a reconciled row and a row dated
// after the statement date of the session that the tests start.
type markFlowFile struct {
	path                                    string
	checking, savings                       *account.Account
	pay1, pay2, leg, void, reconciled, late types.ID
	savingsRow                              types.ID
}

func newMarkFlowFile(t *testing.T) *markFlowFile {
	t.Helper()
	database, path := dbtest.NewFile(t, "flow.tdb")
	svc := app.NewServices(database)
	f := &markFlowFile{path: path}

	open := types.MustParseDate("2024-01-01")
	f.checking = account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000.00"), open)
	f.savings = account.NewAccount("Savings", account.TypeSavings, "USD", types.MustNewMoney("0.00"), open)
	for _, a := range []*account.Account{f.checking, f.savings} {
		if err := svc.Account.Create(t.Context(), a); err != nil {
			t.Fatalf("create account: %v", err)
		}
	}

	row := func(acct *account.Account, date, amount string, status transaction.Status) types.ID {
		t.Helper()
		txn := transaction.NewTransaction(acct.ID, types.MustParseDate(date), types.MustNewMoney(amount))
		txn.SetStatus(status)
		if err := transaction.NewRepository(database).Create(t.Context(), txn); err != nil {
			t.Fatalf("create row: %v", err)
		}
		return txn.ID
	}
	f.pay1 = row(f.checking, "2024-01-05", "-50.00", transaction.StatusUncleared)
	f.pay2 = row(f.checking, "2024-01-10", "-100.00", transaction.StatusUncleared)
	f.void = row(f.checking, "2024-01-12", "0.00", transaction.StatusVoid)
	f.reconciled = row(f.checking, "2023-12-20", "-30.00", transaction.StatusReconciled)
	f.late = row(f.checking, "2024-02-05", "-7.00", transaction.StatusUncleared)
	f.savingsRow = row(f.savings, "2024-01-06", "20.00", transaction.StatusUncleared)

	res, err := svc.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: f.checking.ID,
		ToAccountID:   f.savings.ID,
		Date:          types.MustParseDate("2024-01-15"),
		Amount:        types.MustNewMoney("200.00"),
	})
	if err != nil {
		t.Fatalf("create transfer: %v", err)
	}
	f.leg = res.From.RowID
	database.Close()
	return f
}

// TestReconcileMark_Flow runs a whole CLI reconciliation (HIGH-43): mark saves
// the cleared status, status and each mark report the running difference,
// unmark takes a row out, and finish reconciles the cleared rows only and
// leaves the uncleared rows uncleared. Before the fix `mark` wrote nothing and
// `finish` reconciled every row on or before the statement date.
func TestReconcileMark_Flow(t *testing.T) {
	f := newMarkFlowFile(t)

	// 1000 − 30 (reconciled) − 50 − 100 − 200 (the transfer leg) = 620.
	if _, err := runReconcile(t, f.path, "start", "--account", "Checking",
		"--statement-date", "2024-01-31", "--statement-balance", "620.00"); err != nil {
		t.Fatalf("reconcile start: %v", err)
	}

	out, err := runReconcile(t, f.path, "status", "--account", "Checking")
	if err != nil {
		t.Fatalf("reconcile status: %v", err)
	}
	for _, want := range []string{"Cleared transactions:      0", "Cleared total:     $970.00", "Difference:        -$350.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("status: want %q in:\n%s", want, out)
		}
	}

	// The reconciled row is left as it is, and a row given twice counts once.
	out, err = runReconcile(t, f.path, "mark", f.pay1.String(), f.pay2.String(), f.leg.String(),
		f.reconciled.String(), f.pay1.String(), f.reconciled.String())
	if err != nil {
		t.Fatalf("reconcile mark: %v", err)
	}
	for _, want := range []string{"Marked 3 transaction(s) cleared", "Already reconciled: 1 (left as is)",
		"Cleared total:      $620.00", "Current difference: $0.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("mark: want %q in:\n%s", want, out)
		}
	}
	got := readStatuses(t, f.path, f.pay1, f.pay2, f.leg, f.reconciled)
	for _, id := range []types.ID{f.pay1, f.pay2, f.leg} {
		if got[id] != transaction.StatusCleared {
			t.Errorf("after mark: row %s is %s, want cleared", id, got[id])
		}
	}

	// A second mark changes nothing and says so.
	out, err = runReconcile(t, f.path, "mark", f.pay1.String())
	if err != nil {
		t.Fatalf("reconcile mark again: %v", err)
	}
	if !strings.Contains(out, "Marked 0 transaction(s) cleared") || !strings.Contains(out, "Already cleared:    1 (no change)") {
		t.Errorf("mark again: output:\n%s", out)
	}

	out, err = runReconcile(t, f.path, "unmark", f.pay2.String())
	if err != nil {
		t.Fatalf("reconcile unmark: %v", err)
	}
	for _, want := range []string{"Set 1 transaction(s) back to uncleared", "Current difference: -$100.00"} {
		if !strings.Contains(out, want) {
			t.Errorf("unmark: want %q in:\n%s", want, out)
		}
	}

	// The difference is not zero: finish refuses and writes nothing.
	if _, err := runReconcile(t, f.path, "finish", "--account", "Checking"); err == nil ||
		!strings.Contains(err.Error(), "Difference: -$100.00") {
		t.Fatalf("finish with a difference: err = %v, want a Difference refusal", err)
	}
	if s := readStatuses(t, f.path, f.pay1)[f.pay1]; s != transaction.StatusCleared {
		t.Fatalf("refused finish changed row %s to %s", f.pay1, s)
	}

	out, err = runReconcile(t, f.path, "finish", "--account", "Checking", "--force")
	if err != nil {
		t.Fatalf("reconcile finish --force: %v", err)
	}
	if !strings.Contains(out, "Transactions reconciled: 2") {
		t.Errorf("finish: output:\n%s", out)
	}
	got = readStatuses(t, f.path, f.pay1, f.pay2, f.leg, f.late, f.savingsRow)
	want := map[types.ID]transaction.Status{
		f.pay1:       transaction.StatusReconciled,
		f.leg:        transaction.StatusReconciled,
		f.pay2:       transaction.StatusUncleared,
		f.late:       transaction.StatusUncleared,
		f.savingsRow: transaction.StatusUncleared,
	}
	for id, w := range want {
		if got[id] != w {
			t.Errorf("after finish: row %s is %s, want %s", id, got[id], w)
		}
	}
}

// TestReconcileMark_Refusals gives `reconcile mark` and `unmark` each row that
// they must refuse. A refusal names the row and writes nothing, also for the
// rows before it in the list.
func TestReconcileMark_Refusals(t *testing.T) {
	f := newMarkFlowFile(t)
	if _, err := runReconcile(t, f.path, "start", "--account", "Checking",
		"--statement-date", "2024-01-31", "--statement-balance", "620.00"); err != nil {
		t.Fatalf("reconcile start: %v", err)
	}

	cases := []struct {
		name string
		verb string
		bad  types.ID
		want string
	}{
		{"void row", "mark", f.void, "is void"},
		{"after the statement date", "mark", f.late, "after the statement date"},
		{"other account", "mark", f.savingsRow, "is not in account"},
		{"not on file", "mark", types.NewID(), "not found"},
		{"reconciled row", "unmark", f.reconciled, "is reconciled"},
		{"void row", "unmark", f.void, "is void"},
	}
	for _, tc := range cases {
		t.Run(tc.verb+" "+tc.name, func(t *testing.T) {
			_, err := runReconcile(t, f.path, tc.verb, f.pay1.String(), tc.bad.String())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("%s: err = %v, want %q", tc.verb, err, tc.want)
			}
			if s := readStatuses(t, f.path, f.pay1)[f.pay1]; s != transaction.StatusUncleared {
				t.Errorf("refused %s wrote row %s: status %s", tc.verb, f.pay1, s)
			}
		})
	}
}

// TestReconcileMark_ClosedAccountRefused: a session cannot mark the rows of an
// account that was closed after it started.
func TestReconcileMark_ClosedAccountRefused(t *testing.T) {
	f := newMarkFlowFile(t)
	if _, err := runReconcile(t, f.path, "start", "--account", "Checking",
		"--statement-date", "2024-01-31", "--statement-balance", "620.00"); err != nil {
		t.Fatalf("reconcile start: %v", err)
	}
	database, err := db.Open(t.Context(), f.path)
	if err != nil {
		t.Fatal(err)
	}
	f.checking.Active = false
	if err := account.NewRepository(database).Update(t.Context(), f.checking); err != nil {
		t.Fatal(err)
	}
	database.Close()

	if _, err := runReconcile(t, f.path, "mark", f.pay1.String()); err == nil || !strings.Contains(err.Error(), "closed") {
		t.Fatalf("mark on a closed account: err = %v, want a closed-account refusal", err)
	}
	if s := readStatuses(t, f.path, f.pay1)[f.pay1]; s != transaction.StatusUncleared {
		t.Errorf("refused mark wrote row %s: status %s", f.pay1, s)
	}
}

// TestReconcileUnmark_NoActiveSession: unmark needs a session, as mark does.
func TestReconcileUnmark_NoActiveSession(t *testing.T) {
	f := newMarkFlowFile(t)
	_, err := runReconcile(t, f.path, "unmark", f.pay1.String())
	if err == nil || !strings.Contains(err.Error(), "no active reconciliation session for Checking") {
		t.Fatalf("unmark with no session: err = %v", err)
	}
}

func TestReconcileCmd_HelpListsUnmark(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"reconcile", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(reconcile --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "unmark") {
		t.Errorf("expected `reconcile --help` to list `unmark`; got:\n%s", stdout.String())
	}
}

// TestReconcileMark_MissingIDMessage: an ID that is not on file gives one
// message, "transaction <id> not found", whether it is the first ID (which
// names the account) or a later one, for mark and unmark (PR #237 review).
// The later one gave the service's "transaction not found: <id>".
func TestReconcileMark_MissingIDMessage(t *testing.T) {
	f := newMarkFlowFile(t)
	if _, err := runReconcile(t, f.path, "start", "--account", "Checking",
		"--statement-date", "2024-01-31", "--statement-balance", "620.00"); err != nil {
		t.Fatalf("reconcile start: %v", err)
	}
	missing := "01a29930-0000-7000-8000-000000000000"
	for _, verb := range []string{"mark", "unmark"} {
		for _, args := range [][]string{
			{missing, f.pay1.String()},
			{f.pay1.String(), missing},
		} {
			_, err := runReconcile(t, f.path, append([]string{verb}, args...)...)
			if want := "transaction " + missing + " not found"; err == nil || err.Error() != want {
				t.Errorf("%s %v: err = %v, want %q", verb, args, err, want)
			}
		}
	}
	if s := readStatuses(t, f.path, f.pay1)[f.pay1]; s != transaction.StatusUncleared {
		t.Errorf("a refused mark wrote row %s: status %s", f.pay1, s)
	}
}
