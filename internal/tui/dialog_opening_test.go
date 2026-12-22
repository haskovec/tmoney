package tui

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// pressKey sends one key through Update and returns the command of it.
func pressKey(a *App, k tea.KeyPressMsg) tea.Cmd {
	_, cmd := a.Update(k)
	return cmd
}

func pressRune(a *App, r rune) tea.Cmd { return pressKey(a, typed(string(r))[0]) }

// pickMenu picks the item of action in its menu with Enter.
func pickMenu(t *testing.T, a *App, action widget.MenuAction) tea.Cmd {
	t.Helper()
	for i, m := range a.menubar.Menus() {
		for j, item := range m.Items {
			if item.Action == action {
				a.menubar.ActivateMenu(i)
				a.menubar.SetItemCursor(j)
				return pressKey(a, enterKey())
			}
		}
	}
	t.Fatalf("no menu has the action %v", action)
	return nil
}

// loadedDialog is a dialog that opens when a load lands. open presses the
// keys that ask for it and returns the load.
type loadedDialog struct {
	name string // as in the test output
	want string // the name of the modal (see App.modals)
	view View
	open func(t *testing.T, a *App) tea.Cmd
}

func loadedDialogs() []loadedDialog {
	key := func(r rune) func(*testing.T, *App) tea.Cmd {
		return func(_ *testing.T, a *App) tea.Cmd { return pressRune(a, r) }
	}
	enter := func(_ *testing.T, a *App) tea.Cmd { return pressKey(a, enterKey()) }
	menu := func(action widget.MenuAction) func(*testing.T, *App) tea.Cmd {
		return func(t *testing.T, a *App) tea.Cmd { t.Helper(); return pickMenu(t, a, action) }
	}
	newInvestment := func(typ investment.TransactionType) func(*testing.T, *App) tea.Cmd {
		return func(t *testing.T, a *App) tea.Cmd {
			t.Helper()
			pressRune(a, 'n')
			if a.investmentTypeSelector == nil {
				t.Fatal("n did not open the type selector")
			}
			a.investmentTypeSelector.Fields()[0].SelectedIndex =
				slices.Index(investmentTransactionTypeOptions(), typ.DisplayName())
			pressKey(a, tea.KeyPressMsg{Code: tea.KeyTab}) // to OK
			return pressKey(a, enterKey())
		}
	}
	return []loadedDialog{
		{"new transaction", "transaction", ViewRegister, key('n')},
		{"edit transaction", "transaction", ViewRegister, enter},
		{"transfer", "transfer", ViewRegister, key('t')},
		{"new schedule", "scheduled", ViewScheduled, key('n')},
		{"new scheduled transfer", "scheduled", ViewScheduled, key('t')},
		{"edit schedule", "scheduled", ViewScheduled, key('e')},
		{"schedule preview", "schedulePreview", ViewScheduled, enter},
		{"new account", "account", ViewRegister, menu(widget.MenuActionNewAccount)},
		{"edit account", "account", ViewRegister, menu(widget.MenuActionEditAccount)},
		{"loan wizard", "loanWizard", ViewRegister, menu(widget.MenuActionNewLoan)},
		{"paycheck wizard", "paycheckWizard", ViewRegister, menu(widget.MenuActionNewPaycheckSchedule)},
		{"import", "import", ViewRegister, menu(widget.MenuActionImportTransactions)},
		{"link transfers", "linkTransfers", ViewRegister, menu(widget.MenuActionLinkTransfers)},
		{"stock split", "stockSplit", ViewSecurities, key('s')},
		{"merger", "merger", ViewSecurities, key('m')},
		{"spin-off", "spinOff", ViewSecurities, key('o')},
		{"buy", "buy", ViewInvestmentRegister, newInvestment(investment.TransactionTypeBuy)},
		{"sell", "sell", ViewInvestmentRegister, newInvestment(investment.TransactionTypeSell)},
		{"dividend", "dividend", ViewInvestmentRegister, newInvestment(investment.TransactionTypeDividend)},
		{"reinvested dividend", "dividend", ViewInvestmentRegister, newInvestment(investment.TransactionTypeReinvestDividend)},
		{"fee liquidation", "feeLiquidation", ViewInvestmentRegister, newInvestment(investment.TransactionTypeFeeLiquidation)},
		{"transfer cash", "transfer", ViewInvestmentRegister, newInvestment(investment.TransactionTypeTransferCash)},
		{"transfer shares", "transferShares", ViewInvestmentRegister, newInvestment(investment.TransactionTypeTransferShares)},
	}
}

