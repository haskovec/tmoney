package tui

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/reconciliation"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// A restore replaces the rows of the open file, and File > Open shows the rows
// of another file. Both run as a command, so the user can open a dialog, or
// work in a view, while they run. When they land, what the App holds names
// rows that are gone: the dialogs, the selection, the pending IDs, and the
// state of each view. These tests check that both drop all of it (HIGH-39).

// fictionalSafetyBackup is the safety backup that a test restore names.
const fictionalSafetyBackup = "fictional-r.tdb.backup.2026-01-01T09-00-00"

// restoredApp opens a file, lets show open a surface or set state on it, and
// lands a restore of that file, as the program does.
func restoredApp(t *testing.T, i int, show func(*App)) *App {
	t.Helper()
	database, _ := dbtest.NewFile(t, fmt.Sprintf("fictional-r%d.tdb", i))
	a := NewApp(database, &config.Config{})
	closeAll(t, a)
	if show != nil {
		show(a)
	}
	a.Update(restoreConfirmedMsg{db: database, safetyBackupPath: fictionalSafetyBackup})
	return a
}

// noteSays reports whether a notification contains text.
func noteSays(a *App, text string) bool {
	for _, n := range a.statusbar.Notifications() {
		if strings.Contains(n.Text, text) {
			return true
		}
	}
	return false
}

// TestARestoreClosesEveryDialogOfTheOldRows: each surface of a file is open
// when a restore of that file lands. Its IDs, its data and its Save belong to
// the rows before the restore, so the restore closes it, leaves none of its
// state behind, and says so.
func TestARestoreClosesEveryDialogOfTheOldRows(t *testing.T) {
	want := modalStateSnapshot(restoredApp(t, 0, nil))
	setters := surfaceSetters()
	for i, e := range newModalTestApp().modals() {
		if keptAtASwitch[e.name] {
			continue
		}
		t.Run(e.name, func(t *testing.T) {
			a := restoredApp(t, i+1, setters[e.name])

			if front := a.frontmostModal(); front != nil {
				t.Errorf("%q is still open after a restore of its file (frontmost: %q)", e.name, front.name)
			}
			if left := diffSnapshots(want, modalStateSnapshot(a)); len(left) > 0 {
				slices.Sort(left)
				t.Errorf("the restore left state of %q behind: %v", e.name, left)
			}
			if !noteSays(a, restoreClosedADialog) {
				t.Errorf("notifications = %v, want one that says the dialog closed at the restore",
					a.statusbar.Notifications())
			}
		})
	}
}

// TestARestoreKeepsTheSurfacesOfNoFile: Help and About show nothing of a file,
// so they stay open at a restore, and it does not say that a dialog closed.
func TestARestoreKeepsTheSurfacesOfNoFile(t *testing.T) {
	setters := surfaceSetters()
	a := restoredApp(t, 0, func(a *App) {
		for name := range keptAtASwitch {
			setters[name](a)
		}
	})
	for _, e := range a.modals() {
		if keptAtASwitch[e.name] && !e.modal.IsVisible() {
			t.Errorf("%q closed at a restore; it shows nothing of a file", e.name)
		}
	}
	if noteSays(a, restoreClosedADialog) {
		t.Error("the restore says that a dialog closed, but only Help and About were open")
	}
}

// TestARestoreOfAnotherFileKeepsTheDialogs: the restore of a file that is not
// the open one changes no row that the App shows, so a dialog stays open.
func TestARestoreOfAnotherFileKeepsTheDialogs(t *testing.T) {
	other := dbtest.New(t)
	a := NewApp(dbtest.New(t), &config.Config{})
	surfaceSetters()["transaction"](a)

	a.Update(restoreConfirmedMsg{db: other, safetyBackupPath: fictionalSafetyBackup})

	if !a.txn.IsVisible() {
		t.Error("the restore of another file closed the Transaction dialog of the open file")
	}
}

// fileChanges are the two ways that the rows under the App change.
var fileChanges = []struct {
	name string
	land func(t *testing.T, a *App)
}{
	{"switch", func(t *testing.T, a *App) {
		second, _ := dbtest.NewFile(t, "fictional-other.tdb")
		a.Update(fileDialogSavedMsg{db: second, path: second.Path()})
	}},
	{"restore", func(t *testing.T, a *App) {
		a.Update(restoreConfirmedMsg{db: a.db, safetyBackupPath: fictionalSafetyBackup})
	}},
}

