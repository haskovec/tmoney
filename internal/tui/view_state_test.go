package tui

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// noteTexts are the texts of the queued notifications, in order.
func noteTexts(a *App) string {
	var texts []string
	for _, n := range a.statusbar.Notifications() {
		texts = append(texts, n.Text)
	}
	return strings.Join(texts, " | ")
}

// TestDueCount_ReplacesOnlyItsOwnNote: a due count that lands leaves the other
// notifications. Before, it cleared them all, so the count of the auto-posted
// schedules went as soon as the reload that follows it landed.
func TestDueCount_ReplacesOnlyItsOwnNote(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	a.Update(scheduledDueCountMsg{count: 3})
	a.applyAutoPostResult(&scheduled.AutoPostSummary{PostedCount: 2})

	for _, step := range []struct {
		count int
		want  string
	}{
		{1, "Auto-posted 2 scheduled transaction(s) | 1 scheduled due"},
		{4, "Auto-posted 2 scheduled transaction(s) | 4 scheduled due"},
		{0, "Auto-posted 2 scheduled transaction(s)"},
		{0, "Auto-posted 2 scheduled transaction(s)"},
	} {
		a.Update(scheduledDueCountMsg{count: step.count})
		if got := noteTexts(a); got != step.want {
			t.Errorf("after a count of %d the notes are %q, want %q", step.count, got, step.want)
		}
	}
}

// TestFileSwitch_ClearsTheNotesOfTheLastFile: the notes tell of the file that
// closed. The note that a dialog closed comes with the switch, so it stays
// when the due count of the new file lands.
func TestFileSwitch_ClearsTheNotesOfTheLastFile(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	a.applyScheduledDueCount(3)
	a.statusbar.AddNotification("Transfer saved", widget.NotificationInfo)
	a.priceImportDialog = visibleDialog("Price Import")

	a.switchDatabase(dbtest.New(t))
	a.Update(scheduledDueCountMsg{count: 0})

	if got := noteTexts(a); got != switchClosedADialog {
		t.Errorf("after the switch the notes are %q, want %q", got, switchClosedADialog)
	}
}

// TestRestore_KeepsItsNoteWhenTheFileOpensAgain: the note that names the
// safety backup outlasts the open of the restored file and its due count. The
// notes of the rows before go, and so does the note of the refused keys.
func TestRestore_KeepsItsNoteWhenTheFileOpensAgain(t *testing.T) {
	a, _ := restoreGuardApp(t)
	a.applyScheduledDueCount(3)
	a.statusbar.AddNotification("Transfer saved", widget.NotificationInfo)
	restored := confirmRestore(t, a)()

	_, reopen := a.Update(restored)
	for range 5 {
		pressRune(a, 'n')
	}
	if got := noteTexts(a); !strings.Contains(got, "Restored from backup") || strings.Count(got, restoreWait) != 1 {
		t.Errorf("while the file opens the notes are %q, want the restore and one wait", got)
	}
	runCmds(t, a, reopen, 4, true)

	got := noteTexts(a)
	if !strings.HasPrefix(got, "Restored from backup") || strings.Contains(got, "|") {
		t.Errorf("after the open the notes are %q, want only the restore", got)
	}
}

// TestFileSwitch_DuringARestoreClearsTheNotes: another file opens while the
// restore of the open file still runs. The notes are of the file that closed.
func TestFileSwitch_DuringARestoreClearsTheNotes(t *testing.T) {
	a, _ := restoreGuardApp(t)
	a.statusbar.AddNotification("Transfer saved", widget.NotificationInfo)
	confirmRestore(t, a)
	if a.restoring == nil {
		t.Fatal("setup: no restore runs")
	}
	other, _ := dbtest.NewFile(t, "fictional-other.tdb")
	a.switchDatabase(other)
	if noteSays(a, "Transfer saved") {
		t.Errorf("the notes of the other file are %q", noteTexts(a))
	}
}

// openReconFixture is a race fixture with the reconciled account selected.
func openReconFixture(t *testing.T) *raceFixture {
	t.Helper()
	f := newRaceFixture(t)
	f.app.sidebar.SetAccounts(f.checking[:])
	f.app.sidebar.SelectAccount(f.checking[0].ID)
	return f
}