// newOpeningFixture shows view, with a row for each dialog that needs one. The
// table of the view has the focus. All names and amounts are fictional.
func newOpeningFixture(t *testing.T, view View) *raceFixture {
	t.Helper()
	f := newRaceFixture(t)
	a := f.app
	a.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	acct := f.checking[0].ID
	amount := types.MustNewMoney("-12.34")
	// An opposite pair in two accounts, which Link Transfers finds.
	for _, txn := range []*transaction.Transaction{
		transaction.NewTransaction(acct, types.Today(), amount),
		transaction.NewTransaction(f.checking[1].ID, types.Today(), amount.Neg()),
	} {
		if err := a.services.Transaction.Create(txn); err != nil {
			t.Fatal(err)
		}
	}
	st := scheduled.NewTransactionWithAmount(acct, scheduled.FrequencyMonthly, types.Today(), amount)
	if err := a.services.Scheduled.Create(st); err != nil {
		t.Fatal(err)
	}
	runCmd(t, a, a.loadSidebarData(), 1)
	a.sidebar.SelectAccount(acct)
	a.switchView(view)
	switch view {
	case ViewRegister:
		runCmd(t, a, a.loadRegisterData(acct), 1)
		a.focusRegisterTable(a.register.table)
	case ViewScheduled:
		runCmd(t, a, a.loadScheduledViewData(), 1)
	case ViewSecurities:
		runCmd(t, a, a.loadSecurityViewData(), 1)
	case ViewInvestmentRegister:
		a.sidebar.SelectAccount(f.invest.ID)
		runCmd(t, a, a.investmentRegister.load(a.investmentRegisterDeps(), f.invest.ID), 1)
		a.focusRegisterTable(a.investmentRegister.table)
	}
	return f
}

// frontName is the name of the modal in front, "" for none.
func frontName(a *App) string {
	if e := a.frontmostModal(); e != nil {
		return e.name
	}
	return ""
}

// reply runs the load of a dialog and returns its message.
func reply(t *testing.T, cmd tea.Cmd) tea.Msg {
	t.Helper()
	if cmd == nil {
		t.Fatal("the keys started no load")
	}
	msg := cmd()
	if m, ok := msg.(errMsg); ok {
		t.Fatalf("the load failed: %v", m.err)
	}
	return msg
}

// closeMenu closes the menu bar, which some menu items leave open.
func closeMenu(a *App) {
	if a.menubar.IsActive() {
		pressKey(a, escKey)
	}
}

// eachLoadedDialog runs test for each dialog on an App that shows its view.
func eachLoadedDialog(t *testing.T, test func(t *testing.T, f *raceFixture, d loadedDialog)) {
	t.Helper()
	for _, d := range loadedDialogs() {
		t.Run(d.name, func(t *testing.T) { test(t, newOpeningFixture(t, d.view), d) })
	}
}

