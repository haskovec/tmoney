// Package tui provides the terminal user interface for TMoney.
package tui

import (
	"os"
	"os/signal"
	"syscall"
	"time"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/termimg"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/theme"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// View represents the current view being displayed.
type View int

const (
	// ViewDashboard shows the main dashboard with net worth and scheduled transactions.
	ViewDashboard View = iota
	// ViewRegister shows the account transaction register.
	ViewRegister
	// ViewScheduled shows scheduled transactions.
	ViewScheduled
	// ViewReports shows reports.
	ViewReports
	// ViewReconciliation shows the reconciliation view.
	ViewReconciliation
	// ViewSecurities shows the security management view.
	ViewSecurities
	// ViewPrices shows the price management view.
	ViewPrices
	// ViewInvestmentRegister shows the investment account transaction register.
	ViewInvestmentRegister
	// ViewPortfolio shows the investment account portfolio (holdings) view.
	ViewPortfolio
	// ViewCorporateActions shows the global corporate-action register.
	ViewCorporateActions
	// ViewAmortization shows a loan account's live amortization projection.
	ViewAmortization
)

// String returns the display name of the view, from the view table.
func (v View) String() string {
	if e, ok := viewFor(v); ok && e.name != "" {
		return e.name
	}
	return "Unknown"
}

// App is the main TUI application model.
type App struct {
	// Database connection
	db *db.DB
	// left are the files that the App left and that are not closed and backed
	// up yet, or on which a write, a backup, a restore or a load still runs.
	// File > Open of such a file, File > New at its path when no file is
	// there, and quit wait for that work (see takeFile, submitNewFile and
	// shutdown). A file leaves the list when it is let go (see fileReleased).
	left []*leftFile
	// filesInFlight are the paths of the File > New and Open commands that
	// have not reported yet; see startFileOperation.
	filesInFlight []string
	// restoring is the handle of the open file while a restore of it runs,
	// from the Yes until the file is open again on a new handle, or until the
	// restore or that open fails. The input waits meanwhile (see
	// refusedDuringRestore).
	restoring *db.DB
	// restoreWaitNotifID is the status-bar notification of an input that the
	// restore refused. It goes when the wait ends (endRestore).
	restoreWaitNotifID int

	// Current view state
	currentView  View
	previousView View

	// Terminal dimensions
	width  int
	height int

	// Application state
	ready    bool
	quitting bool

	// resumeExe is the program the resume report names (resumeExecutable),
	// or "" for no report. Run sets it.
	resumeExe string
	// pendingResume is the screen that the --resume value asks for, until
	// Init starts it (see setResume and startResume).
	pendingResume *resumeTarget
	// resumeInFlight is that screen from the start of the resume until it
	// opens, fails, or the user leaves the Dashboard (see resumeValue).
	resumeInFlight *resumeTarget
	err            error

	// loads are the loads that run now; a switch of the view or the file, and
	// the quit, cancel them (see asLoad).
	loads loadScope

	// widget.Styles
	styles widget.Styles

	// Components
	sidebar   *sidebar.Sidebar
	menubar   *widget.MenuBar
	statusbar *widget.StatusBar
	// sidebarLoads orders the loads of the sidebar's accounts (see loadOf).
	sidebarLoads loadSeq
	// opening orders the loads that open a dialog (see dialog_opening.go).
	opening loadSeq
	// saving is the save that the open dialog waits for (see dialog_save.go).
	saving dialogSave

	// services is every service and repository the TUI reaches, bound to the
	// open database. It is ONE field on purpose: switchDatabase re-points it
	// with a single assignment, so a newly added service cannot be left bound
	// to the previous file (the bug TestSwitchDatabase_RepointsEveryService
	// exists for). Held by value so a zero App hands out nil services rather
	// than panicking; ~700 test literals rely on that.
	//
	// Transfers go through services.Transfer rather than branching between
	// Transaction and Investment on account type.
	services app.Services

	// Dashboard view state (data loaded asynchronously)
	dashboard dashboardViewState

	// Register view state (data loaded when an account is selected)
	register registerViewState

	// Amortization view state (loan-account drill-in via 'a')
	amortization amortizationViewState

	// Transaction dialog state
	txn txnSurface
	// txnDialogLastSavedDate is the date of the last successfully-saved
	// operation in this process — covers the regular Transaction dialog,
	// every investment dialog (Buy/Sell/Dividend/Reinvest/Cash ops/
	// Transfer Cash/Transfer Shares), and the corporate-action dialogs
	// (Stock Split/Merger/Spin-Off). Each of those dialogs seeds its Date
	// field from this on the next open in new mode. Cancel does not update
	// it. Process-lifetime only — not persisted across restarts.
	txnDialogLastSavedDate types.Date

	// createCat is the inline create-category sub-dialog opened from any of
	// the transaction-entry surfaces via the [+ Add new category…] action row.
	// While it is open the originating dialog is hidden but kept alive so its
	// field state survives the divert. Its origin records which surface opened
	// it, and where in that surface, so the post-create router can dispatch
	// back to the right applier.
	createCat createCatSurface

	// Split dialog state
	split splitSurface

	// Transfer dialog state
	transfer transferSurface

	// Account dialog state
	acct acctSurface

	// Payee dialog state
	payeeEdit payeeSurface

	// Scheduled dialog state
	sched schedSurface

	// Scheduled preview dialog state. Opens when the user presses Enter
	// on a due scheduled item (replaces the legacy immediate-post path
	// per MS-019). MS-020 will land the save handler; for now the
	// dialog is open-and-cancel only.
	schedPreviewDialog *SchedulePreviewDialog

	// Paycheck wizard state. Opens from Transactions →
	// New Paycheck Schedule… (MS-026). MS-026 only lands the open path;
	// the save handler that builds a multi-line scheduled transaction
	// from the wizard's fields lands in MS-027/MS-028.
	paycheck paycheckSurface

	// Loan wizard state. Opens from Accounts → New Loan…. Built on the
	// generic dialog.Dialog form widget (see loan_wizard.go); creates a loan
	// account, an optional asset account, and a monthly loan-shaped schedule
	// as one atomic, single-undo operation.
	loan loanSurface

	// Scheduled view state
	scheduled scheduledViewState

	// Reports view state
	reports reportsViewState
	// lightBackground is true when the terminal said that its background is
	// light. Until it says so, the class colors are the dark set (C3).
	lightBackground bool
	// pie is the allocation report's pie image in the terminal, and what the
	// terminal said it can do for it.
	pie pieState

	// Reconciliation view state, and its start dialog (a modal)
	reconciliation reconciliationViewState
	reconDialog    *dialog.Dialog
	// reconDialogLastStatementDate is the statement date used by the most
	// recent Start Reconciliation in this process. The Start Reconciliation
	// dialog seeds its Statement Date field from this on subsequent opens so
	// reconciling consecutive monthly statements is one Enter per month.
	// Cancel does not update it. Process-lifetime only — not persisted.
	reconDialogLastStatementDate types.Date

	// Close-account dialog state.
	closeAcct closeAcctSurface

	// Securities view state, and its add/edit dialog (a modal)
	securities securityViewState
	security   securitySurface

	// Price view state, and its two modal dialogs
	prices            priceViewState
	price             priceSurface
	priceImportDialog *dialog.Dialog

	// Bulk price refresh state. While refreshingPrices is true, the `u`
	// shortcut on the Securities and Prices views is a no-op so the user
	// can't fire a second concurrent refresh. refreshNotifID is the
	// status-bar notification ID for the "Updating prices…" entry,
	// removed when priceRefreshCompleteMsg arrives.
	refreshingPrices bool
	refreshNotifID   int

	// dueNotifID is the status-bar notification of the count of due
	// schedules; the next count replaces it (applyScheduledDueCount).
	dueNotifID int

	// Investment register view state, and its type selector (a modal)
	investmentRegister     investmentRegisterViewState
	investmentTypeSelector *dialog.Dialog
	// The transaction that the investment dialogs edit, NilID for a new one.
	// The type selector sets it each time it opens, and every investment
	// dialog reads it.
	investmentEditTxnID types.ID
	// One-shot: the security to pre-select in the next NEW security-bearing
	// investment dialog, seeded from the locked filter when `n` is pressed and
	// consumed (then reset) as each dialog is built. NilID means no preselect.
	investmentNewTxnSecurityID types.ID

	// After a save+reload, the register build step moves the cursor onto the
	// row whose transaction ID matches. Selecting by ID (rather than position)
	// keeps the cursor on the saved row even when it sorts into the middle of
	// the list (e.g. a back-dated entry). NilID means "no pending selection";
	// the build step clears the field after applying. The investment
	// register's twin is investmentRegister.pendingSelectID.
	pendingRegisterSelectID types.ID

	// Buy dialog state
	buy buySurface

	// Sell dialog state
	sell sellSurface

	// Fee via Liquidation dialog state
	feeLiquidation feeLiquidationSurface

	// Dividend dialog state
	dividend dividendSurface

	// Cash operation dialog state (deposit, withdrawal, fee, interest)
	cashOperation cashOperationSurface

	// Transfer shares dialog state (between investment accounts)
	transferShares transferSharesSurface

	// Portfolio view state
	portfolio portfolioViewState

	// Stock split dialog state
	stockSplit stockSplitSurface

	// Merger dialog state
	merger mergerSurface

	// Merger confirmation overlay state
	mergerConfirm mergerConfirmSurface

	// Spin-off dialog state
	spinOff spinOffSurface

	// Corporate Actions view state
	corporateActions corporateActionViewState

	// File dialog state (Open / Save As / browse), including its double-click tracker
	file fileSurface

	// Import dialog state (transaction import via File → Import)
	importer importSurface

	// Link Transfers dialog state (Transactions → Link Transfers)
	linkTransfers linkTransfersSurface

	// Confirmation dialog state
	confirm confirmSurface

	// About dialog (Help → About)
	aboutDialog *dialog.Dialog

	// Backup dialog state (for restore selection)
	backupDialog *backupDialogState

	// Undo/redo manager (session-based, not persisted)
	undoManager *undo.Manager

	// Configuration
	cfg *config.Config

	// Help overlay state
	showHelp bool

	// Key bindings
	keys keyMap

	// Mouse double-click tracker (lazy-initialized on first click). The file
	// dialog's lives on its surface, and the Prices list's on its view state.
	sidebarClicks *widget.ClickTracker
}

// newTUIServices constructs an *app.Services for use inside the TUI and
// registers the price providers the TUI exposes (currently yahoo, used by
// the securities view's "u" shortcut). All TUI code paths that swap the
// underlying database must go through this helper so the provider
// registry stays in sync with the freshly-built price service. It also runs
// the open-time repairs and returns their error, which the caller shows
// (surfacePrepareError); the services are usable either way.
func newTUIServices(database *db.DB) (*app.Services, error) {
	svc := app.NewServices(database)
	svc.Price.ProviderRegistry().Register(price.NewYahooProvider())
	return svc, svc.Prepare(uncancelled())
}

// NewApp creates a new TUI application with the given database and optional config.
func NewApp(database *db.DB, cfg *config.Config) *App {
	svc, prepareErr := newTUIServices(database)

	a := &App{
		db:          database,
		cfg:         cfg,
		currentView: ViewDashboard,
		styles:      widget.NewStyles(),
		sidebar:     sidebar.New(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		undoManager: undo.NewManager(),
		keys:        defaultKeyMap(),
		services:    *svc,
		dashboard:   dashboardViewState{expandedAccounts: make(map[types.ID]bool)},
		createCat:   createCatSurface{origin: newCreateCatOrigin()},
		pie:         pieState{id: termimg.NewID(), pieTerm: pieTerm{inTmux: termimg.InTmux()}},
	}

	a.menubar.SetMenuItemsBuilder(widget.ViewMenuIndex, func() []widget.MenuItem {
		var active string
		var showClosed bool
		if a.cfg != nil {
			active = a.cfg.Theme
			showClosed = a.cfg.ShowClosedPositions
		}
		return widget.BuildViewMenuItems(active, showClosed, a.chartImagesMode().Label())
	})

	// Apply the persisted theme (TH-029). On a clean load the styles
	// adopt the new palette and we're done. On parse issues the styles
	// adopt the partially-recovered theme and TH-032 surfaces the issue
	// list to the log file plus a toast on the status bar (the toast's
	// widget.ClearToastCmd is added to the Init batch below). On an outright
	// load failure (unknown ID, unreadable file) the styles stay on the
	// embedded default and the user sees the same toast/log pair.
	// LoadTheme (TH-026) lets a user-dir file shadow the embedded
	// built-in of the same ID, so overrides are picked up here too.
	if cfg != nil && cfg.Theme != "" {
		t, issues, err := theme.LoadTheme(cfg.Theme)
		switch {
		case err != nil:
			a.surfaceThemeFailure(cfg.Theme, err)
		case len(issues) > 0:
			a.styles.ApplyTheme(t)
			a.surfaceThemeIssues(cfg.Theme, issues)
		default:
			a.styles.ApplyTheme(t)
		}
	}

	// If a pre-existing user category blocked seeding the system Value
	// Adjustment category, warn the user once (log + toast). The toast's
	// auto-clear is scheduled in Init alongside the theme toast's.
	if svc.ValueAdjustmentUserCollision {
		a.surfaceValueAdjustmentCollision()
	}
	if prepareErr != nil {
		a.surfacePrepareError(prepareErr)
	}

	return a
}

// Init implements tea.Model.
func (a *App) Init() tea.Cmd {
	a.updateStatusBar()
	cmds := []tea.Cmd{
		a.loadScheduledDueCount(),
		a.dashboard.load(a.dashboardDeps()),
		tea.RequestBackgroundColor,
		a.queryPie(),
	}
	// A program resume orders the auto-post and the sidebar's first load
	// (see startResume); a normal start runs them together.
	if resume, ok := a.startResume(); ok {
		cmds = append(cmds, resume)
	} else {
		cmds = append(cmds, a.autoPostOnFileOpen(), a.loadSidebarData())
	}
	// If NewApp surfaced a startup theme issue/failure, the toast is
	// already on the status bar — schedule its auto-clear here so it
	// disappears after widget.ToastDuration like any other toast.
	if a.statusbar != nil && a.statusbar.Toast() != nil {
		cmds = append(cmds, widget.ClearToastCmd())
	}
	return tea.Batch(cmds...)
}

// searchTakesKey reports whether an open search or filter takes msg. It takes
// its text and its own keys. The commands that work everywhere are left to the
// global bindings: quit, undo and redo, and the menu keys; and a menu that is
// open (a mouse click opens one too) takes every key. None of these keys
// types text, so the search loses nothing.
func (a *App) searchTakesKey(msg tea.KeyPressMsg) bool {
	if a.menubar.IsActive() {
		return false
	}
	k := a.keys
	return !key.Matches(msg, k.Quit, k.Undo, k.Redo, k.Menu, k.MenuFile, k.MenuAccounts,
		k.MenuTransactions, k.MenuSecurities, k.MenuEdit, k.MenuView, k.MenuReports, k.MenuHelp)
}

// searchKeyHandler returns the key handler of the search or filter that is
// being typed in the current view, or nil when none is.
func (a *App) searchKeyHandler() func(tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	e, ok := viewFor(a.currentView)
	if !ok || e.searching == nil || !e.searching(a) {
		return nil
	}
	return func(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
		_, cmd := e.onKey(a, msg)
		return a, cmd
	}
}

// handleKeyPress handles keyboard input.
func (a *App) handleKeyPress(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	// If an error is displayed, any key press dismisses it
	if a.err != nil {
		a.err = nil
		return a, nil
	}

	// Route every key to the frontmost visible modal surface. The registry is
	// in priority order, so this replaces a 31-arm cascade that spelled that
	// order out by hand. See modal.go.
	if e := a.frontmostModal(); e != nil {
		if a.waitsForSave(e) {
			return a.handleKeyWhileSaving(e, msg)
		}
		return e.onKey(a, msg)
	}

	// While a search or filter is being typed, it gets its keys first, so a
	// view-switch digit, "?" or Esc is query text or ends the entry, not a
	// global key (see searchTakesKey for the keys it leaves alone).
	if h := a.searchKeyHandler(); h != nil && a.searchTakesKey(msg) {
		return h(msg)
	}

	// Undo/redo key bindings (handled before menus since they should
	// work from any non-dialog context)
	switch {
	case key.Matches(msg, a.keys.Undo):
		return a, a.performUndo()
	case key.Matches(msg, a.keys.Redo):
		return a, a.performRedo()
	}

	// Alt+key menu shortcuts work regardless of menu state
	switch {
	case key.Matches(msg, a.keys.MenuFile):
		a.toggleMenu(0)
		return a, nil
	case key.Matches(msg, a.keys.MenuEdit):
		a.toggleMenu(1)
		return a, nil
	case key.Matches(msg, a.keys.MenuView):
		a.toggleMenu(2)
		return a, nil
	case key.Matches(msg, a.keys.MenuAccounts):
		a.toggleMenu(3)
		return a, nil
	case key.Matches(msg, a.keys.MenuTransactions):
		a.toggleMenu(4)
		return a, nil
	case key.Matches(msg, a.keys.MenuSecurities):
		a.toggleMenu(5)
		return a, nil
	case key.Matches(msg, a.keys.MenuReports):
		a.toggleMenu(6)
		return a, nil
	case key.Matches(msg, a.keys.MenuHelp):
		a.toggleMenu(7)
		return a, nil
	}

	// If menu bar is active, route all keys to menu handling
	if a.menubar.IsActive() {
		return a.handleMenuKeys(msg)
	}

	// In reconciliation view, only allow quit, help, and view-specific keys
	// Don't allow view switching or generic escape (handled by reconciliation keys)
	if a.currentView == ViewReconciliation {
		switch {
		case key.Matches(msg, a.keys.Quit):
			a.quitting = true
			return a, tea.Quit
		case key.Matches(msg, a.keys.Help):
			a.showHelp = true
			return a, nil
		}
		_, cmd := a.handleReconciliationKeys(msg)
		return a, cmd
	}

	// Global key bindings
	switch {
	case key.Matches(msg, a.keys.Quit):
		a.quitting = true
		return a, tea.Quit

	case key.Matches(msg, a.keys.Help):
		a.showHelp = true
		return a, nil

	case key.Matches(msg, a.keys.Menu):
		a.menubar.Activate()
		return a, nil

	case key.Matches(msg, a.keys.Dashboard):
		a.switchView(ViewDashboard)
		return a, a.dashboard.load(a.dashboardDeps())

	case key.Matches(msg, a.keys.Scheduled):
		a.switchView(ViewScheduled)
		return a, a.loadScheduledViewData()

	case key.Matches(msg, a.keys.Reports):
		a.switchView(ViewReports)
		// The report asked for last, read again: a transaction entered since
		// then changes it.
		if cmd := a.reports.reload(a.reportsDeps()); cmd != nil {
			return a, cmd
		}
		now := time.Now()
		return a, a.reports.load(a.reportsDeps(), reportTypeNetWorth, now.Year(), int(now.Month()), false)

	case key.Matches(msg, a.keys.Securities):
		a.switchView(ViewSecurities)
		return a, a.loadSecurityViewData()

	case key.Matches(msg, a.keys.Prices):
		a.switchView(ViewPrices)
		return a, a.prices.load(a.priceDeps())

	case key.Matches(msg, a.keys.Escape):
		// A view with a level open inside it (a detail, a drill-down, a kept
		// search or filter) takes Esc and stays (see viewEntry.onKey). (A
		// search or filter being typed took its keys above.)
		if e, ok := viewFor(a.currentView); ok {
			if handled, cmd := e.onKey(a, msg); handled {
				return a, cmd
			}
		}
		// Go back to previous view or dashboard, and refresh that view's
		// data so changes made in the view we're leaving (e.g. a new
		// investment transaction) are reflected on arrival.
		if a.currentView != ViewDashboard {
			a.switchView(a.previousView)
			return a, a.reloadCurrentView()
		}
		return a, nil
	}

	// View-specific key handling
	if e, ok := viewFor(a.currentView); ok {
		_, cmd := e.onKey(a, msg)
		return a, cmd
	}
	return a, nil
}

// errMsg is a message type for errors. A load tags its failure with its file
// (see fileOf), so that Update drops the error of a file that is no longer
// open. The failure of a write is never dropped: it carries the file of the
// write in wrote (see asWrite), and when that file is no longer open, the
// error names it (writeFailure).
//
// load is the load that failed, for a view that shows that it loads until
// its data lands (see loadOf.failing). It is a named field, not embedded, so
// the failure is not dropped as a superseded load: it shows also when a later
// load replaced the load that failed.
type errMsg struct {
	err error
	fileOf
	wrote fileOf
	load  loadOf
}

// mouseOpenAccountMsg is sent to defer a view switch from a mouse click
// to a separate Update cycle, avoiding Bubbletea renderer issues. It is
// tagged with the file of the click: the account is an account of that file
// (see fileOf).
type mouseOpenAccountMsg struct {
	accountID types.ID
	fileOf
}

// Run starts the TUI application. resume is the --resume value of a program
// resume (see resume.go), or "" for a normal start.
//
// The SIGHUP of a closing terminal ends the program as a quit does, so the
// shutdown below still closes the database and makes the quit backup (see
// watchHangup). SIGHUP stays caught until shutdown ends.
func Run(database *db.DB, cfg *config.Config, resume string) error {
	app := NewApp(database, cfg)
	app.resumeExe = resumeExecutable()
	app.setResume(resume)
	p := tea.NewProgram(app)

	hangups := make(chan os.Signal, 1)
	signal.Notify(hangups, syscall.SIGHUP)
	done := make(chan struct{})
	defer func() {
		signal.Stop(hangups)
		close(done)
	}()
	watch := watchHangup(hangups, done, quitOnHangup(p))

	_, err := p.Run()
	app.shutdown()
	return runError(err, watch.hungUp.Load())
}

// shutdown closes the databases after the program ends, and writes the quit
// backup of the open one, and of each file that the App left and that has none
// yet.
func (a *App) shutdown() {
	// The close below waits for the loads and a price refresh: stop them.
	a.loads.leaveFile()

	// The files that the App left close for good, with their backup. A backup
	// or restore that still runs on one gets the same time as the quit backup to end, so the
	// exit does not cut it off. They are on other files than a.db, so the
	// quit backup does not wait for them.
	done := releaseAll(a.leftFiles(), db.SettleTimeout)

	// Auto-backup on quit (best-effort). Back up the database that is open NOW,
	// which File → Open may have swapped in. This closes a.db.
	createAutoBackupOnQuit(a.db)
	<-done
}
