package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/config"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// investmentRegisterViewState is everything the investment register view
// owns. Its zero value is the view before its first load, with no filter.
type investmentRegisterViewState struct {
	// accountID is the account of the last load, for a reload. data does not
	// have it when a view switch stopped the first load.
	accountID types.ID

	data  *investmentRegisterData
	table *widget.Table

	// The security filter (the `/` key). While filterSearching is true the
	// user is typing a substring query that live-narrows the register by
	// security ticker/name; pressing Enter on a query matching exactly one
	// security locks the filter (searching=false, query cleared) to
	// filterLockedSec. NilID means no security is locked; the filter is active
	// when either searching or a security is locked. Cleared when the user
	// leaves the register (the view's onLeave) or presses Esc.
	filterSearching bool
	filterQuery     string
	filterLockedSec types.ID

	// After a save+reload, the table build step moves the cursor onto the row
	// whose transaction ID matches, so a saved row stays under the cursor even
	// when it sorts into the middle of the list. The save paths set it; NilID
	// means "no pending selection"; the build step clears it after applying.
	pendingSelectID types.ID

	// withBalance is the column set with the running cash-balance column, its
	// number columns fitted to the rows; nil while the filter is active.
	// buildTable sets it, and the resize-time fit check uses it.
	withBalance []widget.Column

	// loads orders the loads of the view (see loadOf).
	loads loadSeq
}

// reset gives the view the state that it has before its first load.
func (s *investmentRegisterViewState) reset() { *s = investmentRegisterViewState{} }

// investmentRegisterData holds the loaded data for the investment account register view.
type investmentRegisterData struct {
	account       *account.Account
	transactions  []*investment.Transaction
	securityNames map[types.ID]string // SecurityID -> Ticker (or name when tickerless)
	// securityFullNames maps SecurityID -> the security's full name. Kept
	// alongside securityNames so the security filter can match on both the
	// ticker and the name, and so the active-filter line can show
	// "TICKER — Full Name" (degrading to name-only for tickerless holdings).
	securityFullNames map[types.ID]string
	cashBalance       types.Money
	valuation         *investment.AccountValuation
	// splitLineParents maps the transfer_id of each row that is the
	// counterpart of a split's transfer line (e.g. the 401k deposit of a
	// paycheck) to that split's parent.
	splitLineParents map[types.ID]transaction.SplitLineParent
}

// splitLineParent returns the split that owns txn when txn is the
// counterpart of one of its transfer lines.
func (d *investmentRegisterData) splitLineParent(txn *investment.Transaction) (transaction.SplitLineParent, bool) {
	if d == nil || txn == nil || !txn.TransferID.Valid {
		return transaction.SplitLineParent{}, false
	}
	p, ok := d.splitLineParents[txn.TransferID.ID]
	return p, ok
}

// investmentRegisterLoadedMsg is sent when investment register data has been loaded.
type investmentRegisterLoadedMsg struct {
	data *investmentRegisterData
	fileOf
	loadOf
}

// investmentRegisterDeps is what the investment register view needs from
// outside itself. Every dep is a func bound to the file that is open when
// Update makes the deps, so a load made before a file switch reads only its own
// file; and deps are passed to each call, never stored in the view state. Both
// rules are pinned by the guards that run over viewControllers. config is the
// user's config, for the valuation options; it is bound with the services.
type investmentRegisterDeps struct {
	accounts     func() *account.Service
	investments  func() *investment.Service
	valuations   func() *investment.ValuationService
	securities   func() *security.Service
	transactions func() *transaction.Service
	config       func() *config.Config
	// file tags the messages of the loads (see fileOf).
	file func() fileOf
}

// investmentRegisterDeps binds the investment register view to the services
// App owns. Every accessor may return nil, because an App built by a test has
// no services, so each caller keeps its own nil guard.
func (a *App) investmentRegisterDeps() investmentRegisterDeps {
	svc, cfg := a.services, copyConfig(a.cfg)
	file := a.fileOfOpen()
	return investmentRegisterDeps{
		accounts:     func() *account.Service { return svc.Account },
		investments:  func() *investment.Service { return svc.Investment },
		valuations:   func() *investment.ValuationService { return svc.InvestmentValuation },
		securities:   func() *security.Service { return svc.Security },
		transactions: func() *transaction.Service { return svc.Transaction },
		config:       func() *config.Config { return cfg },
		file:         func() fileOf { return file },
	}
}

