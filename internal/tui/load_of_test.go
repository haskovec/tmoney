package tui

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// raceFixture is a file with two checking accounts, two investment accounts
// (the first tracks lots), a security and a reconciliation session of the
// first checking account. All names are fictional.
type raceFixture struct {
	app      *App
	checking [2]*account.Account
	invest   *account.Account
	invest2  *account.Account
	sec      *security.Security
	session  *reconciliation.Session
}

// investment returns the first investment account for an even i and the
// second for an odd i.
func (f *raceFixture) investment(i int) *account.Account {
	if i%2 == 0 {
		return f.invest
	}
	return f.invest2
}

func newRaceFixture(t *testing.T) *raceFixture {
	t.Helper()
	a := NewApp(dbtest.New(t), &config.Config{})
	a.width, a.height = 120, 40
	f := &raceFixture{app: a}
	opened := types.MustParseDate("2020-01-01")
	for i, name := range []string{"Cedar Fictional", "Juniper Fictional"} {
		f.checking[i] = account.NewAccount(name, account.TypeChecking, "USD", types.ZeroMoney, opened)
		if err := a.services.Account.Create(t.Context(), f.checking[i]); err != nil {
			t.Fatal(err)
		}
	}
	f.invest = account.NewAccount("Aspen Fictional Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, opened)
	f.invest.TrackLots = true
	if err := a.services.Account.Create(t.Context(), f.invest); err != nil {
		t.Fatal(err)
	}
	f.invest2 = account.NewAccount("Spruce Fictional Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, opened)
	if err := a.services.Account.Create(t.Context(), f.invest2); err != nil {
		t.Fatal(err)
	}
	f.sec = security.NewSecurity("FICT", "Fictional Index Fund", security.TypeETF)
	if err := security.NewRepository(a.db).Create(t.Context(), f.sec); err != nil {
		t.Fatal(err)
	}
	session, err := a.services.Reconciliation.StartReconciliation(t.Context(), f.checking[0].ID, types.Today(), types.ZeroMoney)
	if err != nil {
		t.Fatal(err)
	}
	f.session = session
	return f
}

// loadRace is one stream of loads of one view: load makes the i-th load (in
// Update, as the program does), and shown gives what the view shows. stamp,
// when set, gives the message of the i-th load a value of its own, for a view
// whose loads would otherwise show the same; between, when set, changes the
// file before the i-th load runs, for the same reason.
type loadRace struct {
	name    string
	setup   func(t *testing.T, f *raceFixture)
	load    func(f *raceFixture, i int) tea.Cmd
	stamp   func(msg tea.Msg, i int) tea.Msg
	between func(t *testing.T, f *raceFixture, i int)
	shown   func(a *App) any
	// of gives what the view shows for msg, when that can be read from the
	// message; nil when only shown can tell the results apart.
	of func(msg tea.Msg) any
}

func loadRaces() []loadRace {
	data := func(get func(a *App) any) func(*App) any { return get }
	return []loadRace{
		{
			name: "sidebar",
			load: func(f *raceFixture, _ int) tea.Cmd { return f.app.loadSidebarData() },
			between: func(t *testing.T, f *raceFixture, i int) {
				t.Helper()
				acct := account.NewAccount(fmt.Sprintf("Birch Fictional %d-%d", time.Now().UnixNano(), i),
					account.TypeChecking, "USD", types.ZeroMoney, types.MustParseDate("2020-01-01"))
				if err := f.app.services.Account.Create(t.Context(), acct); err != nil {
					t.Fatal(err)
				}
			},
			shown: func(a *App) any { return a.sidebar.ItemCount() },
		},
		{
			name:  "dashboard",
			load:  func(f *raceFixture, _ int) tea.Cmd { return f.app.dashboard.load(f.app.dashboardDeps()) },
			shown: data(func(a *App) any { return a.dashboard.data }),
			of:    func(m tea.Msg) any { return m.(dashboardLoadedMsg).data },
		},
		{
			name:  "register",
			load:  func(f *raceFixture, i int) tea.Cmd { return f.app.loadRegisterData(f.checking[i%2].ID) },
			shown: data(func(a *App) any { return a.register.data }),
			of:    func(m tea.Msg) any { return m.(registerLoadedMsg).data },
		},
		{
			name: "investment register",
			load: func(f *raceFixture, i int) tea.Cmd {
				return f.app.investmentRegister.load(f.app.investmentRegisterDeps(), f.investment(i).ID)
			},
			shown: data(func(a *App) any { return a.investmentRegister.data }),
			of:    func(m tea.Msg) any { return m.(investmentRegisterLoadedMsg).data },
		},
		{
			name: "portfolio",
			load: func(f *raceFixture, i int) tea.Cmd {
				return f.app.portfolio.load(f.app.portfolioDeps(), f.investment(i).ID)
			},
			shown: data(func(a *App) any { return a.portfolio.data }),
			of:    func(m tea.Msg) any { return m.(portfolioLoadedMsg).data },
		},
		{
			name: "lot detail",
			setup: func(t *testing.T, f *raceFixture) {
				t.Helper()
				f.app.Update(f.app.portfolio.load(f.app.portfolioDeps(), f.invest.ID)())
				f.app.portfolio.mode = portfolioViewLots
			},
			load: func(f *raceFixture, _ int) tea.Cmd {
				return f.app.portfolio.loadLotDetail(f.app.portfolioDeps(), f.invest.ID, types.NewID())
			},
			shown: func(a *App) any { return a.portfolio.data.lotSecurityID },
			of:    func(m tea.Msg) any { return m.(portfolioLotDetailMsg).securityID },
		},
		{
			name: "amortization",
			load: func(f *raceFixture, _ int) tea.Cmd {
				return f.app.amortization.load(f.app.amortizationDeps(), f.checking[0].ID)
			},
			shown: data(func(a *App) any { return a.amortization.data }),
			of:    func(m tea.Msg) any { return m.(amortizationLoadedMsg).data },
		},
		{
			name:  "scheduled",
			load:  func(f *raceFixture, _ int) tea.Cmd { return f.app.loadScheduledViewData() },
			shown: data(func(a *App) any { return a.scheduled.data }),
			of:    func(m tea.Msg) any { return m.(scheduledViewDataLoadedMsg).data },
		},
		{
			name: "scheduled due count",
			load: func(f *raceFixture, _ int) tea.Cmd { return f.app.loadScheduledDueCount() },
			stamp: func(m tea.Msg, i int) tea.Msg {
				msg := m.(scheduledDueCountMsg)
				msg.count = i + 2
				return msg
			},
			shown: func(a *App) any {
				for _, n := range a.statusbar.Notifications() {
					if strings.HasSuffix(n.Text, "scheduled due") {
						return n.Text
					}
				}
				return ""
			},
			of: func(m tea.Msg) any { return fmt.Sprintf("%d scheduled due", m.(scheduledDueCountMsg).count) },
		},
		{
			name: "reports",
			load: func(f *raceFixture, _ int) tea.Cmd {
				now := time.Now()
				return f.app.reports.load(f.app.reportsDeps(), reportTypeNetWorth, now.Year(), int(now.Month()), false)
			},
			shown: data(func(a *App) any { return a.reports.data }),
			of:    func(m tea.Msg) any { return m.(reportsViewDataLoadedMsg).data },
		},
		{
			name:  "securities",
			load:  func(f *raceFixture, _ int) tea.Cmd { return f.app.loadSecurityViewData() },
			shown: data(func(a *App) any { return a.securities.data }),
			of:    func(m tea.Msg) any { return m.(securityViewDataLoadedMsg).data },
		},
		{
			name:  "prices",
			load:  func(f *raceFixture, _ int) tea.Cmd { return f.app.prices.load(f.app.priceDeps()) },
			shown: data(func(a *App) any { return a.prices.data }),
			of:    func(m tea.Msg) any { return m.(priceViewDataLoadedMsg).data },
		},
		{
			name: "price chart",
			setup: func(t *testing.T, f *raceFixture) {
				t.Helper()
				f.app.Update(f.app.prices.load(f.app.priceDeps())())
			},
			load: func(f *raceFixture, _ int) tea.Cmd {
				return f.app.prices.fetchChartHistory(f.app.priceDeps(), types.NewID())
			},
			shown: func(a *App) any { return a.prices.data.chartDisplayedID },
			of:    func(m tea.Msg) any { return m.(priceChartHistoryLoadedMsg).secID },
		},
		{
			name:  "corporate actions",
			load:  func(f *raceFixture, _ int) tea.Cmd { return f.app.corporateActions.load(f.app.corporateActionDeps()) },
			shown: data(func(a *App) any { return a.corporateActions.data }),
			of:    func(m tea.Msg) any { return m.(corporateActionViewLoadedMsg).data },
		},
		{
			name: "reconciliation",
			load: func(f *raceFixture, _ int) tea.Cmd {
				return f.app.loadReconciliationData(f.session, f.checking[0])
			},
			shown: data(func(a *App) any { return a.reconciliation.data }),
			of:    func(m tea.Msg) any { return m.(reconciliationLoadedMsg).data },
		},
		{
			name: "reconciliation cleared total",
			setup: func(t *testing.T, f *raceFixture) {
				t.Helper()
				f.app.Update(f.app.loadReconciliationData(f.session, f.checking[0])())
			},
			load: func(f *raceFixture, _ int) tea.Cmd { return f.app.recalculateClearedTotal() },
			stamp: func(m tea.Msg, i int) tea.Msg {
				msg := m.(reconciliationClearedTotalMsg)
				msg.clearedTotal = types.NewMoneyFromInt(int64(i + 1))
				return msg
			},
			shown: func(a *App) any { return a.reconciliation.data.clearedTotal.String() },
			of:    func(m tea.Msg) any { return m.(reconciliationClearedTotalMsg).clearedTotal.String() },
		},
	}
}

// permutations returns every order of 0..n-1.
func permutations(n int) [][]int {
	if n == 0 {
		return [][]int{nil}
	}
	var out [][]int
	for _, p := range permutations(n - 1) {
		for at := 0; at <= len(p); at++ {
			q := append(append(append([]int{}, p[:at]...), n-1), p[at:]...)
			out = append(out, q)
		}
	}
	return out
}

// TestAnOlderLoadNeverReplacesTheNewest_Property: each load runs in its own
// goroutine, so the loads of one view that are in flight at once can come
// back in any order. Whatever the order, the view must end with the result of
// the load that was made last: before, the result that came back last won,
// so a reload made before a save, or the register of the account the user
// left, replaced the newer data. For each view, three loads are made, and
// their results come back in each of the 6 orders.
func TestAnOlderLoadNeverReplacesTheNewest_Property(t *testing.T) {
	const loads = 3
	for _, race := range loadRaces() {
		t.Run(race.name, func(t *testing.T) {
			f := newRaceFixture(t)
			if race.setup != nil {
				race.setup(t, f)
			}
			for _, order := range permutations(loads) {
				cmds := make([]tea.Cmd, loads)
				for i := range cmds {
					cmds[i] = race.load(f, i)
				}
				msgs := make([]tea.Msg, loads)
				for i, cmd := range cmds {
					if race.between != nil {
						race.between(t, f, i)
					}
					msgs[i] = cmd()
					if m, ok := msgs[i].(errMsg); ok {
						t.Fatalf("load %d failed: %v", i, m.err)
					}
					if race.stamp != nil {
						msgs[i] = race.stamp(msgs[i], i)
					}
				}
				var want any
				for _, i := range order {
					f.app.Update(msgs[i])
					if i == loads-1 {
						want = race.shown(f.app)
					}
				}
				if race.of != nil && want != race.of(msgs[loads-1]) {
					t.Errorf("order %v: the newest load did not show: the view shows %s", order, brief(want))
				}
				if got := race.shown(f.app); got != want {
					t.Errorf("order %v: an older load replaced the newest: the view shows %s, want %s", order, brief(got), brief(want))
				}
			}
		})
	}
}

// brief prints a pointer as its address, and any other value as it is.
func brief(v any) string {
	if v != nil && reflect.ValueOf(v).Kind() == reflect.Pointer {
		return fmt.Sprintf("%p", v)
	}
	return fmt.Sprint(v)
}

// deliver gives each message of cmd (and of a tea.Batch in it) to Update, and
// returns the commands that Update gave back.
func deliver(a *App, cmd tea.Cmd) []tea.Cmd {
	var out []tea.Cmd
	for _, msg := range runBatch(cmd) {
		if _, next := a.Update(msg); next != nil {
			out = append(out, next)
		}
	}
	return out
}

// notesWith returns the status-bar notifications that contain text.
func notesWith(a *App, text string) []string {
	var out []string
	for _, n := range a.statusbar.Notifications() {
		if strings.Contains(n.Text, text) {
			out = append(out, n.Text)
		}
	}
	return out
}

// TestAPriceRefreshOfTheOldFileShowsNoSummary: a refresh of A ended after a
// File > Open of B. B showed the summary of A's refresh and reloaded its own
// views. Now B shows nothing of it, but the refresh still ends: the "u" key
// works again and the "Updating prices…" note goes. A failure of the refresh
// still shows, as the failure of a write does.
func TestAPriceRefreshOfTheOldFileShowsNoSummary(t *testing.T) {
	for name, closed := range map[string]bool{"it succeeded": false, "it failed": true} {
		t.Run(name, func(t *testing.T) {
			first, _ := dbtest.NewFile(t, "fictional-a.tdb")
			a := NewApp(first, &config.Config{})
			closeAll(t, a)
			cmd := a.startPriceRefresh()
			if closed { // the refresh fails
				_ = first.CloseForGood()
			}
			msg := cmd() // it ends before the switch, which would cancel it
			switchTo(t, a, closedFile(t, "fictional-b.tdb"))
			a.currentView = ViewSecurities

			reloads := deliver(a, func() tea.Msg { return msg })
			if a.refreshingPrices {
				t.Error("the refresh of A ended, but the u key stays blocked")
			}
			if notes := notesWith(a, "Updating prices"); len(notes) != 0 {
				t.Errorf("the note of the refresh of A stays: %q", notes)
			}
			if notes := notesWith(a, "Prices:"); len(notes) != 0 {
				t.Errorf("B shows the summary of the refresh of A: %q", notes)
			}
			if len(reloads) != 0 {
				t.Error("the refresh of A reloaded a view of the next file")
			}
			if failed := a.err != nil; failed != closed {
				t.Errorf("a.err = %v; want the failure shown only when the refresh failed", a.err)
			}
		})
	}
}

// openCreateCategory opens the create-category sub-dialog over the
// transaction dialog, with name typed in it.
func openCreateCategory(a *App, name string) {
	a.createCat.open(originFrom(createCatSourceTxnDialog), name, "", nil, category.TypeExpense)
}

// categoryNamed reports whether the file of svc has a category named name.
func categoryNamed(t *testing.T, svc *category.Service, name string) int {
	t.Helper()
	cats, err := svc.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, c := range cats {
		if c.Name == name {
			n++
		}
	}
	return n
}

// TestANewCategoryOfTheOldFileGoesNowhere: the create-category sub-dialog of
// A was saved, and a File > Open of B ended before its message came back. The
// switch closed the sub-dialog and said that nothing changed, but the
// category went into B.
func TestANewCategoryOfTheOldFileGoesNowhere(t *testing.T) {
	first, _ := dbtest.NewFile(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	inA := a.services.Category
	openCreateCategory(a, "Fictional Hobbies")
	_, cmd := a.submitCreateCatDialog()
	if cmd == nil {
		t.Fatal("the sub-dialog did not submit")
	}
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))

	deliver(a, cmd)
	if n := categoryNamed(t, a.services.Category, "Fictional Hobbies"); n != 0 {
		t.Errorf("B has %d categories that the sub-dialog of A made", n)
	}
	if n := categoryNamed(t, inA, "Fictional Hobbies"); n != 0 {
		t.Errorf("A has %d new categories; the switch said that nothing changed", n)
	}
	if a.err != nil {
		t.Errorf("a.err = %v", a.err)
	}
}

// TestANewCategorySubmittedTwiceIsMadeOnce: Enter twice in the sub-dialog,
// before the first save came back, made the category twice, or showed the
// failure of the second save. The second request finds the sub-dialog closed
// and does nothing.
func TestANewCategorySubmittedTwiceIsMadeOnce(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	openCreateCategory(a, "Fictional Hobbies")
	_, first := a.submitCreateCatDialog()
	_, second := a.submitCreateCatDialog()
	if first == nil || second == nil {
		t.Fatal("the sub-dialog did not submit twice")
	}

	deliver(a, first)
	deliver(a, second)
	if n := categoryNamed(t, a.services.Category, "Fictional Hobbies"); n != 1 {
		t.Errorf("the file has %d categories named Fictional Hobbies, want 1", n)
	}
	if a.err != nil {
		t.Errorf("a.err = %v", a.err)
	}
}

// importIntoAWithAFailedRow previews, in the file of a, the import of two
// rows into a new checking account: the second row is dated before the
// account opens, so the import refuses it. It returns the confirm step's
// state, ready for runImportExecute.
func importIntoAWithAFailedRow(t *testing.T, a *App) *importDialogState {
	t.Helper()
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := a.services.Account.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "bank.csv")
	csv := "Date,Amount,Payee\n2024-03-01,-5.00,Fourth Coffee\n2023-12-31,-6.00,Fourth Coffee\n"
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	preview, ok := a.runImportPreview(importDialogState{
		step:              importStepOptions,
		filePath:          path,
		format:            imexport.FormatCSV,
		accountID:         acct.ID,
		accountName:       acct.Name,
		duplicateHandling: imexport.DuplicateHandlingNone,
	})().(importPreviewedMsg)
	if !ok {
		t.Fatal("the preview did not give importPreviewedMsg")
	}
	a.Update(preview)
	if a.importer.state == nil {
		t.Fatal("the preview did not open the confirm step")
	}
	return a.importer.state
}

