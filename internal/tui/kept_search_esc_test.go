package tui

import (
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// Esc on a view that keeps a search or a filter after Enter clears it and
// stays, as in the register; with no search or filter, Esc goes back.

// newEscSecuritiesApp is an App on a real file with three securities, two of
// which hold "rch", on the Securities view, opened from the Dashboard.
func newEscSecuritiesApp(t *testing.T) (*App, map[string]*security.Security) {
	t.Helper()
	a := NewApp(dbtest.New(t), &config.Config{})
	a.width, a.height = 120, 40
	secs := map[string]*security.Security{}
	for _, s := range []struct{ ticker, name string }{
		{"ALDR", "Alder Fictional Fund"},
		{"BRCH", "Birch Fictional Fund"},
		{"LRCH", "Larch Fictional Fund"},
	} {
		sec := security.NewSecurity(s.ticker, s.name, security.TypeETF)
		if err := a.services.Security.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		secs[s.ticker] = sec
	}
	a.switchView(ViewDashboard)
	a.switchView(ViewSecurities)
	deliver(a, a.loadSecurityViewData())
	if a.securities.data == nil || len(a.securities.data.filteredSecurities()) != 3 {
		t.Fatal("setup: the Securities view did not load the three securities")
	}
	return a, secs
}

// escShownTickers is the tickers that the Securities view shows.
func escShownTickers(a *App) []string {
	var out []string
	for _, s := range a.securities.data.filteredSecurities() {
		out = append(out, s.Ticker)
	}
	return out
}

// TestEscClearsAKeptSecuritySearch: Enter keeps the found securities. Esc
// then showed the view before, and the search stayed. Now Esc shows every
// security again with the cursor on the one found, and stays; a second Esc
// goes back.
func TestEscClearsAKeptSecuritySearch(t *testing.T) {
	a, secs := newEscSecuritiesApp(t)
	press(a, typed("/rch")...)
	press(a, escEnterKey, escDownKey)
	if got := escShownTickers(a); !slices.Equal(got, []string{"BRCH", "LRCH"}) {
		t.Fatalf("found %v, want BRCH and LRCH", got)
	}
	found := a.selectedSecurity()

	press(a, escKey)
	if a.currentView != ViewSecurities {
		t.Fatalf("view = %v after Esc on a kept search, want Securities", a.currentView)
	}
	if a.securities.data.searchQuery != "" || len(escShownTickers(a)) != 3 {
		t.Errorf("search %q, %d securities shown after Esc; want no search and all 3",
			a.securities.data.searchQuery, len(escShownTickers(a)))
	}
	if sel := a.selectedSecurity(); sel == nil || sel.ID != found.ID || found.ID != secs["LRCH"].ID {
		t.Errorf("the cursor is on %v after Esc, want the security found (LRCH)", sel)
	}

	press(a, escKey)
	if a.currentView != ViewDashboard {
		t.Errorf("view = %v after Esc with no search, want the Dashboard", a.currentView)
	}
}

// TestEscWhileTypingASecuritySearchKeepsTheRow: Esc while the search is
// typed clears it and keeps the cursor on the row found, as in the register.
// It went to the row at the same place in the full list.
func TestEscWhileTypingASecuritySearchKeepsTheRow(t *testing.T) {
	a, secs := newEscSecuritiesApp(t)
	press(a, typed("/lrch")...)
	press(a, escKey)
	if a.currentView != ViewSecurities || a.securities.data.searching || a.securities.data.searchQuery != "" {
		t.Fatalf("view %v, searching %v, query %q after Esc; want Securities with no search",
			a.currentView, a.securities.data.searching, a.securities.data.searchQuery)
	}
	if sel := a.selectedSecurity(); sel == nil || sel.ID != secs["LRCH"].ID {
		t.Errorf("the cursor is on %v after Esc, want LRCH, the row found", sel)
	}
}

// escCorporateActionsApp adds a split of LRCH and a later one of BRCH to the
// Securities fixture and opens the Corporate Actions view from Securities,
// with the drill-in filter of LRCH. The LRCH split is not first in the full
// list, so a cursor that stays at its place does not land on it.
func escCorporateActionsApp(t *testing.T) (*App, map[string]*security.Security) {
	t.Helper()
	a, secs := newEscSecuritiesApp(t)
	for i, ticker := range []string{"LRCH", "BRCH"} {
		if _, err := a.services.CorporateAction.Split(t.Context(), secs[ticker].ID, types.NewDate(2024, time.June, 1+i),
			investment.SplitParams{Numerator: 2, Denominator: 1}); err != nil {
			t.Fatal(err)
		}
	}
	deliver(a, a.loadSecurityViewData())
	a.securities.table.SetCursor(slices.Index(escShownTickers(a), "LRCH"))
	for _, next := range deliver(a, escPressKey(a, typed("a")[0])) {
		deliver(a, next)
	}
	if a.currentView != ViewCorporateActions || a.corporateActions.filter != "LRCH" {
		t.Fatalf("setup: view %v, filter %q; want Corporate Actions with the LRCH filter",
			a.currentView, a.corporateActions.filter)
	}
	return a, secs
}

// TestEscClearsAKeptCorporateActionFilter: a filter set by the drill-in from
// Securities, or typed and kept with Enter, is cleared by Esc, which keeps
// the cursor on the action it was on and stays; a second Esc goes back. Esc
// while the filter is typed clears it too. Esc showed the view before, and
// kept the filter.
func TestEscClearsAKeptCorporateActionFilter(t *testing.T) {
	a, secs := escCorporateActionsApp(t)
	if got := len(a.corporateActions.filtered()); got != 1 {
		t.Fatalf("the LRCH filter shows %d actions, want 1", got)
	}
	if all := a.corporateActions.data.actions; len(all) != 2 || all[0].SecurityID == secs["LRCH"].ID {
		t.Fatal("setup: the LRCH split must not be first in the full list")
	}

	press(a, escKey)
	if a.currentView != ViewCorporateActions || a.corporateActions.filter != "" {
		t.Fatalf("view %v, filter %q after Esc on the drill-in filter; want Corporate Actions with no filter",
			a.currentView, a.corporateActions.filter)
	}
	if got := len(a.corporateActions.filtered()); got != 2 {
		t.Errorf("%d actions show after Esc, want both", got)
	}
	if sel := a.corporateActions.selected(); sel == nil || sel.SecurityID != secs["LRCH"].ID {
		t.Errorf("the cursor is on %v after Esc, want the LRCH split", sel)
	}

	press(a, typed("/brch")...)
	press(a, escEnterKey)
	if a.corporateActions.filter != "brch" || a.corporateActions.filterEditing {
		t.Fatalf("filter %q, editing %v after Enter; want the kept filter", a.corporateActions.filter, a.corporateActions.filterEditing)
	}
	press(a, escKey)
	if a.currentView != ViewCorporateActions || a.corporateActions.filter != "" {
		t.Errorf("view %v, filter %q after Esc on a typed filter; want Corporate Actions with no filter",
			a.currentView, a.corporateActions.filter)
	}

	press(a, typed("/brch")...)
	press(a, escKey)
	if a.currentView != ViewCorporateActions || a.corporateActions.filter != "" || a.corporateActions.filterEditing {
		t.Errorf("view %v, filter %q, editing %v after Esc while typing; want no filter",
			a.currentView, a.corporateActions.filter, a.corporateActions.filterEditing)
	}

	press(a, escKey)
	if a.currentView != ViewSecurities {
		t.Errorf("view = %v after Esc with no filter, want Securities, where the drill-in came from", a.currentView)
	}
}
