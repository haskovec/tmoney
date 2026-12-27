package cmdutil

import (
	"bytes"
	"context"
	"errors"
	"io"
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

// A failed open-time repair is printed, and the command still gets its
// services: failing here would lock the user out of the repair tools.
func TestOpen_WarnsOnRepairFailureAndContinues(t *testing.T) {
	for _, form := range []struct {
		name string
		open func(context.Context, string, io.Writer) (*db.DB, *app.Services, error)
	}{{"read", OpenForRead}, {"write", OpenForWrite}} {
		t.Run(form.name, func(t *testing.T) {
			path := clitest.DamagedHealFile(t)
			var stderr bytes.Buffer
			database, svc, err := form.open(t.Context(), path, &stderr)
			if err != nil {
				t.Fatalf("open: error = %v, want the repair failure shown, not returned", err)
			}
			if svc == nil {
				t.Error("the open returned no services")
			}
			_ = database.Close()
			if !strings.Contains(stderr.String(), "warning: startup repair failed") || !strings.Contains(stderr.String(), `account "Broken Brokerage"`) {
				t.Errorf("stderr = %q, want a startup repair warning that names the broken account", stderr.String())
			}
		})
	}
}

// A schedule that fails does not stop the auto-post of the open (HIGH-26):
// the schedule due after it still posts. The command prints the count of what
// posted AND the warning that names the failed schedule. Before, it printed
// the warning alone, and the schedule after the failed one did not post.
func TestOpenForWrite_AutoPostPartialFailurePrintsBoth(t *testing.T) {
	database, path := dbtest.NewFile(t, "autopost.tdb")
	acct := account.NewAccount("Cedar Checking", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	groceries := category.NewCategory("Groceries", category.TypeExpense)
	if err := category.NewRepository(database).Create(t.Context(), groceries); err != nil {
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
		if err := repo.Create(t.Context(), st); err != nil {
			t.Fatal(err)
		}
		for _, line := range st.Splits {
			if err := repo.SplitRepo().Create(t.Context(), line); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	var errOut bytes.Buffer
	opened, _, err := OpenForWrite(t.Context(), path, &errOut)
	if err != nil {
		t.Fatalf("OpenForWrite() error = %v", err)
	}
	rows, err := transaction.NewRepository(opened).ListByAccount(t.Context(), acct.ID)
	if err != nil || len(rows) != 1 || !rows[0].Amount.Equal(types.MustNewMoney("-12.34")) {
		t.Errorf("Cedar Checking holds %d rows (error %v), want the row of the schedule that posted", len(rows), err)
	}
	_ = opened.Close()

	stderr := errOut.String()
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
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	rent := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-12.34"))
	rent.SetAutoPost(true)
	if err := scheduled.NewRepository(database).Create(t.Context(), rent); err != nil {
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
	var stderr bytes.Buffer
	database, svc, err := OpenForRead(t.Context(), path, &stderr)
	if err != nil {
		t.Fatalf("OpenForRead() error = %v", err)
	}
	_ = database.Close()
	if want := "1 schedule is due to auto-post\n"; stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}

	stderr.Reset()
	NoticeAutoPostDue(t.Context(), svc, &stderr) // the database is closed
	if want := "warning: check for schedules due to auto-post failed: "; !strings.HasPrefix(stderr.String(), want) {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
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

	var stderr bytes.Buffer
	opened, _, err := OpenForWrite(t.Context(), path, &stderr)
	if err != nil {
		t.Fatalf("OpenForWrite() error = %v", err)
	}
	BackupAutoPosted(path+".other", &stderr) // the end of another command
	if len(tried) != 0 {
		t.Error("the end of a command on another file made the backup")
	}
	_ = opened.Close()
	BackupAutoPosted(path, &stderr)
	BackupAutoPosted(path, &stderr)

	if len(tried) != 1 || tried[0] != path {
		t.Errorf("backups tried = %q, want one of %q", tried, path)
	}
	want := "Auto-posted 1 scheduled transaction(s)\nwarning: auto-backup failed: fictional: the disk is full\n"
	if stderr.String() != want {
		t.Errorf("stderr = %q, want %q", stderr.String(), want)
	}
}
