package tui

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// escPortfolioFixture is an App on a real file with a lot-tracking brokerage
// account that holds two securities, each from one buy. The App shows the
// Dashboard, so Esc on the holdings has a view to go back to.
type escPortfolioFixture struct {
	app    *App
	broker *account.Account
	secs   []*security.Security
}

func newEscPortfolioFixture(t *testing.T) *escPortfolioFixture {
	t.Helper()
	a := NewApp(dbtest.New(t), &config.Config{})
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40}) // a layout for the mouse
	f := &escPortfolioFixture{app: a}
	opened := types.MustParseDate("2020-01-01")
	f.broker = account.NewAccount("Larch Fictional Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, opened)
	f.broker.TrackLots = true
	if err := a.services.Account.Create(t.Context(), f.broker); err != nil {
		t.Fatal(err)
	}
	for i, s := range []struct{ ticker, name, price string }{
		{"LRCH", "Larch Fictional Fund", "40.00"},
		{"ALDR", "Alder Fictional Fund", "10.00"},
	} {
		sec := security.NewSecurity(s.ticker, s.name, security.TypeETF)
		if err := security.NewRepository(a.db).Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		price := types.MustNewMoney(s.price)
		date := types.MustParseDate("2024-03-01").AddDays(i)
		if _, err := a.services.Investment.Buy(t.Context(), f.broker.ID, sec.ID, date, types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatal(err)
		}
		f.secs = append(f.secs, sec)
	}
	deliver(a, a.loadSidebarData())
	return f
}

// open shows the brokerage account's portfolio from the Dashboard, as the
// sidebar does, and lets its load land.
func (f *escPortfolioFixture) open(t *testing.T) {
	t.Helper()
	a := f.app
	a.switchView(ViewDashboard)
	deliver(a, a.openAccountView(f.broker))
	if a.currentView != ViewPortfolio || a.portfolio.data == nil || a.portfolio.holdingsTable == nil {
		t.Fatalf("the portfolio did not open: view %v", a.currentView)
	}
}

// escPressKey sends one key through the Update loop and gives its command.
func escPressKey(a *App, k tea.KeyPressMsg) tea.Cmd {
	_, cmd := a.Update(k)
	return cmd
}

var (
	escEnterKey = tea.KeyPressMsg{Code: tea.KeyEnter}
	escTabKey   = tea.KeyPressMsg{Code: tea.KeyTab}
	escDownKey  = tea.KeyPressMsg{Code: tea.KeyDown}
	escUpKey    = tea.KeyPressMsg{Code: tea.KeyUp}
)

// escCheckFocus fails when the focus is not where the view shows it: the
// sidebar, or else the table on screen, and never both tables.
func escCheckFocus(t *testing.T, a *App, step string) {
	t.Helper()
	sidebar := a.sidebar.IsFocused()
	active := a.portfolio.activeTable()
	for _, c := range []struct {
		name string
		tbl  *widget.Table
	}{{"holdings", a.portfolio.holdingsTable}, {"lots", a.portfolio.lotsTable}} {
		if c.tbl == nil {
			continue
		}
		if want := !sidebar && c.tbl == active; c.tbl.IsFocused() != want {
			t.Errorf("%s: the %s table focused = %v, want %v (sidebar focused %v, mode %v)",
				step, c.name, c.tbl.IsFocused(), want, sidebar, a.portfolio.mode)
		}
	}
}