// The user asks for a dialog twice before the first load lands. In each order
// of the replies the dialog opens, and the second reply does not replace the
// dialog that the user already works in.
func TestLoadedDialog_ASecondLoadDoesNotReplaceIt(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		a := f.app
		for _, order := range permutations(2) {
			cmds := []tea.Cmd{d.open(t, a), d.open(t, a)}
			msgs := []tea.Msg{reply(t, cmds[0]), reply(t, cmds[1])}
			worked := ""
			for _, i := range order {
				a.Update(msgs[i])
				if worked != "" {
					if got := a.View().Content; got != worked {
						t.Errorf("order %v: reply %d replaced the open dialog", order, i+1)
					}
				} else if frontName(a) == d.want {
					opened := a.View().Content
					pressKey(a, tea.KeyPressMsg{Code: tea.KeyTab})
					if worked = a.View().Content; worked == opened {
						t.Fatal("Tab changed nothing in the dialog, so the test cannot see a replacement")
					}
				}
			}
			if got := frontName(a); got != d.want {
				t.Fatalf("order %v: the modal in front is %q, want %q", order, got, d.want)
			}
			a.frontmostModal().close(a)
			closeMenu(a)
		}
	})
}

// The user goes to another view before the load lands: the dialog must not
// open there.
func TestLoadedDialog_DoesNotOpenInAnotherView(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		a := f.app
		load := d.open(t, a)
		closeMenu(a)
		pressRune(a, '1')
		if a.currentView != ViewDashboard {
			t.Fatalf("view = %v, want the dashboard", a.currentView)
		}
		a.Update(reply(t, load))
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog opened in another view", got)
		}
	})
}

// The user opens another account in the same view before the load lands.
func TestLoadedDialog_DoesNotOpenForAnotherAccount(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		if d.view != ViewRegister {
			t.Skip("an account of the sidebar opens another view")
		}
		a := f.app
		load := d.open(t, a)
		closeMenu(a)
		a.focusSidebar()
		if !a.sidebar.SetCursorToAccount(f.checking[1].ID) {
			t.Fatal("the sidebar does not show the second account")
		}
		pressKey(a, enterKey())
		if a.sidebar.SelectedAccountID() != f.checking[1].ID || a.currentView != ViewRegister {
			t.Fatal("Enter did not open the register of the second account")
		}
		a.Update(reply(t, load))
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog opened over the register of another account", got)
		}
	})
}

// Another surface is open when the load lands: the dialog must open neither
// over it nor under it, where it shows when the user closes the first.
func TestLoadedDialog_DoesNotOpenBesideAnother(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		a := f.app
		load := d.open(t, a)
		closeMenu(a)
		pressRune(a, '?')
		a.Update(reply(t, load))
		if got := frontName(a); got != "help" {
			t.Errorf("the modal in front is %q, want the help", got)
		}
		pressKey(a, escKey)
		if got := frontName(a); got != "" {
			t.Errorf("the %s dialog opened under the help", got)
		}
	})
}

// The user asks for one dialog and then for a different one. Only the second
// opens, in each order of the replies.
func TestLoadedDialog_OnlyTheLastOneAskedForOpens(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		a := f.app
		other, action := "loanWizard", widget.MenuActionNewLoan
		if d.want == other {
			other, action = "paycheckWizard", widget.MenuActionNewPaycheckSchedule
		}
		for _, order := range permutations(2) {
			load := d.open(t, a)
			closeMenu(a)
			msgs := []tea.Msg{reply(t, load), reply(t, pickMenu(t, a, action))}
			for _, i := range order {
				a.Update(msgs[i])
			}
			if got := frontName(a); got != other {
				t.Fatalf("order %v: the modal in front is %q, want %q", order, got, other)
			}
			a.frontmostModal().close(a)
			if e := a.frontmostModal(); e != nil {
				t.Errorf("order %v: the %s dialog opened too", order, e.name)
				e.close(a)
			}
		}
	})
}

// A key that opens nothing and moves nothing does not cancel the dialog.
func TestLoadedDialog_OpensAfterAnUnrelatedKey(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		load := d.open(t, f.app)
		pressKey(f.app, tea.KeyPressMsg{Code: tea.KeyDown})
		f.app.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
		f.app.Update(reply(t, load))
		if got := frontName(f.app); got != d.want {
			t.Errorf("the modal in front is %q, want %q", got, d.want)
		}
	})
}

