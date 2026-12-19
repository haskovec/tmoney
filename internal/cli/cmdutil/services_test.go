package cmdutil

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// captureStderr runs fn with os.Stderr redirected and returns what it wrote.
func captureStderr(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = orig }()
	fn()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// A failed open-time repair is printed, and the command still gets its
// services: failing here would lock the user out of the repair tools.
func TestOpenServices_WarnsOnRepairFailureAndContinues(t *testing.T) {
	path := clitest.DamagedHealFile(t)

	var openErr error
	stderr := captureStderr(t, func() {
		database, svc, err := OpenServices(path)
		openErr = err
		if err == nil {
			if svc == nil {
				t.Error("OpenServices returned no services")
			}
			_ = database.Close()
		}
	})

	if openErr != nil {
		t.Fatalf("OpenServices() error = %v, want the repair failure shown, not returned", openErr)
	}
	if !strings.Contains(stderr, "warning: startup repair failed") || !strings.Contains(stderr, `account "Broken Brokerage"`) {
		t.Errorf("stderr = %q, want a startup repair warning that names the broken account", stderr)
	}
}

// captureStdout runs fn with os.Stdout redirected and returns what it wrote.
func captureStdout(t *testing.T, fn func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = orig }()
	fn()
	_ = w.Close()
	out, _ := io.ReadAll(r)
	return string(out)
}

// A schedule that fails does not stop the auto-post of the open (HIGH-26):
// the schedule due after it still posts. The command prints the count of what
// posted AND the warning that names the failed schedule. Before, it printed
// the warning alone, and the schedule after the failed one did not post.
func TestOpenServices_AutoPostPartialFailurePrintsBoth(t *testing.T) {
	database, path := dbtest.NewFile(t, "autopost.tdb")
	acct := account.NewAccount("Cedar Checking", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := account.NewRepository(database).Create(acct); err != nil {
		t.Fatal(err)
	}
	groceries := category.NewCategory("Groceries", category.TypeExpense)
	if err := category.NewRepository(database).Create(groceries); err != nil {
		t.Fatal(err)
	}
	// Fails: a split schedule whose lines do not add up to its amount, saved
	// past the check of the service, as a schedule saved before the check.
	repo := scheduled.NewRepository(database)
	broken := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today().AddDays(-10), types.MustNewMoney("-50.00"))
	broken.Splits = scheduled.SplitCollection{
		scheduled.NewCategorizedSplit(broken.ID, groceries.ID, types.MustNewMoney("-20.00")),
		scheduled.NewCategorizedSplit(broken.ID, groceries.ID, types.MustNewMoney("-20.00")),
	}
	// Posts: due after the failed one.
	rent := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-12.34"))
	for _, st := range []*scheduled.Transaction{broken, rent} {
		st.SetOccurrences(1)
		st.SetAutoPost(true)
		if err := repo.Create(st); err != nil {
			t.Fatal(err)
		}
		for _, line := range st.Splits {
			if err := repo.SplitRepo().Create(line); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	var stderr string
	stdout := captureStdout(t, func() {
		stderr = captureStderr(t, func() {
			opened, _, err := OpenServices(path)
			if err != nil {
				t.Errorf("OpenServices() error = %v", err)
				return
			}
			rows, err := transaction.NewRepository(opened).ListByAccount(acct.ID)
			if err != nil || len(rows) != 1 || !rows[0].Amount.Equal(types.MustNewMoney("-12.34")) {
				t.Errorf("Cedar Checking holds %d rows (error %v), want the row of the schedule that posted", len(rows), err)
			}
			_ = opened.Close()
		})
	})

	if !strings.Contains(stdout, "Auto-posted 1 scheduled transaction(s)") {
		t.Errorf("stdout = %q, want the count of what posted", stdout)
	}
	if !strings.Contains(stderr, "warning: auto-post of scheduled transactions failed: schedule "+broken.ID.String()) {
		t.Errorf("stderr = %q, want the warning that names schedule %s", stderr, broken.ID)
	}
	if strings.Contains(stderr, rent.ID.String()) {
		t.Errorf("stderr = %q names the schedule that posted", stderr)
	}
}