// TestEscInLotDetailGoesBackToHoldings: Esc in the lot detail of a holding
// shows the holdings again and stays in the Portfolio view. The global Esc
// took the key first and went back to the Dashboard, so the lot detail had
// no way back to the holdings. A second Esc goes back, as before.
func TestEscInLotDetailGoesBackToHoldings(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	f.open(t)
	deliver(a, escPressKey(a, escEnterKey))
	if a.portfolio.mode != portfolioViewLots || a.portfolio.data.lotSecurityID.IsNil() {
		t.Fatalf("Enter did not open the lot detail: mode %v", a.portfolio.mode)
	}
	if hints := a.getKeyHints(); !strings.Contains(hints, "esc back to holdings") {
		t.Errorf("hints in the lot detail = %q, want them to say that esc goes back to the holdings", hints)
	}

	deliver(a, escPressKey(a, escKey))
	if a.currentView != ViewPortfolio {
		t.Fatalf("view = %v after Esc in the lot detail, want Portfolio", a.currentView)
	}
	if a.portfolio.mode != portfolioViewHoldings {
		t.Errorf("mode = %v after Esc, want the holdings", a.portfolio.mode)
	}
	if a.portfolio.data.lotDetails != nil || !a.portfolio.data.lotSecurityID.IsNil() {
		t.Error("the lots of the holding stay after Esc")
	}
	escCheckFocus(t, a, "after Esc")
	if hints := a.getKeyHints(); !strings.Contains(hints, "enter lot detail") {
		t.Errorf("hints on the holdings = %q, want the holdings hints", hints)
	}

	deliver(a, escPressKey(a, escKey))
	if a.currentView != ViewDashboard {
		t.Errorf("view = %v after Esc on the holdings, want the Dashboard it came from", a.currentView)
	}
}

// TestEscInLotDetailWithTheSidebarFocused: Esc closes the lot detail also
// when the sidebar has the focus (the sidebar has no Esc), and the focus
// stays on the sidebar: no table shows a cursor until Tab.
func TestEscInLotDetailWithTheSidebarFocused(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	f.open(t)
	deliver(a, escPressKey(a, escEnterKey))
	escPressKey(a, escTabKey)
	if !a.sidebar.IsFocused() {
		t.Fatal("Tab did not give the focus to the sidebar")
	}

	deliver(a, escPressKey(a, escKey))
	if a.currentView != ViewPortfolio || a.portfolio.mode != portfolioViewHoldings {
		t.Fatalf("view %v, mode %v after Esc, want the holdings of the Portfolio", a.currentView, a.portfolio.mode)
	}
	if !a.sidebar.IsFocused() {
		t.Error("Esc took the focus from the sidebar")
	}
	escCheckFocus(t, a, "after Esc")
	escPressKey(a, escTabKey)
	escCheckFocus(t, a, "after Tab")
}

// TestEscBeforeTheLotsComeBack: Esc closes the lot detail while its lots are
// still in flight. When they land, the view keeps the holdings.
func TestEscBeforeTheLotsComeBack(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	f.open(t)
	lots := escPressKey(a, escEnterKey)
	deliver(a, escPressKey(a, escKey))

	deliver(a, lots)
	if a.portfolio.mode != portfolioViewHoldings || !a.portfolio.data.lotSecurityID.IsNil() {
		t.Errorf("mode %v, lots of %v: the lots that came back after Esc are on screen",
			a.portfolio.mode, a.portfolio.data.lotSecurityID)
	}
	escCheckFocus(t, a, "after the lots landed")
}

// TestAReloadInLotDetailFocusesTheHoldings: a reload of the view (an undo, a
// corporate action) shows the holdings again. The holdings table had given
// the focus to the lots table, and did not get it back, so it showed no
// cursor while the keys moved it.
func TestAReloadInLotDetailFocusesTheHoldings(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	f.open(t)
	deliver(a, escPressKey(a, escEnterKey))

	for _, next := range deliver(a, a.reloadCurrentView()) {
		deliver(a, next)
	}
	if a.portfolio.mode != portfolioViewHoldings {
		t.Fatalf("mode = %v after the reload, want the holdings", a.portfolio.mode)
	}
	escCheckFocus(t, a, "after the reload")
}

// The steps of TestPortfolioEsc_RandomKeys_Property.
const (
	escStepEnter = iota
	escStepEsc
	escStepTab
	escStepDown
	escStepUp
	escStepLand // a lot load in flight lands
	escStepReload
	escStepTop    // g
	escStepBottom // G
	escStepPageUp
	escStepPageDown
	escStepWheel
	escStepClick       // a click on a row of the content
	escStepEnterFailed // an Enter whose lot load fails
)