// load returns a command that loads all data needed for the investment register view.
//
// The data of another account leaves the screen at once: a reload loads the
// account on screen, so a reload made while this load is in flight would be
// the newest load, and show the other account again (see loadOf).
func (s *investmentRegisterViewState) load(d investmentRegisterDeps, accountID types.ID) tea.Cmd {
	if s.data != nil && s.data.account != nil && s.data.account.ID != accountID {
		s.data, s.table = nil, nil
	}
	s.accountID = accountID
	file, load := d.file(), s.loads.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &investmentRegisterData{
			securityNames:     make(map[types.ID]string),
			securityFullNames: make(map[types.ID]string),
		}

		// Load account
		if accounts := d.accounts(); accounts != nil {
			acct, err := accounts.GetByID(ctx, accountID)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.account = acct
		}

		// Load the transactions and the valuation through the read model
		if valuations := d.valuations(); valuations != nil {
			txns, err := valuations.ListTransactions(ctx, accountID, investment.TransactionFilter{})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.transactions = txns

			val, err := valuations.GetAccountValuation(ctx, accountID, types.Today(), valuationOptionsFor(d.config()))
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.valuation = val
		}

		// Load cash balance via service
		if investments := d.investments(); investments != nil {
			cash, err := investments.GetCashBalance(ctx, accountID)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.cashBalance = cash
		}

		// Load the split-line counterparts, which delete refuses
		if transactions := d.transactions(); transactions != nil {
			parents, err := transactions.SplitLineParents(ctx, accountID)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.splitLineParents = parents
		}

		// Load security names for display
		if secSvc := d.securities(); secSvc != nil {
			securities, err := secSvc.List(ctx, security.Filter{})
			if err == nil {
				for _, sec := range securities {
					data.securityNames[sec.ID] = securityLabel(sec)
					data.securityFullNames[sec.ID] = sec.Name
				}
			}
		}

		return investmentRegisterLoadedMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// selectedTransaction returns the currently selected investment transaction based on table cursor.
func (s *investmentRegisterViewState) selectedTransaction() *investment.Transaction {
	if s.data == nil || s.table == nil {
		return nil
	}

	txns := s.visibleTransactions()
	cursor := s.table.Cursor()
	if cursor < 0 || cursor >= len(txns) {
		return nil
	}
	return txns[cursor]
}

// handleInvestmentRegisterKeys handles key presses in the investment register view.
func (a *App) handleInvestmentRegisterKeys(msg tea.KeyPressMsg) (handled bool, cmd tea.Cmd) {
	// While typing a security filter query, every key drives the filter
	// (see handleSearchKey). handleKeyPress routes here
	// with an early guard so global bindings don't steal keystrokes.
	if a.investmentRegister.filterSearching {
		a.investmentRegister.handleSearchKey(msg, a.keys, a.styles, a.height)
		return true, nil
	}

	// Esc clears a locked filter regardless of which pane has focus. This must
	// precede the sidebar delegation below, otherwise a locked filter with the
	// sidebar focused would swallow Esc (handleSidebarKeys has no Esc branch)
	// instead of clearing. Reached via the global Esc exception in handleKeyPress.
	if key.Matches(msg, a.keys.Escape) && a.investmentRegister.filterActive() {
		a.investmentRegister.resetFilter()
		a.investmentRegister.buildTable(a.styles)
		return true, nil
	}

	// Handle Tab to switch focus between sidebar and table
	if key.Matches(msg, a.keys.Tab) || key.Matches(msg, a.keys.ShiftTab) {
		if a.sidebar.IsFocused() {
			a.sidebar.SetFocused(false)
			if a.investmentRegister.table != nil {
				a.investmentRegister.table.SetFocused(true)
			}
		} else {
			a.sidebar.SetFocused(true)
			if a.investmentRegister.table != nil {
				a.investmentRegister.table.SetFocused(false)
			}
		}
		return true, nil
	}

	// If sidebar has focus, delegate to sidebar handling
	if a.sidebar.IsFocused() {
		return a.handleSidebarKeys(msg)
	}

	// widget.Table-focused key handling
	if a.investmentRegister.table == nil || a.investmentRegister.data == nil {
		return false, nil
	}

	switch {
	case key.Matches(msg, a.keys.Up):
		a.investmentRegister.table.MoveUp()
	case key.Matches(msg, a.keys.Down):
		a.investmentRegister.table.MoveDown()
	case msg.String() == "home" || msg.String() == "g":
		a.investmentRegister.table.MoveToTop()
	case msg.String() == "end" || msg.String() == "G":
		a.investmentRegister.table.MoveToBottom()
	case msg.String() == "pgup":
		tableHeight := max(a.height-6, 1)
		a.investmentRegister.table.PageUp(tableHeight)
	case msg.String() == "pgdown":
		tableHeight := max(a.height-6, 1)
		a.investmentRegister.table.PageDown(tableHeight)
	case key.Matches(msg, a.keys.Search):
		a.startInvestmentRegisterFilter()
	case a.investmentRegister.data.account != nil && a.investmentRegister.data.account.IsClosed() &&
		(msg.String() == "c" || key.Matches(msg, a.keys.New) || key.Matches(msg, a.keys.Enter) || key.Matches(msg, a.keys.Delete)):
		// A closed account is frozen: navigation and `p` (portfolio) still
		// work, but mutating actions are a no-op with an explanatory toast.
		a.statusbar.AddNotification(closedAccountChangesNotice, widget.NotificationAlert)
		return true, nil
	case key.Matches(msg, a.keys.New):
		a.openInvestmentTypeSelector(false)
	case key.Matches(msg, a.keys.Enter):
		return true, a.editInvestmentTransaction()
	case msg.String() == "c":
		return true, a.toggleInvestmentTransactionStatus()
	case msg.String() == "p":
		// Switch to portfolio view
		if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
			a.portfolio.data = nil // Clear old data while loading
			a.switchView(ViewPortfolio)
			return true, a.portfolio.load(a.portfolioDeps(), a.investmentRegister.data.account.ID)
		}
	case key.Matches(msg, a.keys.Delete):
		return true, a.confirmDeleteInvestmentTransaction()
	default:
		return false, nil
	}

	return true, nil
}