// TestAnImportOfTheOldFileShowsOnlyItsFailures: an import into A ended after
// a File > Open of B. B showed "Imported: ..." and reloaded its views. Now B
// shows only the rows that failed, as the failure of a write shows after a
// switch.
func TestAnImportOfTheOldFileShowsOnlyItsFailures(t *testing.T) {
	first, _ := dbtest.NewFile(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	state := importIntoAWithAFailedRow(t, a)
	cmd := a.runImportExecute(state)
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))

	reloads := deliver(a, cmd)
	if notes := notesWith(a, "Imported"); len(notes) != 0 {
		t.Errorf("B shows the summary of the import into A: %q", notes)
	}
	if len(reloads) != 0 {
		t.Error("the import into A reloaded the views of B")
	}
	if a.err == nil || !strings.Contains(a.err.Error(), "row 3:") || !strings.Contains(a.err.Error(), "fictional-a.tdb") {
		t.Errorf("a.err = %v, want the refused row 3 of the import into A, naming fictional-a.tdb", a.err)
	}
}

// TestAnImportWithAFailedRowStillReportsItsRows: on its own file, an import
// with a failed row reports the rows that went in, as an alert, and shows the
// row that failed.
func TestAnImportWithAFailedRowStillReportsItsRows(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	state := importIntoAWithAFailedRow(t, a)

	reloads := deliver(a, a.runImportExecute(state))
	if notes := notesWith(a, "Imported: 1 created"); len(notes) != 1 {
		t.Errorf("notes = %v, want the summary once", a.statusbar.Notifications())
	}
	if len(reloads) == 0 {
		t.Error("the import did not reload the views")
	}
	if a.err == nil || !strings.Contains(a.err.Error(), "row 3:") {
		t.Errorf("a.err = %v, want the refused row 3", a.err)
	}
}