// failReconciliationLoad lands the result of cmd, a load of the
// Reconciliation view, as a failure, and dismisses the error.
func failReconciliationLoad(t *testing.T, f *raceFixture, cmd tea.Cmd) {
	t.Helper()
	msg := cmd()
	if batch, ok := msg.(tea.BatchMsg); ok {
		msg = batch[0]() // the load; the other command clears the toast
	}
	loaded, ok := msg.(reconciliationLoadedMsg)
	if !ok {
		t.Fatalf("the load gave %T (%v)", msg, msg)
	}
	f.app.Update(errMsg{err: errors.New("fictional read failure"), fileOf: loaded.fileOf, load: loaded.loadOf})
	if f.app.err == nil {
		t.Fatal("the failure of the load shows no error")
	}
	pressKey(f.app, escapeKey()) // dismisses the error
	if f.app.currentView != ViewReconciliation || f.app.err != nil {
		t.Fatalf("view %v, error %v after the error was dismissed", f.app.currentView, f.app.err)
	}
}

// startRecon lands the start of the session of f and returns its first load.
func startRecon(f *raceFixture) tea.Cmd {
	_, load := f.app.Update(reconciliationStartedMsg{session: f.session, account: f.checking[0], fileOf: f.app.fileOfOpen()})
	return load
}

// TestReconciliation_AFailedLoadCanBeTriedAgain: r loads the session again.
// Before, no key of the view did anything while it had no rows.
func TestReconciliation_AFailedLoadCanBeTriedAgain(t *testing.T) {
	for _, resume := range []bool{false, true} {
		f := openReconFixture(t)
		a := f.app
		load := startRecon(f)
		if resume {
			load = a.resumeReconciliation(resumeResolvedMsg{session: f.session, account: f.checking[0]})
		}
		failReconciliationLoad(t, f, load)
		if got := a.renderReconciliation(); !strings.Contains(got, "Could not load") || !strings.Contains(got, "r try again") {
			t.Errorf("resume %v: the view shows %q, want the failure and its keys", resume, got)
		}
		cmd := pressRune(a, 'r')
		if cmd == nil {
			t.Fatalf("resume %v: r made no load", resume)
		}
		if got := a.renderReconciliation(); strings.Contains(got, "try again") {
			t.Errorf("resume %v: the view offers a retry while it loads: %q", resume, got)
		}
		if pressRune(a, 'r') != nil {
			t.Errorf("resume %v: a second r made a second load", resume)
		}
		a.Update(cmd())
		if d := a.reconciliation.data; d == nil || d.session.ID != f.session.ID {
			t.Errorf("resume %v: the retry did not show the session (data %v, error %v)", resume, d, a.err)
		}
	}
}

// TestReconciliation_EscLeavesASessionThatIsNotLoaded: Esc goes back to the
// register from a load that failed or still runs. The session stays, and a
// load that lands later changes nothing.
func TestReconciliation_EscLeavesASessionThatIsNotLoaded(t *testing.T) {
	check := func(t *testing.T, f *raceFixture) {
		t.Helper()
		cmd := pressKey(f.app, escapeKey())
		if f.app.currentView != ViewRegister || !noteSays(f.app, "Cedar Fictional is not cancelled") {
			t.Errorf("Esc: view %v, notes %q", f.app.currentView, noteTexts(f.app))
		}
		if cmd == nil {
			t.Error("Esc did not load the register")
		}
		if s, err := f.app.services.Reconciliation.GetActiveSession(t.Context(), f.checking[0].ID); err != nil || s == nil {
			t.Errorf("the active session is %v (%v), want it kept", s, err)
		}
	}
	t.Run("failed", func(t *testing.T) {
		f := openReconFixture(t)
		failReconciliationLoad(t, f, startRecon(f))
		check(t, f)
	})
	t.Run("in flight", func(t *testing.T) {
		f := openReconFixture(t)
		load := startRecon(f)
		check(t, f)
		f.app.Update(load())
		if f.app.reconciliation.data != nil || f.app.currentView != ViewRegister {
			t.Error("the load that landed after Esc changed the view")
		}
	})
}

