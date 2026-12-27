package tui

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Random starts, ends and switches against a list of what must still run.
func TestLoadScope_CancelsWhatTheUserLeft_Property(t *testing.T) {
	type load struct {
		ctx    context.Context
		end    func()
		ofView bool
		marked bool // started before the last mark
	}
	for seed := range uint64(200) {
		r := rand.New(rand.NewPCG(seed, 1))
		var s loadScope
		var live, dead []*load
		upTo := 0
		drop := func(match func(*load) bool) {
			for _, l := range live {
				if match(l) {
					dead = append(dead, l)
				}
			}
			live = slices.DeleteFunc(live, match)
		}
		for range 30 {
			switch r.IntN(6) {
			case 0, 1, 2:
				l := &load{ofView: r.IntN(2) == 0}
				l.ctx, l.end = s.start(l.ofView)
				live = append(live, l)
			case 3: // a message starts: Update marks the loads
				upTo = s.newest()
				for _, l := range live {
					l.marked = true
				}
			case 4:
				s.leaveView(upTo)
				drop(func(l *load) bool { return l.ofView && l.marked })
			case 5:
				if r.IntN(4) == 0 {
					s.leaveFile()
					drop(func(*load) bool { return true })
				} else if len(live) > 0 {
					l := live[r.IntN(len(live))]
					l.end()
					drop(func(x *load) bool { return x == l })
				}
			}
			for _, l := range live {
				if l.ctx.Err() != nil {
					t.Fatalf("seed %d: a load that the user did not leave is cancelled", seed)
				}
			}
			for _, l := range dead {
				if l.ctx.Err() == nil {
					t.Fatalf("seed %d: a load that the user left still runs", seed)
				}
			}
			if len(s.running) != len(live) {
				t.Fatalf("seed %d: the scope holds %d loads, want %d", seed, len(s.running), len(live))
			}
		}
	}
}

// fileLoads are the loads that do not belong to the view on display.
var fileLoads = []string{"sidebar", "scheduled due count"}

// A load of each view that still runs when the user goes to another view gives
// no message, and changes nothing. The sidebar and the status bar are on each
// view, so their loads land. After a File > Open no load lands.
func TestALoadStopsWhenTheUserLeaves(t *testing.T) {
	for _, r := range loadRaces() {
		t.Run(r.name, func(t *testing.T) {
			f := newRaceFixture(t)
			if r.setup != nil {
				r.setup(t, f)
			}
			a := f.app
			before, atSwitch := r.load(f, 0), r.load(f, 1)
			from := a.currentView
			if pressRune(a, '3'); a.currentView == from {
				t.Fatal("the key did not switch the view")
			}
			if msg := before(); (msg != nil) != slices.Contains(fileLoads, r.name) {
				t.Errorf("after a view switch the load gave %#v", msg)
			}
			a.loads.leaveFile()
			if msg := atSwitch(); msg != nil {
				t.Errorf("after a file switch the load gave %#v", msg)
			}
		})
	}
}

// The user goes through the views faster than they load, and comes back: each
// view shows its data, and no error shows.
func TestAViewLoadsAgainAfterItsLoadStopped(t *testing.T) {
	for key, loaded := range map[rune]func(a *App) bool{
		'1': func(a *App) bool { return a.dashboard.data != nil },
		'2': func(a *App) bool { return a.scheduled.data != nil },
		'3': func(a *App) bool { return a.reports.data != nil },
		'4': func(a *App) bool { return a.securities.data != nil },
		'5': func(a *App) bool { return a.prices.data != nil },
	} {
		t.Run(string(key), func(t *testing.T) {
			a := newRaceFixture(t).app
			other := '4'
			if key == other {
				other = '2'
			}
			pressRune(a, other)
			first := pressRune(a, key)
			away := pressRune(a, other)
			again := pressRune(a, key)
			for _, cmd := range []tea.Cmd{first, away} {
				for _, msg := range runBatch(cmd) {
					if msg != nil {
						t.Errorf("a load of a view that the user left gave %#v", msg)
					}
				}
			}
			if loaded(a) {
				t.Fatal("the view has its data before its load ran")
			}
			runCmds(t, a, again, 3, false)
			if !loaded(a) || a.err != nil {
				t.Errorf("the view has no data after its second load; err = %v", a.err)
			}
		})
	}
}