// startInvestmentRegisterFilter starts the security filter: / in the
// investment register, and Transactions → Search…. Starting a new query drops
// any locked security so the user types fresh.
func (a *App) startInvestmentRegisterFilter() {
	a.investmentRegister.filterSearching = true
	a.investmentRegister.filterQuery = ""
	a.investmentRegister.filterLockedSec = types.NilID
	a.investmentRegister.buildTable(a.styles)
	if a.investmentRegister.table != nil {
		a.investmentRegister.table.SetCursor(0)
	}
}

// editInvestmentTransaction opens the edit flow for the selected row: Enter in
// the investment register, and Transactions → Edit Transaction.
func (a *App) editInvestmentTransaction() tea.Cmd {
	txn := a.investmentRegister.selectedTransaction()
	if txn != nil {
		if notice, refused := lockedRowRefusal("edit", txn); refused {
			a.statusbar.AddNotification(notice, widget.NotificationAlert)
			return nil
		}
		if notice, refused := a.investmentRegister.shareTransferEditRefusal(a.investmentRegisterDeps(), txn); refused {
			a.statusbar.AddNotification(notice, widget.NotificationAlert)
			return nil
		}
		a.openInvestmentTypeSelector(true)
	}
	return nil
}

// confirmDeleteInvestmentTransaction asks to delete the selected row: d in the
// investment register, and Transactions → Delete Transaction.
func (a *App) confirmDeleteInvestmentTransaction() tea.Cmd {
	txn := a.investmentRegister.selectedTransaction()
	if txn != nil {
		if p, ok := a.investmentRegister.data.splitLineParent(txn); ok {
			a.statusbar.AddNotification(splitLineRefusal("delete", p), widget.NotificationAlert)
			return nil
		}
		if notice, refused := lockedRowRefusal("delete", txn); refused {
			a.statusbar.AddNotification(notice, widget.NotificationAlert)
			return nil
		}
		txnID := txn.ID
		// Transfer-typed rows have a paired counterpart in another
		// account that must be deleted with them — surface that in
		// the confirmation prompt so the user isn't surprised when
		// the savings (or other-investment) side also disappears.
		prompt := fmt.Sprintf("Delete this %s transaction?", txn.Type.DisplayName())
		if txn.TransferID.Valid {
			prompt = fmt.Sprintf("Delete this %s transaction? Both sides will be removed.", txn.Type.DisplayName())
		}
		// Classified here, synchronously: the confirm callback runs on a
		// separate goroutine and must not re-read register state.
		isTransferLeg := isCashTransferLeg(txn)
		var transferID types.ID
		if isTransferLeg {
			transferID = txn.TransferID.ID
		}
		undoManager := a.undoManager
		svc := a.services
		file, save := a.fileOfOpen(), a.undoable("Delete "+strings.ToLower(txn.Type.DisplayName()))
		a.showConfirmDialog(
			"Delete Transaction",
			prompt,
			asWrite(file, func(ctx context.Context) tea.Msg {
				if svc.Investment == nil {
					return errMsg{err: fmt.Errorf("investment service not available")}
				}
				// A cash-transfer row is one LEG of a pair whose counterpart may
				// live in the other ledger, so the transfer owner deletes it —
				// investment.Service.DeleteTransaction refuses it outright, and
				// deleting the leg alone would orphan the counterpart.
				//
				// Share transfers stay on DeleteTransaction: both their legs are
				// investment rows owned by this package, and their cascade also
				// reverses lot and position effects.
				if isTransferLeg {
					if svc.Transfer == nil || undoManager == nil {
						return errMsg{err: fmt.Errorf("transfer service not available")}
					}
					cmd := undo.NewDeleteTransferCommand(svc.Transfer, transferID)
					if err := undoManager.Execute(ctx, cmd); err != nil {
						return errMsg{err: err}
					}
					return investmentTransactionDeletedMsg{fileOf: file}
				}
				if err := save(ctx, func(ctx context.Context) error { return svc.Investment.DeleteTransaction(ctx, txnID) }); err != nil {
					return errMsg{err: err}
				}
				return investmentTransactionDeletedMsg{fileOf: file}
			}),
		)
	}
	return nil
}