// fillRowState sets the selection, the pending IDs, the resume in flight and
// each view state to values that name rows of the open file, as the views do
// when the user works in them. It returns the editRequest of the allocation
// report.
func fillRowState(a *App) int {
	id := types.NewID()
	tbl := widget.NewTable([]widget.Column{{Header: "Fictional", Width: 10}})
	acct := account.NewAccount("Fictional Checking", account.TypeChecking, "USD", types.ZeroMoney,
		types.MustParseDate("2020-01-01"))
	txn := &transaction.Transaction{ID: id, AccountID: acct.ID, Date: types.Today()}

	a.sidebar.SetAccounts([]*account.Account{acct})
	a.sidebar.SelectAccount(acct.ID)
	a.resumeInFlight = &resumeTarget{view: ViewRegister, account: acct.ID}
	a.pendingRegisterSelectID = id
	a.investmentEditTxnID = id
	a.investmentNewTxnSecurityID = id

	a.dashboard = dashboardViewState{
		data:             &dashboardData{},
		expandedAccounts: map[types.ID]bool{acct.ID: true},
		accountRows:      map[int]types.ID{3: acct.ID},
	}
	a.register = registerViewState{
		data:        &registerData{account: acct},
		table:       tbl,
		withBalance: registerColumns(true),
		shown:       []*transaction.Transaction{txn},
		searching:   true,
		query:       "fictional",
	}
	a.amortization = amortizationViewState{data: &amortizationViewData{account: acct}, table: tbl}
	a.scheduled = scheduledViewState{data: &scheduledViewData{}, table: tbl}
	a.reports = reportsViewState{
		data:       &reportsViewData{rtype: reportTypeAllocation},
		holdings:   holdingsViewState{table: tbl, refs: []holdingRef{{}}, split: tbl},
		allocation: allocationViewState{table: tbl, drill: tbl, classes: []security.AssetClass{security.AssetClass("Fictional")}, editRequest: 7},
	}
	a.reconciliation = reconciliationViewState{
		data:  &reconciliationViewData{account: acct, checkedIDs: map[types.ID]bool{id: true}},
		table: tbl,
	}
	a.securities = securityViewState{data: &securityViewData{}, table: tbl, pendingSelectID: id}
	a.prices = priceViewState{data: &priceViewData{}, table: tbl, listTable: tbl, clicks: &widget.ClickTracker{}}
	a.investmentRegister = investmentRegisterViewState{
		data:            &investmentRegisterData{account: acct},
		table:           tbl,
		filterSearching: true,
		filterQuery:     "fab",
		filterLockedSec: id,
		pendingSelectID: id,
		withBalance:     investmentRegisterColumns(true),
	}
	a.portfolio = portfolioViewState{
		data:          &portfolioViewData{account: acct},
		holdingsTable: tbl,
		lotsTable:     tbl,
		mode:          portfolioViewLots,
	}
	a.corporateActions = corporateActionViewState{
		data:          &corporateActionViewData{},
		table:         tbl,
		detail:        &investment.CorporateAction{},
		filter:        "FABR",
		filterEditing: true,
	}
	// Each view has a load in flight of the rows before (see loadOf).
	for _, s := range []*loadSeq{
		&a.dashboard.loads, &a.register.loads, &a.amortization.loads, &a.scheduled.loads,
		&a.scheduled.dueCounts, &a.reports.loads, &a.reconciliation.loads, &a.reconciliation.totals,
		&a.securities.loads, &a.prices.loads, &a.prices.charts, &a.prices.chartWaits, &a.investmentRegister.loads,
		&a.portfolio.loads, &a.portfolio.lots, &a.corporateActions.loads,
		&a.opening,
	} {
		s.tag()
	}
	return a.reports.allocation.editRequest
}

// newLoadsOnly fails when a load number in seqs is one of the rows before:
// not 0 (no load) and not a load tagged after before, which the reload of
// the new rows starts. It then sets each to 0, so that the test can compare
// the rest of the view state with the state of a view before its first load.
func newLoadsOnly(t *testing.T, view string, before loadSeq, seqs ...*loadSeq) {
	t.Helper()
	for _, s := range seqs {
		if *s != 0 && *s <= before {
			t.Errorf("the %s view still waits for load %d of the rows before", view, *s)
		}
		*s = 0
	}
}