// The user opens a view, goes to the next view before the first has its data,
// and comes back with Esc. The switch stopped the load, so the view loads
// again on arrival, also a view of one account, which has no data to take the
// account from.
func TestAViewLoadsAgainOnEsc(t *testing.T) {
	type arrival struct {
		view   View
		open   func(a *App, f *raceFixture) tea.Cmd
		loaded func(a *App) bool
	}
	arrivals := []arrival{
		{ViewDashboard, func(a *App, _ *raceFixture) tea.Cmd { return a.dashboard.load(a.dashboardDeps()) },
			func(a *App) bool { return a.dashboard.data != nil }},
		{ViewScheduled, func(a *App, _ *raceFixture) tea.Cmd { return a.loadScheduledViewData() },
			func(a *App) bool { return a.scheduled.data != nil }},
		{ViewReports, func(a *App, _ *raceFixture) tea.Cmd {
			return a.reports.load(a.reportsDeps(), reportTypeSpending, 2025, 3, false)
		}, func(a *App) bool { return a.reports.data != nil && a.reports.data.rtype == reportTypeSpending }},
		{ViewSecurities, func(a *App, _ *raceFixture) tea.Cmd { return a.loadSecurityViewData() },
			func(a *App) bool { return a.securities.data != nil }},
		{ViewPrices, func(a *App, _ *raceFixture) tea.Cmd { return a.prices.load(a.priceDeps()) },
			func(a *App) bool { return a.prices.data != nil }},
		{ViewCorporateActions, func(a *App, _ *raceFixture) tea.Cmd { return a.corporateActions.load(a.corporateActionDeps()) },
			func(a *App) bool { return a.corporateActions.data != nil }},
		{ViewRegister, func(a *App, f *raceFixture) tea.Cmd {
			a.sidebar.SelectAccount(f.checking[0].ID)
			return a.loadRegisterData(f.checking[0].ID)
		}, func(a *App) bool { return a.register.data != nil }},
		{ViewPortfolio, func(a *App, f *raceFixture) tea.Cmd { return a.portfolio.load(a.portfolioDeps(), f.invest.ID) },
			func(a *App) bool { return a.portfolio.data != nil }},
		{ViewInvestmentRegister, func(a *App, f *raceFixture) tea.Cmd {
			return a.investmentRegister.load(a.investmentRegisterDeps(), f.invest.ID)
		}, func(a *App) bool { return a.investmentRegister.data != nil }},
		{ViewAmortization, func(a *App, f *raceFixture) tea.Cmd {
			return a.amortization.load(a.amortizationDeps(), f.checking[0].ID)
		}, func(a *App) bool { return a.amortization.data != nil }},
	}
	// Esc in Reconciliation cancels the session; the session itself is what
	// the view waits for, and leaveUnloadedReconciliation has that case.
	if want := len(views()) - 1; len(arrivals) != want {
		t.Errorf("%d views are here, want %d: add the new view", len(arrivals), want)
	}
	for _, tc := range arrivals {
		t.Run(fmt.Sprint(tc.view), func(t *testing.T) {
			f := newRaceFixture(t)
			a := f.app
			runCmds(t, a, a.loadSidebarData(), 2, false)
			a.switchView(tc.view)
			load := tc.open(a, f)
			next := '4'
			if tc.view == ViewSecurities {
				next = '2'
			}
			pressRune(a, next)
			for _, msg := range runBatch(load) {
				a.Update(msg)
			}
			if tc.loaded(a) {
				t.Fatal("the view has its data, and its load was stopped")
			}
			back := pressKey(a, tea.KeyPressMsg{Code: tea.KeyEscape})
			if a.currentView != tc.view {
				t.Fatalf("Esc opened %v", a.currentView)
			}
			runCmds(t, a, back, 3, false)
			if !tc.loaded(a) {
				t.Error("the view has no data after Esc")
			}
		})
	}
}