// preselectSecurityCombo sets a freshly-built investment dialog's "Security"
// combo to the given security, used so a NEW transaction opened while the
// register is filtered to a security defaults to it. It is a no-op when secID
// is nil or is not among the dialog's options.
func preselectSecurityCombo(d *dialog.Dialog, secIDs []types.ID, secID types.ID) {
	if d == nil || secID.IsNil() {
		return
	}
	for i, id := range secIDs {
		if id == secID {
			if f := d.FieldByLabel("Security"); f != nil {
				f.SelectIndex(i)
			}
			return
		}
	}
}

// toggleInvestmentTransactionStatus toggles the cleared status of the selected investment transaction.
func (a *App) toggleInvestmentTransactionStatus() tea.Cmd {
	txn := a.investmentRegister.selectedTransaction()
	if txn == nil {
		return nil
	}
	if txn.IsReconciled() {
		a.statusbar.AddNotification("Cannot change the status of a reconciled transaction", widget.NotificationAlert)
		return nil
	}

	txnID := txn.ID
	currentStatus := txn.Status
	// Classified synchronously — the closure below runs on another goroutine.
	isTransferLeg := isCashTransferLeg(txn)

	svc := a.services
	undoManager := a.undoManager
	file, save := a.fileOfOpen(), a.undoable("Change transaction status")
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil {
			return errMsg{err: fmt.Errorf("investment service not available")}
		}

		var cleared bool
		switch currentStatus {
		case investment.TransactionStatusPending:
			cleared = true
		case investment.TransactionStatusCleared:
			cleared = false
		default:
			return nil
		}

		// A cash-transfer leg's status belongs to the transfer owner, exactly as in
		// the regular register: SetClearedStatus would be a second write path onto a
		// transfer leg.
		//
		// Only this leg moves — clearing your side of a transfer says your
		// institution posted it, independent of the other account.
		if isTransferLeg {
			if svc.Transfer == nil || undoManager == nil {
				return errMsg{err: fmt.Errorf("transfer service not available")}
			}
			status := transaction.StatusCleared
			if !cleared {
				status = transaction.StatusUncleared
			}
			cmd := undo.NewSetTransferLegStatusCommand(svc.Transfer, txnID, status)
			if err := undoManager.Execute(ctx, cmd); err != nil {
				return errMsg{err: err}
			}
			return investmentTransactionClearedMsg{fileOf: file}
		}

		// Route through the service so the closed-account freeze gate applies.
		if err := save(ctx, func(ctx context.Context) error { return svc.Investment.SetClearedStatus(ctx, txnID, cleared) }); err != nil {
			return errMsg{err: err}
		}
		return investmentTransactionClearedMsg{fileOf: file}
	})
}

