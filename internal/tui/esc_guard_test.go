package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// The global Esc in handleKeyPress asks the key handler of the view first, and
// goes back to the view before only when the handler did not take the key
// (viewEntry.onKey). The Portfolio's lot detail had an Esc branch that the
// global Esc did not ask, so Esc left the view and the lot detail never closed
// (HIGH-41). This guard finds each Esc branch in the package and requires that
// its route is known; TestGuard_EscLeavesAViewWithNoLevelOpen requires that a
// view lets go of Esc.

// escRoute is how Esc gets to a function that has an Esc branch.
type escRoute int

const (
	// escRouteModal: a modal surface. frontmostModal gives it every key
	// before the global keys.
	escRouteModal escRoute = iota
	// escRouteSearch: a search or a filter being typed. The view's searching
	// is true, and searchKeyHandler gives it every key before the global keys.
	escRouteSearch
	// escRouteView: a view's key handler. The global Esc asks it first.
	escRouteView
	// escRouteRouting: the key routing itself, the key map, the menu bar
	// (which takes every key while it is active) and the Reconciliation view
	// (which takes every key but quit and help).
	escRouteRouting
)

// escBranch is the route of one function with an Esc branch, and the view
// that the route goes through, for escRouteSearch and escRouteView.
type escBranch struct {
	route escRoute
	view  View
}

// escBranchRoutes is each function of the package that has an Esc branch,
// by its name as escBranchFuncs gives it. A new Esc branch fails the guard
// until it is listed here.
var escBranchRoutes = map[string]escBranch{
	"defaultKeyMap":                               {route: escRouteRouting},
	"App.handleKeyPress":                          {route: escRouteRouting},
	"App.handleMenuKeys":                          {route: escRouteRouting},
	"App.handleReconciliationKeys":                {route: escRouteRouting},
	"App.handleHelpOverlayKey":                    {route: escRouteModal},
	"App.handleKeyWhileSaving":                    {route: escRouteModal},
	"App.handleMergerConfirmKey":                  {route: escRouteModal},
	"App.handleSchedulePreviewMultiLineKey":       {route: escRouteModal},
	"PaycheckWizard.HandleKey":                    {route: escRouteModal},
	"PaycheckWizard.handleComboNavigationKey":     {route: escRouteModal},
	"SplitDialog.HandleKey":                       {route: escRouteModal},
	"SplitDialog.handlePickerNavigationKey":       {route: escRouteModal},
	"App.handleRegisterSearchKey":                 {route: escRouteSearch, view: ViewRegister},
	"investmentRegisterViewState.handleSearchKey": {route: escRouteSearch, view: ViewInvestmentRegister},
	"priceViewState.handleSearchKey":              {route: escRouteSearch, view: ViewPrices},
	"App.handleSecuritySearchKey":                 {route: escRouteSearch, view: ViewSecurities},
	"App.handleRegisterKeys":                      {route: escRouteView, view: ViewRegister},
	"App.handleInvestmentRegisterKeys":            {route: escRouteView, view: ViewInvestmentRegister},
	"App.handlePriceDetailKeys":                   {route: escRouteView, view: ViewPrices},
	"App.handlePortfolioKeys":                     {route: escRouteView, view: ViewPortfolio},
	"App.handleSecurityViewKeys":                  {route: escRouteView, view: ViewSecurities},
	"App.handleCorporateActionViewKeys":           {route: escRouteView, view: ViewCorporateActions},
	"reportsViewState.handleHoldingsKey":          {route: escRouteView, view: ViewReports},
	"reportsViewState.handleAllocationKey":        {route: escRouteView, view: ViewReports},
}

