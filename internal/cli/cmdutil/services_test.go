package cmdutil

import (
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/db"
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
func TestOpen_WarnsOnRepairFailureAndContinues(t *testing.T) {
	for _, form := range []struct {
		name string
		open func(string) (*db.DB, *app.Services, error)
	}{{"read", OpenForRead}, {"write", OpenForWrite}} {
		t.Run(form.name, func(t *testing.T) {
			path := clitest.DamagedHealFile(t)
			stderr := captureStderr(t, func() {
				database, svc, err := form.open(path)
				if err != nil {
					t.Errorf("open: error = %v, want the repair failure shown, not returned", err)
					return
				}
				if svc == nil {
					t.Error("the open returned no services")
				}
				_ = database.Close()
			})
			if !strings.Contains(stderr, "warning: startup repair failed") || !strings.Contains(stderr, `account "Broken Brokerage"`) {
				t.Errorf("stderr = %q, want a startup repair warning that names the broken account", stderr)
			}
		})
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
func TestOpenForWrite_AutoPostPartialFailurePrintsBoth(t *testing.T) {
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
			opened, _, err := OpenForWrite(path)
			if err != nil {
				t.Errorf("OpenForWrite() error = %v", err)
				return
			}
			rows, err := transaction.NewRepository(opened).ListByAccount(acct.ID)
			if err != nil || len(rows) != 1 || !rows[0].Amount.Equal(types.MustNewMoney("-12.34")) {
				t.Errorf("Cedar Checking holds %d rows (error %v), want the row of the schedule that posted", len(rows), err)
			}
			_ = opened.Close()
		})
	})

	if stdout != "" {
		t.Errorf("stdout = %q, want nothing: it is for the output of the command", stdout)
	}
	if !strings.Contains(stderr, "Auto-posted 1 scheduled transaction(s)") {
		t.Errorf("stderr = %q, want the count of what posted", stderr)
	}
	if !strings.Contains(stderr, "warning: auto-post of scheduled transactions failed: schedule "+broken.ID.String()) {
		t.Errorf("stderr = %q, want the warning that names schedule %s", stderr, broken.ID)
	}
	if strings.Contains(stderr, rent.ID.String()) {
		t.Errorf("stderr = %q names the schedule that posted", stderr)
	}
}

// oneDueFile makes a file with one schedule that is due to auto-post.
func oneDueFile(t *testing.T) string {
	t.Helper()
	database, path := dbtest.NewFile(t, "posted.tdb")
	acct := account.NewAccount("Cedar Checking", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := account.NewRepository(database).Create(acct); err != nil {
		t.Fatal(err)
	}
	rent := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-12.34"))
	rent.SetAutoPost(true)
	if err := scheduled.NewRepository(database).Create(rent); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

// The notice of a read counts one schedule in the singular. When the count
// fails, it is a warning.
func TestNoticeAutoPostDue_OneAndFailure(t *testing.T) {
	path := oneDueFile(t)
	var svc *app.Services
	stderr := captureStderr(t, func() {
		database, opened, err := OpenForRead(path)
		if err != nil {
			t.Errorf("OpenForRead() error = %v", err)
			return
		}
		svc = opened
		_ = database.Close()
	})
	if want := "1 schedule is due to auto-post\n"; stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
	if svc == nil {
		return
	}

	stderr = captureStderr(t, func() { NoticeAutoPostDue(svc) }) // the database is closed
	if want := "warning: check for schedules due to auto-post failed: "; !strings.HasPrefix(stderr, want) {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}

// The backup that a command gets at its end because its open auto-posted runs
// one time, for its own file only, and its failure is a warning.
func TestBackupAutoPosted_OnceAndOnlyWarns(t *testing.T) {
	path := oneDueFile(t)
	var tried []string
	stubCreateAutoBackup(t, func(p string) (string, error) {
		tried = append(tried, p)
		return "", errors.New("fictional: the disk is full")
	})

	stderr := captureStderr(t, func() {
		opened, _, err := OpenForWrite(path)
		if err != nil {
			t.Errorf("OpenForWrite() error = %v", err)
			return
		}
		BackupAutoPosted(path + ".other") // the end of another command
		if len(tried) != 0 {
			t.Error("the end of a command on another file made the backup")
		}
		_ = opened.Close()
		BackupAutoPosted(path)
		BackupAutoPosted(path)
	})

	if len(tried) != 1 || tried[0] != path {
		t.Errorf("backups tried = %q, want one of %q", tried, path)
	}
	want := "Auto-posted 1 scheduled transaction(s)\nwarning: auto-backup failed: fictional: the disk is full\n"
	if stderr != want {
		t.Errorf("stderr = %q, want %q", stderr, want)
	}
}