// The first load of the sidebar selects an account. That is not a move of the
// user, so it does not cancel a dialog.
func TestLoadedDialog_TheFirstAccountIsNoMove(t *testing.T) {
	a := newRaceFixture(t).app
	acct := account.NewAccount("Rowan Fictional", account.TypeChecking, "USD", types.ZeroMoney, types.Today())
	load := pickMenu(t, a, widget.MenuActionNewAccount)
	at := a.place()
	a.sidebar.SetAccounts([]*account.Account{acct})
	a.sidebar.SelectAccount(acct.ID)
	a.cancelStaleOpening(at)
	a.Update(reply(t, load))
	if got := frontName(a); got != "account" {
		t.Errorf("the modal in front is %q, want account", got)
	}
}

// The confirmation of a merger takes y as Merge, so it must not come up over
// another dialog, where the user can be typing. It has a higher rank than the
// spin-off dialog (see App.modals).
func TestMergerConfirm_DoesNotOpenOverAnother(t *testing.T) {
	a, secs := newAppWithSecurities(t, "ONE", "TWO")
	a.mergerConfirm.params = &mergerConfirmParams{sourceSecurityID: secs[0].ID, targetSecurityID: secs[1].ID, mergerDate: types.MustParseDate("2024-07-26")}
	load := a.loadMergerConfirmData()
	runCmd(t, a, pickMenu(t, a, widget.MenuActionSpinOff), 1)
	a.Update(reply(t, load))
	if got := frontName(a); got != "spinOff" {
		t.Errorf("the modal in front is %q, want spinOff", got)
	}
}

// importStep is a step of the import that a preview opens, and a file that
// brings it.
type importStep struct {
	name string
	step importDialogStep
	csv  string
}

func importPreviewSteps() []importStep {
	return []importStep{
		{"confirm", importStepConfirm, "Date,Amount,Payee\n2024-03-01,-5.00,Fictional Coffee\n"},
		{"source picker", importStepSourcePicker,
			"Date,Account,Amount,Payee\n2024-03-01,Cedar,-5.00,Fictional Coffee\n2024-03-02,Juniper,-6.00,Fictional Tea\n"},
	}
}

// openImportOptions opens the import options with a file of csv filled in and
// the focus on Preview.
func openImportOptions(t *testing.T, a *App, csv string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "fictional.csv")
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}
	a.Update(reply(t, pickMenu(t, a, widget.MenuActionImportTransactions)))
	if !a.importer.IsVisible() {
		t.Fatal("the import options did not open")
	}
	fields := a.importer.dlg.Fields()
	fields[0].Value = path
	for range fields {
		pressKey(a, tea.KeyPressMsg{Code: tea.KeyTab})
	}
}

// The import options stay open while a preview runs. When the user closes them
// before it lands, the next step must not open: Enter there runs the import.
func TestImportPreview_DoesNotOpenAfterEsc(t *testing.T) {
	for _, tc := range importPreviewSteps() {
		t.Run(tc.name, func(t *testing.T) {
			a := newOpeningFixture(t, ViewRegister).app
			openImportOptions(t, a, tc.csv)
			preview := pressKey(a, enterKey())
			pressKey(a, escKey)
			a.Update(reply(t, preview))
			if got := frontName(a); got != "" {
				t.Errorf("the %s dialog opened after Esc", got)
			}

			// Nor over the options of a new import.
			openImportOptions(t, a, tc.csv)
			a.Update(reply(t, preview))
			if got := a.importer.state.step; got != importStepOptions {
				t.Errorf("the import is at step %v, want the options of the new import", got)
			}
		})
	}
}