// escStepKinds gives the steps their weights.
var escStepKinds = []int{
	escStepEnter, escStepEnter, escStepEnter, escStepEsc, escStepEsc, escStepTab, escStepTab,
	escStepDown, escStepUp, escStepLand, escStepLand, escStepLand, escStepReload,
	escStepTop, escStepBottom, escStepPageUp, escStepPageDown, escStepWheel, escStepClick,
	escStepEnterFailed,
}

// escMoveKeys are the keys of the steps that move a cursor.
var escMoveKeys = map[int]tea.KeyPressMsg{
	escStepDown:     escDownKey,
	escStepUp:       escUpKey,
	escStepTop:      {Code: 'g', Text: "g"},
	escStepBottom:   {Code: 'G', Text: "G"},
	escStepPageUp:   {Code: tea.KeyPgUp},
	escStepPageDown: {Code: tea.KeyPgDown},
}

// escPendingLots is a lot load that the model made and did not deliver yet.
type escPendingLots struct {
	n     int // the number of the load, in the order the Enters made them
	cmd   tea.Cmd
	sec   types.ID
	fails bool // the load finds no valuation service
}

// TestPortfolioEsc_RandomKeys_Property sends random keys and mouse events to
// the Portfolio of a lot-tracking account (Enter, Esc, Tab, the keys that
// move a cursor, the wheel and a click on the content), lets the lot loads
// land or fail in a random order or not at all, and reloads the view at
// random. A model gives the view, the mode, the holding whose lots show (from
// the Enter on), whether its lots load, landed or failed, and the focus after
// each step: Esc in the lot detail shows the holdings and stays; Esc on the
// holdings goes back to the Dashboard; only the newest lot load shows, and
// only in the lot detail; a failed load ends the loading state; a reload shows
// the holdings; the focus is on the sidebar or on the table on screen, never
// on both tables; and nothing in the lot detail moves the holdings cursor,
// also while the lots load. An error on screen takes the next key, as in the
// program.
func TestPortfolioEsc_RandomKeys_Property(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	sequences := 40
	if testing.Short() {
		sequences = 10
	}
	seen := map[string]int{}
	newest := 0
	for seq := range sequences {
		rng := rand.New(rand.NewPCG(uint64(seq), 41))
		f.open(t)
		var (
			inLots, sidebar bool
			landed, failed  bool // the newest lot load landed, or failed
			errShown        bool // an error is on screen
			shown           = types.NilID
			pending         []escPendingLots
			holdingsCursor  int
		)
		for step := range 30 {
			label := fmt.Sprintf("sequence %d, step %d", seq, step)
			// Enter and the lot loads come up most; an Esc on the holdings
			// ends the sequence, so it comes up less, and a step that does
			// nothing here (Enter with the sidebar focused, a load with
			// none in flight) is a Down.
			k := escStepKinds[rng.IntN(len(escStepKinds))]
			if (k == escStepEsc && !inLots && rng.IntN(3) != 0) ||
				((k == escStepEnter || k == escStepEnterFailed) && sidebar) ||
				(k == escStepLand && len(pending) == 0) {
				k = escStepDown
			}
			isKey := k != escStepLand && k != escStepReload && k != escStepWheel && k != escStepClick
			if isKey && errShown {
				// Any key dismisses the error, and does nothing else.
				escPressKey(a, escEnterKey)
				errShown = false
				seen["key that dismisses an error"]++
				k = -1
			}
			switch k {
			case escStepEnter, escStepEnterFailed:
				h := a.portfolio.selectedHolding()
				valuations := a.services.InvestmentValuation
				if k == escStepEnterFailed {
					// The lot load of this Enter finds no valuation service.
					a.services.InvestmentValuation = nil
				}
				cmd := escPressKey(a, escEnterKey)
				a.services.InvestmentValuation = valuations
				if !inLots && h != nil {
					inLots, landed, failed, shown = true, false, false, h.SecurityID
					holdingsCursor = a.portfolio.holdingsTable.Cursor()
					newest++
					pending = append(pending, escPendingLots{n: newest, cmd: cmd, sec: h.SecurityID, fails: k == escStepEnterFailed})
					seen["enter"]++
				}
			case escStepEsc:
				deliver(a, escPressKey(a, escKey))
				if !inLots {
					if a.currentView != ViewDashboard {
						t.Fatalf("%s: view = %v after Esc on the holdings, want the Dashboard", label, a.currentView)
					}
					seen["esc back"]++
					goto next
				}
				switch {
				case landed:
					seen["esc in the lots"]++
				case failed:
					seen["esc after a failed load"]++
				default:
					seen["esc before the lots"]++
				}
				if sidebar {
					seen["esc with the sidebar focused"]++
				}
				if got := a.portfolio.holdingsTable.Cursor(); got != holdingsCursor {
					t.Fatalf("%s: the holdings cursor is at %d after the lot detail, want %d: a step in the lot detail moved it",
						label, got, holdingsCursor)
				}
				inLots, landed, failed, shown = false, false, false, types.NilID
			case escStepTab:
				escPressKey(a, escTabKey)
				sidebar = !sidebar
			case escStepDown, escStepUp, escStepTop, escStepBottom, escStepPageUp, escStepPageDown:
				escPressKey(a, escMoveKeys[k])
				if inLots && !landed && !sidebar {
					seen["move key while the lots load"]++
				}
			case escStepWheel:
				a.Update(tea.MouseWheelMsg{X: a.styles.SidebarWidth() + 10, Y: 8, Button: tea.MouseWheelDown})
				if inLots && !landed && !sidebar {
					seen["wheel while the lots load"]++
				}
			case escStepClick:
				// A click on the content gives it the focus.
				a.Update(tea.MouseClickMsg{X: a.styles.SidebarWidth() + 10, Y: 1 + a.tableContentRowOffset() + 1 + rng.IntN(3), Button: tea.MouseLeft})
				sidebar = false
				if inLots && !landed {
					seen["click while the lots load"]++
				}
			case escStepLand:
				i := rng.IntN(len(pending))
				p := pending[i]
				pending = append(pending[:i], pending[i+1:]...)
				deliver(a, p.cmd)
				switch {
				case p.fails:
					// The error always shows; only the newest load ends the
					// loading state.
					errShown = true
					if p.n == newest {
						failed = true
						seen["newest load failed"]++
					} else {
						seen["older load failed"]++
					}
				case p.n == newest && inLots:
					landed = true
					seen["lots shown"]++
					if sidebar {
						seen["lots shown with the sidebar focused"]++
					}
				default:
					seen["lots dropped"]++
				}
			case escStepReload:
				for _, next := range deliver(a, a.reloadCurrentView()) {
					deliver(a, next)
				}
				if inLots {
					seen["reload in the lots"]++
				}
				inLots, landed, shown = false, false, types.NilID
			}
			if a.currentView != ViewPortfolio {
				t.Fatalf("%s: view = %v, want Portfolio", label, a.currentView)
			}
			if got := a.portfolio.mode == portfolioViewLots; got != inLots {
				t.Fatalf("%s: lot detail open = %v, want %v", label, got, inLots)
			}
			if got := a.portfolio.data.lotSecurityID; got != shown {
				t.Fatalf("%s: the lots of %v show, want %v", label, got, shown)
			}
			if want := inLots && !landed; a.portfolio.data.lotsLoading != want {
				t.Fatalf("%s: lots asked for and not landed = %v, want %v", label, a.portfolio.data.lotsLoading, want)
			}
			if a.sidebar.IsFocused() != sidebar {
				t.Fatalf("%s: sidebar focused = %v, want %v", label, a.sidebar.IsFocused(), sidebar)
			}
			if (a.err != nil) != errShown {
				t.Fatalf("%s: error on screen = %v, want %v", label, a.err != nil, errShown)
			}
			escCheckFocus(t, a, label)
			if inLots {
				if got := a.portfolio.holdingsTable.Cursor(); got != holdingsCursor {
					t.Fatalf("%s: the holdings cursor moved from %d to %d in the lot detail", label, holdingsCursor, got)
				}
				out := a.portfolio.render(a.styles, a.height)
				switch {
				case landed:
					if tbl := a.activeTable(); tbl == nil || tbl != a.portfolio.lotsTable {
						t.Fatalf("%s: the mouse addresses %p, want the lots table %p", label, tbl, a.portfolio.lotsTable)
					}
				case failed:
					if !strings.Contains(out, "Could not load lots.") || strings.Contains(out, "Loading lots") {
						t.Fatalf("%s: after the lot load failed, the view shows:\n%s", label, out)
					}
				default:
					if !strings.Contains(out, "Loading lots...") {
						t.Fatalf("%s: while the lots load, the view shows:\n%s", label, out)
					}
				}
				if !landed && a.activeTable() != nil {
					t.Fatalf("%s: the mouse addresses a table while the lot detail shows none", label)
				}
			}
			want := "enter lot detail"
			if inLots {
				want = "esc back to holdings"
			}
			if hints := a.getKeyHints(); !strings.Contains(hints, want) {
				t.Fatalf("%s: hints = %q, want %q in them", label, hints, want)
			}
		}
	next:
		if errShown {
			escPressKey(a, escEnterKey) // dismiss it for the next sequence
		}
	}
	if testing.Short() {
		return // too few sequences to bring up each case
	}
	for _, c := range []string{"enter", "esc back", "esc before the lots", "esc in the lots",
		"esc after a failed load", "esc with the sidebar focused", "lots shown",
		"lots shown with the sidebar focused", "lots dropped", "reload in the lots",
		"move key while the lots load", "wheel while the lots load", "click while the lots load",
		"newest load failed", "older load failed", "key that dismisses an error"} {
		if seen[c] == 0 {
			t.Errorf("the case %q never came up; change the seeds or the steps", c)
		}
	}
}