// TestALinkOfTransfersOfTheOldFileShowsNothing: Link Transfers of A ended
// after a File > Open of B, and B showed "Linked 0 transfer pairs" and
// reloaded its views.
func TestALinkOfTransfersOfTheOldFileShowsNothing(t *testing.T) {
	first, _ := dbtest.NewFile(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	cmd := a.runLinkTransfersExecute()
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))

	reloads := deliver(a, cmd)
	if notes := notesWith(a, "Linked"); len(notes) != 0 {
		t.Errorf("B shows the result of Link Transfers of A: %q", notes)
	}
	if len(reloads) != 0 {
		t.Error("Link Transfers of A reloaded the views of B")
	}
}

// TestALedgerMoveOfTheOldFileReloadsNothing: a ledger move of A ended after a
// File > Open of B. It kept the undo history of B, but it named its backup on
// the status bar of B and reloaded the views of B, as a save of B does.
func TestALedgerMoveOfTheOldFileReloadsNothing(t *testing.T) {
	first, _ := dbtest.NewFile(t, "first.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	cmd, _ := askLedgerMove(t, a)
	switchTo(t, a, closedFile(t, "second.tdb"))

	reloads := deliver(a, cmd)
	if notes := notesWith(a, "Backup created before the move"); len(notes) != 0 {
		t.Errorf("B shows the backup of the move of A: %q", notes)
	}
	if len(reloads) != 0 {
		t.Error("the move of A reloaded the views of B")
	}
}

// TestADoubleClickOfTheOldFileOpensNothing: a double click on an account of
// A, and a File > Open of B ends before its message comes back. It opened the
// register in B for the account of A, whose load then failed.
func TestADoubleClickOfTheOldFileOpensNothing(t *testing.T) {
	first, _ := dbtest.NewFile(t, "fictional-a.tdb")
	acct := newAccountIn(t, first)
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	a.Update(a.loadSidebarData()())
	var cmd tea.Cmd
	for y := range 10 {
		if idx := a.sidebar.HitTest(y); idx >= 0 {
			a.sidebar.SetCursor(idx)
			if c := a.sidebar.CursorAccount(); c != nil && c.ID == acct.ID {
				a.handleMouseSidebar(tea.MouseClickMsg{}, y)
				_, cmd = a.handleMouseSidebar(tea.MouseClickMsg{}, y)
				break
			}
		}
	}
	if cmd == nil {
		t.Fatal("the double click did not ask to open the account")
	}
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	view := a.currentView

	for _, next := range deliver(a, cmd) {
		deliver(a, next)
	}
	if a.currentView != view {
		t.Errorf("the view of B changed to %s", a.currentView)
	}
	if a.err != nil {
		t.Errorf("B shows an error of the account of A: %v", a.err)
	}
}

// TestLotsThatComeBackAfterTheHoldingsShowNothing: Enter on a holding asks
// for its lots, and a reload of the portfolio lands first: it shows the
// holdings again. The lots that came back after it took the focus from the
// holdings table and filled a table that was not on screen.
func TestLotsThatComeBackAfterTheHoldingsShowNothing(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	a.Update(a.portfolio.load(a.portfolioDeps(), f.invest.ID)())
	a.portfolio.mode = portfolioViewLots // as Enter on a holding does
	lots := a.portfolio.loadLotDetail(a.portfolioDeps(), f.invest.ID, f.sec.ID)
	a.Update(a.portfolio.load(a.portfolioDeps(), f.invest.ID)())

	deliver(a, lots)
	if a.portfolio.mode != portfolioViewHoldings {
		t.Errorf("mode = %v, want the holdings", a.portfolio.mode)
	}
	if !a.portfolio.data.lotSecurityID.IsNil() {
		t.Error("the lots that came back after the holdings were kept")
	}
}

// TestAClearedTotalOfAnotherSessionChangesNothing: a total asked for in one
// reconciliation came back after another session was on screen, and it
// replaced the total of that session.
func TestAClearedTotalOfAnotherSessionChangesNothing(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	a.Update(a.loadReconciliationData(f.session, f.checking[0])())
	msg := a.recalculateClearedTotal()().(reconciliationClearedTotalMsg)
	other, err := a.services.Reconciliation.StartReconciliation(t.Context(), f.checking[1].ID, types.Today(), types.ZeroMoney)
	if err != nil {
		t.Fatal(err)
	}
	a.Update(reconciliationStartedMsg{session: other, account: f.checking[1], fileOf: a.fileOfOpen()})
	a.Update(a.loadReconciliationData(other, f.checking[1])())
	before := a.reconciliation.data.clearedTotal

	msg.clearedTotal = types.NewMoneyFromInt(7)
	a.Update(msg)
	if got := a.reconciliation.data.clearedTotal; !got.Equal(before) {
		t.Errorf("the total of the session on screen = %s, want %s: a total of the last session replaced it", got, before)
	}
}

// TestAStartShowsItsOwnSession: a reconciliation of another account starts
// while the last session is still in the view state, and a reload of the
// view comes before the load of the new session: the view must show the new
// session.
func TestAStartShowsItsOwnSession(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	a.Update(a.loadReconciliationData(f.session, f.checking[0])())
	other, err := a.services.Reconciliation.StartReconciliation(t.Context(), f.checking[1].ID, types.Today(), types.ZeroMoney)
	if err != nil {
		t.Fatal(err)
	}
	_, load := a.Update(reconciliationStartedMsg{session: other, account: f.checking[1], fileOf: a.fileOfOpen()})
	reload := a.reloadCurrentView()

	deliver(a, load)
	for _, next := range deliver(a, reload) {
		deliver(a, next)
	}
	if d := a.reconciliation.data; d == nil || d.session.ID != other.ID {
		t.Errorf("the view shows %v, want the new session", d)
	}
}

// TestALoadOfAnotherAccountShowsThatAccount: the investment register and the
// amortization view of one account are on screen, and the view loads another
// account. A reload of the view made before that load lands reloaded the
// account on screen, and its result was the newest.
func TestALoadOfAnotherAccountShowsThatAccount(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	other := f.invest2
	for name, v := range map[string]struct {
		view    View
		load    func(id types.ID) tea.Cmd
		account func() *account.Account
	}{
		"investment register": {ViewInvestmentRegister,
			func(id types.ID) tea.Cmd { return a.investmentRegister.load(a.investmentRegisterDeps(), id) },
			func() *account.Account {
				if a.investmentRegister.data == nil {
					return nil
				}
				return a.investmentRegister.data.account
			}},
		"amortization": {ViewAmortization,
			func(id types.ID) tea.Cmd { return a.amortization.load(a.amortizationDeps(), id) },
			func() *account.Account {
				if a.amortization.data == nil {
					return nil
				}
				return a.amortization.data.account
			}},
		"portfolio": {ViewPortfolio,
			func(id types.ID) tea.Cmd { return a.portfolio.load(a.portfolioDeps(), id) },
			func() *account.Account {
				if a.portfolio.data == nil {
					return nil
				}
				return a.portfolio.data.account
			}},
	} {
		t.Run(name, func(t *testing.T) {
			deliver(a, v.load(f.invest.ID))
			a.currentView = v.view
			load := v.load(other.ID)
			reload := a.reloadCurrentView()

			deliver(a, load)
			deliver(a, reload)
			if acct := v.account(); acct == nil || acct.ID != other.ID {
				t.Errorf("the view shows %v, want %s", acct, other.Name)
			}
		})
	}
}

// TestAnEmptiedViewDropsItsLoadsInFlight: a view state set to its zero value
// (an empty view, as at a restore, which keeps the handle and so the fileOf)
// must drop each load that it made before, and apply the next load that it
// makes, whose number no earlier load has.
func TestAnEmptiedViewDropsItsLoadsInFlight(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	for name, v := range map[string]struct {
		load  func() tea.Cmd
		empty func()
		shown func() bool
	}{
		"register": {
			func() tea.Cmd { return a.loadRegisterData(f.checking[0].ID) },
			func() { a.register = registerViewState{} },
			func() bool { return a.register.data != nil },
		},
		"dashboard": {
			func() tea.Cmd { return a.dashboard.load(a.dashboardDeps()) },
			func() { a.dashboard = dashboardViewState{} },
			func() bool { return a.dashboard.data != nil },
		},
		"portfolio": {
			func() tea.Cmd { return a.portfolio.load(a.portfolioDeps(), f.invest.ID) },
			func() { a.portfolio = portfolioViewState{} },
			func() bool { return a.portfolio.data != nil },
		},
	} {
		t.Run(name, func(t *testing.T) {
			before := v.load()
			v.empty()
			deliver(a, before)
			if v.shown() {
				t.Fatal("a load made before the view was emptied filled it")
			}
			after := v.load()
			v.empty()
			newest := v.load()
			deliver(a, before)
			deliver(a, after)
			if v.shown() {
				t.Fatal("a load made before the view was emptied took the number of a later load")
			}
			deliver(a, newest)
			if !v.shown() {
				t.Fatal("the load made after the view was emptied did not fill it")
			}
		})
	}
}

// openFromSidebar presses Enter on acct in the sidebar and returns the load
// that it asks for.
func openFromSidebar(t *testing.T, a *App, acct *account.Account) tea.Cmd {
	t.Helper()
	a.sidebar.SetFocused(true)
	if !a.sidebar.SetCursorToAccount(acct.ID) {
		t.Fatalf("%s is not in the sidebar", acct.Name)
	}
	_, cmd := a.handleSidebarKeys(tea.KeyPressMsg{Code: tea.KeyEnter})
	if cmd == nil {
		t.Fatalf("Enter on %s asked for no load", acct.Name)
	}
	return cmd
}

// TestTheViewShowsTheAccountThatTheSidebarSelects: the user opens account X
// and then account Y before the load of X ends, and the load of X lands last.
// The register (or the portfolio) showed X while the sidebar selected Y, so a
// save wrote to Y while the screen showed X. Now the view shows Y.
func TestTheViewShowsTheAccountThatTheSidebarSelects(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	a.Update(a.loadSidebarData()())
	for name, v := range map[string]struct {
		x, y  *account.Account
		shown func() *account.Account
	}{
		"register": {f.checking[0], f.checking[1], func() *account.Account {
			if a.register.data == nil {
				return nil
			}
			return a.register.data.account
		}},
		"portfolio": {f.invest, f.invest2, func() *account.Account {
			if a.portfolio.data == nil {
				return nil
			}
			return a.portfolio.data.account
		}},
	} {
		t.Run(name, func(t *testing.T) {
			x := openFromSidebar(t, a, v.x)
			y := openFromSidebar(t, a, v.y)

			deliver(a, y)
			deliver(a, x)
			if got := a.sidebar.SelectedAccountID(); got != v.y.ID {
				t.Fatalf("the sidebar selects %s, want %s", got, v.y.Name)
			}
			if acct := v.shown(); acct == nil || acct.ID != v.y.ID {
				t.Errorf("the %s shows %v while the sidebar selects %s", name, acct, v.y.Name)
			}
		})
	}
}

// TestARegisterWriteShowsAfterALoadMadeDuringIt: the toggle of the cleared
// status, the void and the delete of a register row made their reload of the
// register before the write ran. A load of the register that the user asked
// for while the write ran was then the newest load, and it could read the
// file before the write: the reload after the write was dropped, and the
// register did not show the write. Now the reload is made when the write
// ends, so it is the newest load and shows the write.
func TestARegisterWriteShowsAfterALoadMadeDuringIt(t *testing.T) {
	for name, c := range map[string]struct {
		write func(a *App) tea.Cmd
		shows func(row *transaction.Transaction) bool
	}{
		"toggle cleared": {
			func(a *App) tea.Cmd { _, cmd := a.toggleTransactionStatus(); return cmd },
			func(row *transaction.Transaction) bool { return row != nil && row.Status == transaction.StatusCleared },
		},
		"void": {
			func(a *App) tea.Cmd {
				a.showVoidConfirmation()
				_, cmd := a.confirmDialogAction(dialog.DialogActionSubmit)
				return cmd
			},
			func(row *transaction.Transaction) bool { return row != nil && row.IsVoid() },
		},
		"delete": {
			func(a *App) tea.Cmd {
				a.showDeleteConfirmation()
				_, cmd := a.confirmDialogAction(dialog.DialogActionSubmit)
				return cmd
			},
			func(row *transaction.Transaction) bool { return row == nil },
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newRaceFixture(t)
			a := f.app
			acct := f.checking[1]
			txn := transaction.NewTransaction(acct.ID, types.MustParseDate("2024-03-01"), types.MustNewMoney("-12.34"))
			if err := a.services.Transaction.Create(t.Context(), txn); err != nil {
				t.Fatal(err)
			}
			a.Update(a.loadSidebarData()())
			deliver(a, openFromSidebar(t, a, acct))
			a.sidebar.SetFocused(false)
			a.register.table.SetFocused(true)
			if got := a.register.selectedTransaction(); got == nil || got.ID != txn.ID {
				t.Fatalf("the register's cursor is on %v, want the row", got)
			}

			write := c.write(a)
			if write == nil {
				t.Fatal("the write did not start")
			}
			during := a.loadRegisterData(acct.ID)() // asked for, and read, before the write ends
			for _, next := range deliver(a, write) {
				deliver(a, next)
			}
			a.Update(during)

			var row *transaction.Transaction
			for _, r := range a.register.data.transactions {
				if r.ID == txn.ID {
					row = r
				}
			}
			if !c.shows(row) {
				t.Errorf("the register does not show the %s: the row is %+v", name, row)
			}
		})
	}
}