// A save on the register starts a reload, and the user starts a reconciliation
// before the reload ends, which stops it. Back on the register, the saved row
// must show, although the register has the rows from before the save.
func TestTheRegisterShowsASaveWhoseReloadStopped(t *testing.T) {
	for name, back := range map[string]func(a *App) tea.Cmd{
		"cancelled": func(a *App) tea.Cmd {
			d := &reconciliationViewData{session: a.reconciliation.opening.session, account: a.reconciliation.opening.account}
			a.reconciliation.data = d
			return a.afterReconciliationCancelled(reconciliationCancelledMsg{session: d.ended()})
		},
		"not loaded": (*App).leaveUnloadedReconciliation,
	} {
		t.Run(name, func(t *testing.T) {
			f := newRaceFixture(t)
			a, acct := f.app, f.checking[0]
			runCmds(t, a, a.loadSidebarData(), 2, false)
			runCmds(t, a, openFromSidebar(t, a, acct), 2, false)
			txn := transaction.NewTransaction(acct.ID, types.Today(), types.MustNewMoney("-12.50"))
			if err := a.services.Transaction.Create(t.Context(), txn); err != nil {
				t.Fatal(err)
			}
			reload := a.loadRegisterData(acct.ID)
			a.Update(reconciliationStartedMsg{session: f.session, account: acct, fileOf: a.fileOfOpen()})
			if msg := reload(); msg != nil || len(a.register.data.transactions) != 0 {
				t.Fatalf("the reload was not stopped: %#v", msg)
			}
			runCmds(t, a, back(a), 2, false)
			if got := len(a.register.data.transactions); got != 1 {
				t.Errorf("the register shows %d rows, want the saved row", got)
			}
		})
	}
}

// A write runs to its end wherever the user goes, and a load that made a write
// reports the failure of that write.
func TestACancelNeverReachesAWrite(t *testing.T) {
	a := NewApp(dbtest.New(t), &config.Config{})
	var got context.Context
	write := asWrite(a.fileOfOpen(), func(ctx context.Context) tea.Msg { got = ctx; return nil })
	failed := errMsg{err: context.DeadlineExceeded, wrote: a.fileOfOpen()}
	load := asLoad(a.fileOfOpen(), func(context.Context) tea.Msg { return failed })
	a.loads.leaveFile()
	if write(); got.Err() != nil || got.Done() != nil {
		t.Error("the context of a write can be cancelled")
	}
	if msg, ok := load().(errMsg); !ok || msg.err == nil {
		t.Errorf("the load gave %#v, want the failure of its write", msg)
	}
}

// blockedRefresh is an App whose price refresh stored the price of one
// security and waits in the request for the next one, and the message that it
// gives at its end.
func blockedRefresh(t *testing.T) (a *App, first *db.DB, ended <-chan tea.Msg) {
	t.Helper()
	shortenLetGo(t)
	first, _ = dbtest.NewFile(t, "fictional-a.tdb")
	for _, ticker := range []string{"AAA", "BBB", "CCC"} {
		if err := security.NewRepository(first).Create(t.Context(), security.NewSecurity(ticker, ticker+" Fictional", security.TypeStock)); err != nil {
			t.Fatal(err)
		}
	}
	a = NewApp(first, &config.Config{})
	closeAll(t, a)
	a.services.Price.SetRefreshSleep(0)
	p := &blockingProvider{blocked: make(chan struct{})}
	a.services.Price.ProviderRegistry().Register(p)
	cmd, done := a.startPriceRefresh(), make(chan tea.Msg, 1)
	go func() { done <- cmd() }()
	select {
	case <-p.blocked:
	case <-time.After(20 * time.Second):
		t.Fatal("the refresh made no second request")
	}
	return a, first, done
}