// TestAFileChangeForgetsTheRowState: when another file opens, or a restore of
// the open file lands, nothing of the rows before stays: no selection, no
// pending ID, no resume in flight, and each view is as it was at the start.
// The e press of the allocation report keeps its number, one up, so its late
// reply opens no dialog.
func TestAFileChangeForgetsTheRowState(t *testing.T) {
	for i, change := range fileChanges {
		t.Run(change.name, func(t *testing.T) {
			database, _ := dbtest.NewFile(t, fmt.Sprintf("fictional-v%d.tdb", i))
			a := NewApp(database, &config.Config{})
			closeAll(t, a)
			a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
			editRequest := fillRowState(a)
			before := loadSeq(loadCount.Load())

			change.land(t, a)

			if id := a.sidebar.SelectedAccountID(); !id.IsNil() {
				t.Errorf("the sidebar still selects account %s of the rows before", id)
			}
			if a.opening != 0 {
				t.Error("a dialog of the rows before can still open")
			}
			if a.resumeInFlight != nil {
				t.Errorf("the resume of the rows before is still in flight: %+v", a.resumeInFlight)
			}
			for name, id := range map[string]types.ID{
				"pendingRegisterSelectID":    a.pendingRegisterSelectID,
				"investmentEditTxnID":        a.investmentEditTxnID,
				"investmentNewTxnSecurityID": a.investmentNewTxnSecurityID,
			} {
				if !id.IsNil() {
					t.Errorf("%s = %s, a row of the rows before; want none", name, id)
				}
			}
			// The reload of the new rows starts loads of its own.
			dash, reg, amort, sched := a.dashboard, a.register, a.amortization, a.scheduled
			reps, recon, secs, prices := a.reports, a.reconciliation, a.securities, a.prices
			inv, port, acts := a.investmentRegister, a.portfolio, a.corporateActions
			newLoadsOnly(t, "dashboard", before, &dash.loads)
			newLoadsOnly(t, "register", before, &reg.loads)
			newLoadsOnly(t, "amortization", before, &amort.loads)
			newLoadsOnly(t, "scheduled", before, &sched.loads, &sched.dueCounts)
			newLoadsOnly(t, "reports", before, &reps.loads)
			newLoadsOnly(t, "reconciliation", before, &recon.loads, &recon.totals)
			newLoadsOnly(t, "securities", before, &secs.loads)
			newLoadsOnly(t, "prices", before, &prices.loads, &prices.charts, &prices.chartWaits)
			newLoadsOnly(t, "investmentRegister", before, &inv.loads)
			newLoadsOnly(t, "portfolio", before, &port.loads, &port.lots)
			newLoadsOnly(t, "corporateActions", before, &acts.loads)

			wantReports := reportsViewState{allocation: allocationViewState{editRequest: editRequest + 1}}
			for name, got := range map[string][2]any{
				"dashboard":          {dash, dashboardViewState{}},
				"register":           {reg, registerViewState{}},
				"amortization":       {amort, amortizationViewState{}},
				"scheduled":          {sched, scheduledViewState{}},
				"reports":            {reps, wantReports},
				"reconciliation":     {recon, reconciliationViewState{}},
				"securities":         {secs, securityViewState{}},
				"prices":             {prices, priceViewState{}},
				"investmentRegister": {inv, investmentRegisterViewState{}},
				"portfolio":          {port, portfolioViewState{}},
				"corporateActions":   {acts, corporateActionViewState{}},
			} {
				if !reflect.DeepEqual(got[0], got[1]) {
					t.Errorf("the %s view keeps state of the rows before: %+v", name, got[0])
				}
			}
		})
	}
}

// fictionalSplit is the data of the Corporate Actions view with one split of
// FABR.
func fictionalSplit(t *testing.T) *corporateActionViewData {
	t.Helper()
	secID := types.NewID()
	params, err := investment.SplitParams{Numerator: 2, Denominator: 1}.ToJSON()
	if err != nil {
		t.Fatal(err)
	}
	split := investment.NewCorporateAction(investment.ActionTypeSplit, secID,
		types.NewDate(2024, time.June, 1), params)
	return &corporateActionViewData{
		actions: []*investment.CorporateAction{split},
		secMap:  map[types.ID]*security.Security{secID: {Ticker: "FABR", Name: "Fabrikam Inc."}},
	}
}