// TestARegisterWriteOfTheAccountLeftReloadsNothing: a toggle on account X
// ends after the user opened account Y. Its reload, made when it ends, is
// the newest load of the register, so it must not load X while the sidebar
// selects Y.
func TestARegisterWriteOfTheAccountLeftReloadsNothing(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	x, y := f.checking[0], f.checking[1]
	txn := transaction.NewTransaction(x.ID, types.MustParseDate("2024-03-01"), types.MustNewMoney("-12.34"))
	if err := a.services.Transaction.Create(t.Context(), txn); err != nil {
		t.Fatal(err)
	}
	a.Update(a.loadSidebarData()())
	deliver(a, openFromSidebar(t, a, x))
	a.sidebar.SetFocused(false)
	a.register.table.SetFocused(true)
	_, write := a.toggleTransactionStatus()
	if write == nil {
		t.Fatal("the toggle did not start")
	}
	openY := openFromSidebar(t, a, y)

	for _, next := range deliver(a, write) {
		deliver(a, next)
	}
	deliver(a, openY)
	if d := a.register.data; d == nil || d.account.ID != y.ID {
		t.Errorf("the register shows %v while the sidebar selects %s", d, y.Name)
	}
}

// TestAWriteFailureOfTheOldFileNamesItsFile: a write of A fails after File >
// Open switched to B and closed A for good. The failure
// showed in B, but it did not say that it was A's: the user read "database
// is closed" in B and could not tell which change was lost. Now it names A,
// and it changes no view of B.
func TestAWriteFailureOfTheOldFileNamesItsFile(t *testing.T) {
	for name, write := range map[string]func(a *App, acct *account.Account) tea.Cmd{
		"new security": func(a *App, _ *account.Account) tea.Cmd {
			return a.createSecurity("FICT", "Fictional Index Fund", "", security.TypeETF,
				security.AssetClassLargeCapStock, "USD", "")
		},
		"account delete": func(a *App, acct *account.Account) tea.Cmd {
			selectAccount(t, a, acct)
			return a.deleteSelectedAccount()
		},
		"undo": func(a *App, _ *account.Account) tea.Cmd {
			a.undoManager.Push(fictionalStep{fail: errors.New("fictional undo failure")})
			return a.performUndo()
		},
	} {
		t.Run(name, func(t *testing.T) {
			first, _ := dbtest.NewFile(t, "fictional-a.tdb")
			acct := newAccountIn(t, first)
			a := NewApp(first, &config.Config{})
			closeAll(t, a)
			cmd := write(a, acct)
			switchTo(t, a, closedFile(t, "fictional-b.tdb"))
			letGo(t, a)
			a.currentView = ViewDashboard
			a.err = nil

			reloads := deliver(a, cmd)
			if a.err == nil || !strings.Contains(a.err.Error(), "fictional-a.tdb") {
				t.Errorf("a.err = %v, want the failure of the write, naming fictional-a.tdb", a.err)
			}
			if len(reloads) != 0 || a.currentView != ViewDashboard || a.dashboard.data != nil {
				t.Error("the failure of a write of A changed a view of B")
			}
		})
	}
}