// Enter pressed twice starts two previews. In each order of the replies the
// next step opens once, and the second reply does not replace it.
func TestImportPreview_ASecondOneDoesNotReplaceTheNextStep(t *testing.T) {
	for _, tc := range importPreviewSteps() {
		t.Run(tc.name, func(t *testing.T) {
			a := newOpeningFixture(t, ViewRegister).app
			for _, order := range permutations(2) {
				openImportOptions(t, a, tc.csv)
				options := a.importer.dlg
				cmds := []tea.Cmd{pressKey(a, enterKey()), pressKey(a, enterKey())}
				msgs := []tea.Msg{reply(t, cmds[0]), reply(t, cmds[1])}
				next := options
				for _, i := range order {
					a.Update(msgs[i])
					if next != options && a.importer.dlg != next {
						t.Errorf("order %v: reply %d replaced the open step", order, i+1)
					}
					next = a.importer.dlg
				}
				if got := a.importer.state.step; got != tc.step {
					t.Errorf("order %v: the import is at step %v, want %v", order, got, tc.step)
				}
				a.closeImportDialog()
			}
		})
	}
}

// The load of a dialog fails after the user left the place that they asked for
// it from. They wait for that dialog no more, so its error does not show. The
// error of a load that they still wait for does.
func TestLoadedDialog_TheErrorOfACancelledLoadDoesNotShow(t *testing.T) {
	eachLoadedDialog(t, func(t *testing.T, f *raceFixture, d loadedDialog) {
		if d.name == "new account" {
			t.Skip("the load reads nothing, so it cannot fail")
		}
		a := f.app
		cancelled := d.open(t, a)
		closeMenu(a)
		again := d.open(t, a)
		closeMenu(a)
		if err := a.db.CloseForGood(); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			load  tea.Cmd
			shows bool
		}{{cancelled, false}, {again, true}} {
			msg := tc.load()
			if _, ok := msg.(errMsg); !ok {
				t.Fatalf("the load on a closed file gave %T, want an errMsg", msg)
			}
			a.Update(msg)
			if got := a.err != nil; got != tc.shows {
				t.Errorf("the error shows = %v (%v), want %v", got, a.err, tc.shows)
			}
			a.err = nil
		}
	})
}

// A load for a dialog that also writes, and fails to, shows its error always.
func TestCancelledOpening_AFailedWriteShows(t *testing.T) {
	a := newRaceFixture(t).app
	load := a.opening.tag()
	a.opening = 0
	a.Update(errMsg{err: os.ErrPermission, wrote: a.fileOfOpen(), load: load})
	if a.err == nil {
		t.Error("the error of the write does not show")
	}
}

// A loan payment that cannot be computed gives a notice in place of the
// preview. When the user no longer waits for the preview, there is no notice.
// A schedule that the load completed (paid off) always gives one.
func TestSchedulePreviewLoanBlocked_AfterACancel(t *testing.T) {
	for _, paidOff := range []bool{false, true} {
		a := newRaceFixture(t).app
		load := a.opening.tag()
		a.opening = 0
		msg := schedulePreviewLoanBlockedMsg{paidOff: true, fileOf: a.fileOfOpen()}
		if !paidOff {
			msg = schedulePreviewLoanBlockedMsg{err: os.ErrInvalid, fileOf: a.fileOfOpen(), loadOf: load}
		}
		a.Update(msg)
		if got := a.statusbar.Toast() != nil; got != paidOff {
			t.Errorf("paidOff = %v: a notice shows = %v", paidOff, got)
		}
	}
}

func TestImportPreview_TheErrorOfACancelledOneDoesNotShow(t *testing.T) {
	a := newOpeningFixture(t, ViewRegister).app
	for _, cancel := range []bool{true, false} {
		openImportOptions(t, a, "Date,Amount\n")
		a.importer.dlg.Fields()[0].Value = filepath.Join(t.TempDir(), "gone.csv")
		preview := pressKey(a, enterKey())
		if cancel {
			pressKey(a, escKey)
		}
		msg := preview()
		if _, ok := msg.(errMsg); !ok {
			t.Fatalf("the preview of a missing file gave %T, want an errMsg", msg)
		}
		a.Update(msg)
		if got := a.err == nil; got != cancel {
			t.Errorf("cancel = %v: the error is %v", cancel, a.err)
		}
	}
}