// TestCorporateActionsAfterASwitchShowNoActionOfTheOldFile: the user looked at
// the Corporate Actions of a file, opened another file, and opens the view
// again. Until its load lands, the view showed the actions of the old file,
// and d deleted one of them through the services of the new file.
func TestCorporateActionsAfterASwitchShowNoActionOfTheOldFile(t *testing.T) {
	a := switchedApp(t, 0, func(a *App) {
		a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		a.corporateActions.data = fictionalSplit(t)
		a.corporateActions.buildTable()
		a.switchView(ViewCorporateActions)
	})

	if _, cmd := a.handleMenuAction(widget.MenuActionCorporateActions, ""); cmd == nil {
		t.Fatal("setup: Tools > Corporate Actions started no load")
	}

	got := ansi.Strip(a.View().Content)
	if strings.Contains(got, "FABR") {
		t.Errorf("before its load lands, Corporate Actions of the new file shows the split of FABR of the old file:\n%s", got)
	}
	if !strings.Contains(got, "Loading corporate actions") {
		t.Errorf("Corporate Actions, want the loading text until its load lands:\n%s", got)
	}
}

// TestReconciliationAfterARestoreShowsNoSessionOfTheOldRows: the user
// reconciled an account, restored the file from a backup, and starts a new
// reconciliation. Until its load lands, the view showed the session of the
// rows before the restore, and Enter finished that session.
func TestReconciliationAfterARestoreShowsNoSessionOfTheOldRows(t *testing.T) {
	old := account.NewAccount("Fictional Old Checking", account.TypeChecking, "USD", types.ZeroMoney,
		types.MustParseDate("2020-01-01"))
	a := restoredApp(t, 0, func(a *App) {
		a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		a.reconciliation.data = &reconciliationViewData{
			session:       reconciliation.NewSession(old.ID, types.NewDate(2025, time.March, 31), types.ZeroMoney),
			account:       old,
			checkedIDs:    map[types.ID]bool{},
			payeeNames:    map[types.ID]string{},
			categoryNames: map[types.ID]string{},
			accountNames:  map[types.ID]string{},
		}
		a.buildReconciliationTable()
		a.switchView(ViewReconciliation)
	})

	acct := account.NewAccount("Fictional New Checking", account.TypeChecking, "USD", types.ZeroMoney,
		types.MustParseDate("2020-01-01"))
	session := reconciliation.NewSession(acct.ID, types.NewDate(2025, time.April, 30), types.ZeroMoney)
	a.Update(reconciliationStartedMsg{session: session, account: acct, fileOf: a.fileOfOpen()})

	got := ansi.Strip(a.View().Content)
	if strings.Contains(got, old.Name) {
		t.Errorf("before its load lands, the new reconciliation shows the session of the rows before the restore:\n%s", got)
	}
	if !strings.Contains(got, "Loading reconciliation") {
		t.Errorf("Reconciliation, want the loading text until its load lands:\n%s", got)
	}
}

// TestGuard_AFileChangeForgetsEveryRowID: resetForNewDatabase gives each row
// ID and each load number on App (sidebarLoads) a new value. Reflection finds
// those fields and go/ast reads the assignments of the func, so an ID or a
// load number that is added to App later fails here until it is forgotten too.
func TestGuard_AFileChangeForgetsEveryRowID(t *testing.T) {
	var mustForget []string
	idType, seqType := reflect.TypeFor[types.ID](), reflect.TypeFor[loadSeq]()
	for f := range reflect.TypeFor[App]().Fields() {
		if f.Type == idType || f.Type == seqType {
			mustForget = append(mustForget, f.Name)
		}
	}
	if len(mustForget) < 4 {
		t.Fatalf("found only %d row IDs and load numbers on App (%v); the reflection rule no longer matches them",
			len(mustForget), mustForget)
	}

	assigned := assignedAppFields(t, "file_contents.go", "resetForNewDatabase")
	for _, name := range mustForget {
		if !assigned[name] {
			t.Errorf("resetForNewDatabase does not give App.%s a new value, so a file switch and a restore "+
				"leave state of the rows before in it", name)
		}
	}
}