// TestAWriteFailureOfTheOpenFileIsAsBefore: on its own file, the failure of
// a write shows as it is, with no file name added.
func TestAWriteFailureOfTheOpenFileIsAsBefore(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	fictional := errors.New("fictional undo failure")
	a.undoManager.Push(fictionalStep{fail: fictional})

	deliver(a, a.performUndo())
	if a.err == nil || a.err.Error() != fictional.Error() {
		t.Errorf("a.err = %v, want %v as it is", a.err, fictional)
	}
}

// TestLotsOfTheAccountLeftShowNothing: the lots of a holding of account A
// were asked for, and the portfolio of account B was asked for before they
// came back. The lots of A filled the lot table of the portfolio of A, which
// was still on screen as B loaded, and took the focus.
func TestLotsOfTheAccountLeftShowNothing(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	a.Update(a.portfolio.load(a.portfolioDeps(), f.invest.ID)())
	a.portfolio.mode = portfolioViewLots // as Enter on a holding does
	lots := a.portfolio.loadLotDetail(a.portfolioDeps(), f.invest.ID, f.sec.ID)
	a.portfolio.load(a.portfolioDeps(), f.invest2.ID)

	deliver(a, lots)
	if a.portfolio.mode != portfolioViewHoldings || a.portfolio.lotsTable != nil {
		t.Errorf("mode = %v, lot table %v: the lots of the account left are on screen", a.portfolio.mode, a.portfolio.lotsTable)
	}
	if d := a.portfolio.data; d != nil && d.account.ID == f.invest.ID {
		t.Error("the portfolio of the account left stays on screen while another loads")
	}
}