// TestGuard_EveryEscBranchIsReached: each function of the package that has
// an Esc branch is in escBranchRoutes, and each listed function still has
// one. A search handler needs the view's searching: else a global key takes
// the key first.
func TestGuard_EveryEscBranchIsReached(t *testing.T) {
	found := map[string]bool{}
	for _, path := range productionGoFiles(t) {
		for _, name := range escBranchFuncs(t, readSourceFile(t, path)) {
			found[name] = true
		}
	}
	if len(found) == 0 {
		t.Fatal("no Esc branch found in the package, so this guard would pass vacuously")
	}
	for _, name := range slices.Sorted(maps.Keys(found)) {
		b, ok := escBranchRoutes[name]
		if !ok {
			t.Errorf("%s has an Esc branch that escBranchRoutes does not list; list it "+
				"with the route that brings Esc to it", name)
			continue
		}
		e, ok := viewFor(b.view)
		switch {
		case b.route == escRouteView && !ok:
			t.Errorf("%s is the Esc branch of %v, which is not a view", name, b.view)
		case b.route == escRouteSearch && (!ok || e.searching == nil):
			t.Errorf("%s is the search Esc branch of the %v view, which has no searching: "+
				"the global Esc takes the key first, so the branch never runs", name, b.view)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(escBranchRoutes)) {
		if !found[name] {
			t.Errorf("escBranchRoutes lists %s, which has no Esc branch now; remove it", name)
		}
	}
}

// TestGuard_EscLeavesAViewWithNoLevelOpen: a view with no level open inside
// it does not take Esc, before its first load and with its rows on screen.
// Else the global Esc never goes back, and the view has no way out. The
// Reconciliation view takes every key and leaves by its own Esc.
func TestGuard_EscLeavesAViewWithNoLevelOpen(t *testing.T) {
	esc := tea.KeyPressMsg{Code: tea.KeyEscape}
	for _, e := range views() {
		if e.id == ViewReconciliation {
			continue
		}
		for _, state := range []struct {
			name string
			set  func(*App)
		}{
			{"before the first load", func(*App) {}},
			{"with rows on screen", func(a *App) { fillRowState(a); closeLevels(a) }},
		} {
			t.Run(e.name+" "+state.name, func(t *testing.T) {
				a := newModalTestApp()
				a.currentView = e.id
				state.set(a)
				if handled, _ := e.onKey(a, esc); handled {
					t.Errorf("the %s view takes Esc with no level open, so Esc never leaves it", e.name)
				}
			})
		}
	}
}

// closeLevels closes each level that fillRowState opened inside a view.
func closeLevels(a *App) {
	a.register.resetSearch()
	a.investmentRegister.resetFilter()
	a.reports.closeDrillDowns()
	a.portfolio.mode = portfolioViewHoldings
	a.corporateActions.detail = nil
	a.corporateActions.filter = ""
	a.corporateActions.filterEditing = false
}

// escBranchFuncs returns the name of each function in src that has an Esc
// branch: a key.Matches with an Escape binding, or the text "esc". A method
// is named Type.Method; a func literal counts for the function around it.
func escBranchFuncs(t *testing.T, src string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), "src.go", src, 0)
	if err != nil {
		t.Fatalf("parse source: %v", err)
	}
	var out []string
	for _, d := range file.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || fd.Body == nil {
			continue
		}
		name := fd.Name.Name
		if fd.Recv != nil && len(fd.Recv.List) == 1 {
			name = receiverTypeName(fd.Recv.List[0].Type) + "." + name
		}
		has := false
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.CallExpr:
				sel, ok := v.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Matches" || len(v.Args) < 2 {
					return true
				}
				for _, arg := range v.Args[1:] {
					if s, ok := arg.(*ast.SelectorExpr); ok && s.Sel.Name == "Escape" {
						has = true
					}
				}
			case *ast.BasicLit:
				if v.Kind == token.STRING && (v.Value == `"esc"` || v.Value == "`esc`") {
					has = true
				}
			}
			return !has
		})
		if has {
			out = append(out, name)
		}
	}
	return out
}

// TestGuard_EscSelfTest_Finder proves that the finder sees both forms of an
// Esc branch, names methods by their receiver type, counts a func literal for
// the function around it, and skips a comment and another binding.
func TestGuard_EscSelfTest_Finder(t *testing.T) {
	got := escBranchFuncs(t, `package tui

func (a *App) viewKeys(msg tea.KeyPressMsg) {
	if key.Matches(msg, a.keys.Escape) {
	}
}

func (s *fooState) handleKey(msg tea.KeyPressMsg, keys keyMap) {
	switch {
	case key.Matches(msg, keys.Up, keys.Escape):
	}
}

func (d Dialog) HandleKey(msg tea.KeyPressMsg) {
	switch msg.String() {
	case "esc":
	}
}

func outer() func() {
	return func() { _ = key.Matches(msg, k.Escape) }
}

// "esc" in a comment is not a branch.
func (a *App) other(msg tea.KeyPressMsg) {
	_ = key.Matches(msg, a.keys.Enter)
	_ = "escape"
}
`)
	want := []string{"App.viewKeys", "fooState.handleKey", "Dialog.HandleKey", "outer"}
	if !slices.Equal(got, want) {
		t.Errorf("Esc branches = %v, want %v", got, want)
	}
}