// blockingProvider gives the price of AAA, and waits in each other request
// until the request is cancelled.
type blockingProvider struct {
	fakeRefreshProvider
	blocked chan struct{}
}

func (p *blockingProvider) FetchQuote(ctx context.Context, ticker string) (*price.Quote, error) {
	if ticker == "AAA" {
		return quoteUSD("2026-04-22", "12.50"), nil
	}
	close(p.blocked)
	<-ctx.Done()
	return nil, ctx.Err()
}

func (p *blockingProvider) FetchQuoteOn(ctx context.Context, ticker string, _ types.Date) (*price.Quote, error) {
	return p.FetchQuote(ctx, ticker)
}

func endOf(t *testing.T, ended <-chan tea.Msg) tea.Msg {
	t.Helper()
	select {
	case msg := <-ended:
		return msg
	case <-time.After(20 * time.Second):
		t.Fatal("the refresh did not stop")
		return nil
	}
}

// A price refresh goes on when the user goes to another view, and stops when
// they open another file. It keeps the price that it stored and says so, and
// it shows no error.
func TestAPriceRefreshStopsWithItsFile(t *testing.T) {
	a, first, ended := blockedRefresh(t)
	pressRune(a, '4')
	pressRune(a, '5')
	select {
	case msg := <-ended:
		t.Fatalf("a view switch ended the refresh: %#v", msg)
	case <-time.After(50 * time.Millisecond):
	}
	switchTo(t, a, closedFile(t, "fictional-b.tdb"))
	if prices, err := price.NewRepository(first).GetLatestPrices(t.Context()); err != nil || len(prices) != 1 {
		t.Errorf("%d prices in the file that the App left (%v), want 1", len(prices), err)
	}
	a.Update(endOf(t, ended))
	if notes := notesWith(a, "The price refresh of fictional-a.tdb stopped. Prices stored before that and kept: 1"); len(notes) != 1 {
		t.Errorf("notes = %v, want one that says what is kept", a.statusbar.Notifications())
	}
	if a.err != nil || a.refreshingPrices || len(notesWith(a, "Updating prices")) != 0 {
		t.Errorf("err = %v, refreshing = %v after the refresh stopped", a.err, a.refreshingPrices)
	}
}

// The quit stops a price refresh, and still makes its backup.
func TestTheQuitStopsAPriceRefresh(t *testing.T) {
	a, first, ended := blockedRefresh(t)
	start := time.Now()
	a.shutdown()
	if took := time.Since(start); took > db.SettleTimeout {
		t.Errorf("the quit took %v", took)
	}
	if msg := endOf(t, ended).(priceRefreshCompleteMsg); msg.err == nil || !strings.Contains(msg.err.Error(), "stopped") {
		t.Errorf("the refresh ended with %v, want that it stopped", msg.err)
	}
	if n := backupFiles(t, first.Path()); n != 1 {
		t.Errorf("%d backups after the quit, want 1", n)
	}
}

// After a restore the prices that the refresh stored are gone with the rows
// before, so the note does not say that they are kept.
func TestRefreshStoppedText_AfterARestore(t *testing.T) {
	d, path := dbtest.NewFile(t, "fictional-a.tdb")
	defer func() { _ = d.Close() }()
	if err := d.ReplaceFile(func(string) error { return nil }); err != nil {
		t.Fatal(err)
	}
	if got := refreshStoppedText(d, nil); strings.Contains(got, "kept") || !strings.Contains(got, "a restore replaced fictional-a.tdb") {
		t.Errorf("text for %s = %q", path, got)
	}
}