// TestAReloadOfReportsLoadsTheNewestRequest: the user asks for another
// report, and a reload of the view (an undo, or a security change on the
// allocation report) comes before it lands. The reload loaded the report on
// screen, with a newer number, so the report asked for never showed.
func TestAReloadOfReportsLoadsTheNewestRequest(t *testing.T) {
	now := time.Now()
	for name, reload := range map[string]func(a *App) tea.Cmd{
		"reload of the view": (*App).reloadCurrentView,
		"security change":    func(a *App) tea.Cmd { return a.afterSecurityChange("Security updated") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRaceFixture(t)
			a := f.app
			a.currentView = ViewReports
			deliver(a, a.reports.load(a.reportsDeps(), reportTypeAllocation, now.Year(), int(now.Month()), false))
			asked := a.reports.load(a.reportsDeps(), reportTypeSpending, now.Year(), int(now.Month()), false)
			again := reload(a)

			deliver(a, asked)
			deliver(a, again)
			if d := a.reports.data; d == nil || d.rtype != reportTypeSpending {
				t.Errorf("the view shows report %v, want the spending report that was asked for last", d)
			}
		})
	}
}

// TestAPriceChangeReloadsTheNewestRequest: the price view shows the history
// of a security, and the user asks for the list (or the history of another
// security) before a price save ends. The reload after the save loaded the
// history on screen, with a newer number, so the view went back to it. The
// chart history cache stays across the reloads.
func TestAPriceChangeReloadsTheNewestRequest(t *testing.T) {
	f := newRaceFixture(t)
	a := f.app
	other := security.NewSecurity("FAKE", "Fictional Bond Fund", security.TypeETF)
	if err := security.NewRepository(a.db).Create(t.Context(), other); err != nil {
		t.Fatal(err)
	}
	for name, c := range map[string]struct {
		ask  func() tea.Cmd
		want func(d *priceViewData) bool
	}{
		"the list": {
			func() tea.Cmd { return a.prices.load(a.priceDeps()) },
			func(d *priceViewData) bool { return d.mode == pricesViewList },
		},
		"another security": {
			func() tea.Cmd { return a.prices.loadForSecurity(a.priceDeps(), other) },
			func(d *priceViewData) bool {
				return d.mode == pricesViewDetail && d.selectedSecurity != nil && d.selectedSecurity.ID == other.ID
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			a.currentView = ViewPrices
			deliver(a, a.prices.loadForSecurity(a.priceDeps(), f.sec))
			cache := a.prices.data.historyCache
			asked := c.ask()
			again := a.afterPriceChange("Price added")

			deliver(a, asked)
			deliver(a, again)
			if d := a.prices.data; d == nil || !c.want(d) {
				t.Errorf("the view shows %+v, want %s, which was asked for last", d, name)
			}
			if a.prices.data != nil && a.prices.data.historyCache != cache {
				t.Error("the reloads dropped the chart history cache")
			}
		})
	}
}