// isCashTransferLeg reports whether an investment row is one leg of a
// whole-transaction cash transfer, and therefore owned by transfer.Service
// rather than investment.Service.
//
// This is the routing decision that the investment register's delete and clear
// keys both turn on, and getting it wrong is not a cosmetic error:
// investment.Service.DeleteTransaction REFUSES such a leg (deleting it alone
// would orphan a counterpart that may live in the other ledger), and
// SetClearedStatus would quietly become a second write path onto a transfer leg.
//
// Share transfers deliberately return false: both their legs are investment rows
// owned by internal/investment, and their delete cascade also reverses lot and
// position effects, which the transfer owner does not do.
func isCashTransferLeg(txn *investment.Transaction) bool {
	return txn != nil &&
		txn.TransferID.Valid &&
		txn.Type == investment.TransactionTypeTransferCash
}

// investmentTransactionDeletedMsg is sent when an investment transaction has been deleted.
type investmentTransactionDeletedMsg struct{ fileOf }

// investmentTransactionClearedMsg is sent when an investment transaction's status has been toggled.
type investmentTransactionClearedMsg struct{ fileOf }

// lockedRowRefusal returns the notice for a row that no edit or delete can
// change: a reconciled row, and a row that a corporate action made. The
// services refuse both too; checking first keeps the user from a dialog that
// can only fail on save. verb is "edit" or "delete".
func lockedRowRefusal(verb string, txn *investment.Transaction) (string, bool) {
	switch {
	case txn.IsReconciled():
		return fmt.Sprintf("Cannot %s a reconciled transaction", verb), true
	case txn.Type == investment.TransactionTypeExchange:
		return fmt.Sprintf("A corporate action made this row. Reverse the corporate action to %s it.", verb), true
	}
	return "", false
}

// shareTransferEditRefusal returns the notice for a share-transfer row that
// this register cannot edit. The edit dialog always sends from the register's
// account, so only the sending leg can be edited here. The service refuses the
// other rows too (UpdateTransferShares); checking first keeps the user from
// filling in a dialog that would be rejected.
//
// The other account of the transfer must be open too: the service refuses an
// edit of a transfer with a leg in a closed account. The destination picker
// lists only open accounts, so the edit dialog of a transfer to a closed
// account opened on another account, and its save could only fail (HIGH-42).
func (s *investmentRegisterViewState) shareTransferEditRefusal(d investmentRegisterDeps, txn *investment.Transaction) (string, bool) {
	if txn.Type != investment.TransactionTypeTransferShares {
		return "", false
	}
	if !txn.IsShareTransferSource() && !txn.IsShareTransferDestination() {
		return "This share transfer has no cost basis, so its direction is unknown. It cannot be edited.", true
	}
	other := "its other account"
	var otherAcct *account.Account
	if accounts := d.accounts(); txn.TransferAccountID.Valid && accounts != nil {
		if acct, err := accounts.GetByID(uncancelled(), txn.TransferAccountID.ID); err == nil {
			other, otherAcct = acct.Name, acct
		}
	}
	if otherAcct != nil && otherAcct.IsClosed() {
		return fmt.Sprintf("The other account of this share transfer, %s, is closed. Reopen it to edit the transfer.", other), true
	}
	if txn.IsShareTransferSource() {
		return "", false
	}
	if otherAcct == nil {
		other = "its source account"
	}
	return fmt.Sprintf("Edit this share transfer from %s.", other), true
}

// investmentRegisterShortcuts returns the shortcut section for the investment register help overlay.
func investmentRegisterShortcuts() shortcutSection {
	return shortcutSection{
		Title: "Investment Register",
		Entries: []shortcutEntry{
			{Key: "n", Description: "New transaction"},
			{Key: "Enter", Description: "Edit transaction"},
			{Key: "c", Description: "Toggle cleared"},
			{Key: "d", Description: "Delete transaction"},
			{Key: "/", Description: "Filter by security"},
			{Key: "p", Description: "Portfolio view"},
			{Key: "Tab", Description: "Switch sidebar/table"},
			{Key: "Esc", Description: "Go back"},
		},
	}
}