// TestGuard_EveryViewStateIsReset: the reset of each view gives the state of
// that view, and no other, the value that a new App has. Reflection fills
// every field of each view state on App first, so a field that a view adds
// later, or a view state that no view resets, fails here.
func TestGuard_EveryViewStateIsReset(t *testing.T) {
	var states []string
	for f := range reflect.TypeFor[App]().Fields() {
		if f.Type.Kind() == reflect.Struct && strings.HasSuffix(f.Type.Name(), "ViewState") {
			states = append(states, f.Name)
		}
	}
	if len(states) != len(views()) {
		t.Errorf("App has %d view states (%v) and %d views; want one state for each view",
			len(states), states, len(views()))
	}

	resetBy := map[string]string{}
	for _, e := range views() {
		if e.reset == nil || e.onLeave == nil {
			t.Errorf("the %s view has no reset or no onLeave in allViews (views.go)", e.name)
			continue
		}
		a := newModalTestApp()
		before := map[string]any{}
		for _, name := range states {
			v := appField(a, name)
			fillValue(t, name, v)
			before[name] = v.Interface()
		}

		e.reset(a)

		// The number of the e press that waits stays, one up (reports).
		if e.id == ViewReports {
			if got := a.reports.allocation.editRequest; got != 2 {
				t.Errorf("editRequest after the reset = %d; want 2, one more than before", got)
			}
			a.reports.allocation.editRequest = 0
		}
		for _, name := range states {
			v := appField(a, name)
			if reflect.DeepEqual(v.Interface(), before[name]) {
				continue
			}
			if by, ok := resetBy[name]; ok {
				t.Errorf("the %s and %s views both reset App.%s", by, e.name, name)
			}
			resetBy[name] = e.name
			if !v.IsZero() {
				t.Errorf("the reset of the %s view leaves old state in App.%s: %+v", e.name, name, v.Interface())
			}
		}
	}
	for _, name := range states {
		if _, ok := resetBy[name]; !ok {
			t.Errorf("no view resets App.%s; its view needs a reset in allViews (views.go)", name)
		}
	}
}

// appField is the settable field name of a, also when it is not exported.
func appField(a *App, name string) reflect.Value {
	return settable(reflect.ValueOf(a).Elem().FieldByName(name))
}

// settable gives access to a field that is not exported.
func settable(v reflect.Value) reflect.Value {
	return reflect.NewAt(v.Type(), v.Addr().UnsafePointer()).Elem()
}

// fillValue sets v, and each field of a struct, to a value that is not zero.
// What a pointer, a map or a slice holds stays empty. It stops the test at a
// kind that it does not know: a reset that leaves such a field would go
// unseen.
func fillValue(t *testing.T, name string, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		for i := range v.NumField() {
			fillValue(t, name+"."+v.Type().Field(i).Name, settable(v.Field(i)))
		}
	case reflect.Array:
		for i := range v.Len() {
			fillValue(t, name, v.Index(i))
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Map:
		v.Set(reflect.MakeMap(v.Type()))
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
	case reflect.String:
		v.SetString("fictional")
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int:
		v.SetInt(1)
	case reflect.Uint8, reflect.Uint64:
		v.SetUint(1)
	default:
		t.Fatalf("fillValue does not know %s (%v); teach it that kind", name, v.Type())
	}
}

// assignedAppFields returns the App fields that function fn of file assigns
// whole (a.field = ...).
func assignedAppFields(t *testing.T, file, fn string) map[string]bool {
	t.Helper()
	parsed, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	out := make(map[string]bool)
	for _, decl := range parsed.Decls {
		fd, ok := decl.(*ast.FuncDecl)
		if !ok || fd.Name.Name != fn {
			continue
		}
		ast.Inspect(fd.Body, func(n ast.Node) bool {
			as, ok := n.(*ast.AssignStmt)
			if !ok {
				return true
			}
			for _, lhs := range as.Lhs {
				if sel, ok := lhs.(*ast.SelectorExpr); ok {
					if recv, ok := sel.X.(*ast.Ident); ok && recv.Name == "a" {
						out[sel.Sel.Name] = true
					}
				}
			}
			return true
		})
	}
	if len(out) == 0 {
		t.Fatalf("found no assignment in %s of %s; the guard cannot see the helper", fn, file)
	}
	return out
}