// TestAFailureThatNamesItsFileIsNotWrappedAgain: a manual backup of A was
// asked for, and a switch closed the handle of A for good before it ran.
// Its error names the file already (didNotStart); Update wrapped it again,
// called the backup "the change", and said that A was no longer open.
func TestAFailureThatNamesItsFileIsNotWrappedAgain(t *testing.T) {
	first, _ := dbtest.NewFile(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	cmd := a.createManualBackupCmd()
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	letGo(t, a)

	deliver(a, cmd)
	want := didNotStart("backup", first.Path(), "Nothing changed.").Error()
	if a.err == nil || a.err.Error() != want {
		t.Errorf("a.err = %v, want %q", a.err, want)
	}
}

// TestAWriteFailureOfTheSameFileOpenedAgain: a write of A failed after File
// > Open opened A again on a new handle. The error said that A was no longer
// open, but A is the open file.
func TestAWriteFailureOfTheSameFileOpenedAgain(t *testing.T) {
	first, pathA := dbtest.NewFile(t, "fictional-a.tdb")
	a := NewApp(first, &config.Config{})
	closeAll(t, a)
	cmd := a.createSecurity("FICT", "Fictional Index Fund", "", security.TypeETF,
		security.AssetClassLargeCapStock, "USD", "")
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	switchTo(t, a, pathA) // A again, on a new handle; the first one closes for good
	if a.db == first {
		t.Fatal("A opened again on the same handle")
	}

	deliver(a, cmd)
	if a.err == nil {
		t.Fatal("the failure of the write did not show")
	}
	if strings.Contains(a.err.Error(), "no longer") {
		t.Errorf("a.err = %v; A is the open file", a.err)
	}
}
