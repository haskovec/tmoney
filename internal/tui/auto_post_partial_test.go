package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// TestAutoPostOnFileOpen_PartialFailure: a schedule that fails does not stop
// the auto-post of the open (HIGH-26). The schedule due after it still posts,
// and the TUI must show the error AND keep the undo step of the post. Before,
// the error alone came back: the posted row was not announced, and no undo
// removed it.
//
// The command gives two messages: the summary, tagged with its file (it
// pushes the undo step onto that file's stack), and the error, not tagged, as
// the failure of a write is not (see fileOf).
func TestAutoPostOnFileOpen_PartialFailure(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	acct := account.NewAccount("Cedar Checking", account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	groceries := category.NewCategory("Groceries", category.TypeExpense)
	if err := category.NewRepository(a.db).Create(t.Context(), groceries); err != nil {
		t.Fatal(err)
	}

	// Fails: a split schedule whose lines do not add up to its amount, saved
	// past the check of the service, as a schedule saved before the check.
	broken := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today().AddDays(-10), types.MustNewMoney("-50.00"))
	broken.Splits = scheduled.SplitCollection{
		scheduled.NewCategorizedSplit(broken.ID, groceries.ID, types.MustNewMoney("-20.00")),
		scheduled.NewCategorizedSplit(broken.ID, groceries.ID, types.MustNewMoney("-20.00")),
	}
	broken.SetOccurrences(1)
	broken.SetAutoPost(true)
	repo := scheduled.NewRepository(a.db)
	if err := repo.Create(t.Context(), broken); err != nil {
		t.Fatal(err)
	}
	for _, line := range broken.Splits {
		if err := repo.SplitRepo().Create(t.Context(), line); err != nil {
			t.Fatal(err)
		}
	}
	// Posts: due after the failed one.
	rent := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-12.34"))
	rent.SetOccurrences(1)
	rent.SetAutoPost(true)
	if err := a.services.Scheduled.Create(t.Context(), rent); err != nil {
		t.Fatal(err)
	}

	batch, ok := a.autoPostOnFileOpen()().(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("the auto-post gave %#v, want a batch of the summary and the error", batch)
	}
	var completed *autoPostCompletedMsg
	var failed *errMsg
	for _, cmd := range batch {
		switch m := cmd().(type) {
		case autoPostCompletedMsg:
			completed = &m
		case errMsg:
			failed = &m
		default:
			t.Fatalf("unexpected message %#v", m)
		}
	}
	if completed == nil || failed == nil {
		t.Fatalf("summary %v, error %v: want both", completed, failed)
	}
	if completed.loadedFrom() != a.db {
		t.Error("the summary is not tagged with its file")
	}
	if failed.loadedFrom() != nil {
		t.Error("the error is tagged with a file: it would not show after a switch")
	}

	a.Update(*completed)
	a.Update(*failed)

	if a.err == nil || !strings.Contains(a.err.Error(), broken.ID.String()) || strings.Contains(a.err.Error(), rent.ID.String()) {
		t.Errorf("a.err = %v, want the error of schedule %s only", a.err, broken.ID)
	}
	if rendered := a.statusbar.Render(widget.NewStyles(), 120); !strings.Contains(rendered, "Auto-posted 1") {
		t.Errorf("status bar = %q, want the auto-post notice", rendered)
	}

	txns := transaction.NewRepository(a.db)
	rows, err := txns.ListByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || !rows[0].Amount.Equal(types.MustNewMoney("-12.34")) {
		t.Fatalf("Cedar Checking holds %d rows, want the one row of the schedule that posted", len(rows))
	}

	// The undo step of the post removes the row and rewinds its schedule.
	if !a.undoManager.CanUndo() {
		t.Fatal("no undo step for the schedule that posted")
	}
	if _, err := a.undoManager.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	rows, err = txns.ListByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 0 {
		t.Errorf("after the undo Cedar Checking holds %d rows, want 0", len(rows))
	}
	after, err := a.services.Scheduled.GetByID(t.Context(), rent.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.NextDate.Equal(rent.NextDate) || after.IsCompleted() {
		t.Errorf("after the undo the schedule is due %s (completed %v), want %s", after.NextDate, after.IsCompleted(), rent.NextDate)
	}
}

// TestAutoPostOnFileOpen_FailureWithNoSummary: a failure to list the due
// schedules writes nothing and gives no summary, so the command gives the
// error alone, as before.
func TestAutoPostOnFileOpen_FailureWithNoSummary(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	cmd := a.autoPostOnFileOpen()
	if err := a.db.Close(); err != nil {
		t.Fatal(err)
	}
	msg, ok := cmd().(errMsg)
	if !ok {
		t.Fatalf("the auto-post on a closed file gave %#v, want an errMsg", msg)
	}
	if !strings.Contains(msg.err.Error(), "failed to list auto-post due transactions") || msg.loadedFrom() != nil {
		t.Errorf("errMsg = %v (file %v), want the untagged list failure", msg.err, msg.loadedFrom())
	}
}