// TestEscLotDetailShowsTheTickerWhileItsLotsLoad: from the Enter on a
// holding, the lot detail names the holding and says that its lots load.
// It showed "Lots for" with no ticker and "No lots" until they landed.
func TestEscLotDetailShowsTheTickerWhileItsLotsLoad(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	f.open(t)
	h := a.portfolio.selectedHolding()
	ticker := a.portfolio.data.securityNames[h.SecurityID]
	lots := escPressKey(a, escEnterKey)

	out := a.portfolio.render(a.styles, a.height)
	if !strings.Contains(out, "Lots for "+ticker) || !strings.Contains(out, "Loading lots") || strings.Contains(out, "No lots") {
		t.Errorf("while the lots load, the view shows:\n%s\nwant %q and %q, not %q", out, "Lots for "+ticker, "Loading lots", "No lots")
	}
	deliver(a, lots)
	out = a.portfolio.render(a.styles, a.height)
	if !strings.Contains(out, "Lots for "+ticker) || strings.Contains(out, "Loading lots") || strings.Contains(out, "No lots") {
		t.Errorf("after the lots landed, the view shows:\n%s\nwant the lots of %s", out, ticker)
	}
}

// TestEscOpenLotsDropsAnOldLotsTable: openLots shows no table until the new
// lots land, also when the view still holds a lots table (no key path leaves
// one on the holdings, so the test sets it): the keys, the mouse and the
// focus must not reach the old lots, and the hidden holdings table gives up
// the focus.
func TestEscOpenLotsDropsAnOldLotsTable(t *testing.T) {
	f := newEscPortfolioFixture(t)
	a := f.app
	f.open(t)
	old := widget.NewTable(nil)
	a.portfolio.lotsTable = old

	a.portfolio.openLots(a.portfolioDeps(), f.broker.ID, f.secs[0].ID)
	if a.portfolio.lotsTable != nil || a.portfolio.tableOnScreen() != nil {
		t.Error("the old lots table is still on screen while the new lots load")
	}
	if a.portfolio.holdingsTable.IsFocused() {
		t.Error("the holdings table has the focus while the lots load")
	}
}