// TestTransferNames_OfAClosedAccount: a transfer still names its other account
// when that account is closed. Before, it read "Transfer".
func TestTransferNames_OfAClosedAccount(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	if _, err := a.services.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: f.checking[0].ID, ToAccountID: f.checking[1].ID,
		Date: types.MustParseDate("2024-03-01"), Amount: types.MustNewMoney("25"),
	}); err != nil {
		t.Fatal(err)
	}
	// Only an account with a balance of 0 can close.
	if _, err := a.services.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: f.checking[1].ID, ToAccountID: f.checking[0].ID,
		Date: types.MustParseDate("2024-03-02"), Amount: types.MustNewMoney("25"),
	}); err != nil {
		t.Fatal(err)
	}
	if err := a.services.Account.Close(t.Context(), f.checking[1].ID, types.MustParseDate("2024-04-01")); err != nil {
		t.Fatal(err)
	}
	const want = "Transfer: Juniper Fictional"

	a.Update(a.loadRegisterData(f.checking[0].ID)())
	if rows := a.register.data.transactions; len(rows) != 2 || !strings.Contains(strings.Join(a.register.formatRow(rows[0]), " "), want) {
		t.Errorf("the register does not name the closed account in %d rows", len(rows))
	}
	a.Update(a.openReconciliation(f.session, f.checking[0])())
	if rows := a.reconciliation.data.candidates; len(rows) != 2 || !strings.Contains(strings.Join(a.formatReconciliationRow(rows[0]), " "), want) {
		t.Errorf("the reconciliation does not name the closed account in %d rows", len(rows))
	}
}

// TestPortfolio_RendersWithNoValuation: the holdings and the lots of a
// portfolio with no valuation draw with no panic, and no key selects a holding.
func TestPortfolio_RendersWithNoValuation(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	a.portfolio.data = &portfolioViewData{account: f.invest}
	a.portfolio.holdingsTable = widget.NewTable(nil)
	a.switchView(ViewPortfolio)

	for _, mode := range []portfolioViewMode{portfolioViewHoldings, portfolioViewLots} {
		a.portfolio.mode = mode
		if got := a.portfolio.render(a.styles, 30); !strings.Contains(got, "PORTFOLIO") {
			t.Errorf("mode %v: render = %q", mode, got)
		}
	}
	a.portfolio.mode = portfolioViewHoldings
	pressKey(a, enterKey())
	if a.portfolio.mode != portfolioViewHoldings {
		t.Error("Enter opened the lots of a portfolio with no holdings")
	}
}

// importFixture runs the TUI price import of csv, with FICT in EUR only and
// DUAL in EUR and USD.
func importFixture(t *testing.T, csv string) (*App, map[string]*security.Security, tea.Msg) {
	t.Helper()
	a := NewApp(dbtest.New(t), nil)
	secs := map[string]*security.Security{}
	for _, s := range [][2]string{{"FICT", "EUR"}, {"DUAL", "EUR"}, {"DUAL", "USD"}} {
		sec := security.NewSecurity(s[0], "Fictional "+s[0]+" "+s[1], security.TypeETF)
		sec.Currency = s[1]
		if err := a.services.Security.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		secs[s[0]+" "+s[1]] = sec
	}
	path := filepath.Join(t.TempDir(), "prices.csv")
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	return a, secs, a.importPrices(path, false)()
}

func TestPriceImport_FindsTheSecurityInItsCurrency(t *testing.T) {
	_, secs, msg := importFixture(t, "Date,Ticker,Price,Currency\n2024-03-01,FICT,20,\n2024-03-01,DUAL,30,usd\n")
	got, ok := msg.(priceImportedMsg)
	if !ok || got.imported != 2 {
		t.Fatalf("the import gave %#v, want 2 prices", msg)
	}
	if got.securityIDs[0] != secs["FICT EUR"].ID || got.securityIDs[1] != secs["DUAL USD"].ID {
		t.Errorf("the prices went to %v", got.securityIDs)
	}
}

// TestPriceImport_RefusesATickerItWouldHaveToGuess: nothing is imported, and
// the error gives the line and the reason of each bad row.
func TestPriceImport_RefusesATickerItWouldHaveToGuess(t *testing.T) {
	a, _, msg := importFixture(t, "Date,Ticker,Price,Currency\n2024-03-01,FICT,20,\n2024-03-01,DUAL,30,\n"+
		"2024-03-01,FICT,20,USD\n2024-03-01,NONE,1,\n2024-03-02,NONE,1,\n2024-03-03,NONE,1,\n2024-03-04,NONE,1,\n")
	failed, ok := msg.(errMsg)
	if !ok {
		t.Fatalf("the import gave %#v, want an error", msg)
	}
	for _, want := range []string{
		`line 3: ticker "DUAL" is on file in EUR and USD; give the currency in a Currency column`,
		`line 4: unknown ticker "FICT" in USD`, `line 5: unknown ticker "NONE"`, "and 1 more",
	} {
		if !strings.Contains(failed.err.Error(), want) {
			t.Errorf("the error %q does not say %q", failed.err, want)
		}
	}
	var stored int
	if err := a.db.Conn().QueryRowContext(t.Context(), "SELECT COUNT(*) FROM security_prices").Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d prices were stored (%v), want none", stored, err)
	}
}
