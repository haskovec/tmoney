package tui

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/haskovec/tmoney/internal/termimg"
	"github.com/haskovec/tmoney/internal/tui/widget"
)

// Update implements tea.Model.
//
// A case body that mutates one surface belongs on that surface; anything
// reaching past it — the status bar, a view reload, a service, switchView —
// is an App method in the feature's own file.
func (a *App) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	at := a.place()
	m, cmd := a.update(msg)
	a.cancelStaleOpening(at)
	a.forgetClosedSave()
	// Any message can change what the screen needs of the pie image.
	return m, a.syncPie(cmd)
}

func (a *App) update(msg tea.Msg) (tea.Model, tea.Cmd) {
	// The key hints can depend on a view's state, not only on the view: the
	// Prices hints follow its mode, which changes without a view switch. So
	// read them again after every message.
	defer a.refreshKeyHints()

	// The result of a load of a file that is no longer open: the view that
	// asked for it is gone (see fileOf).
	if a.fromAnotherFile(msg) {
		return a, nil
	}
	// The result of a load that a later load of its view replaced: the view
	// shows the result of the later one (see loadOf).
	if supersededLoad(msg) {
		return a, nil
	}
	// A restore of the open file runs: no input may start a write of the
	// rows before.
	if a.refusedDuringRestore(msg) {
		return a, nil
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		a.handleWindowSize(msg.Width, msg.Height)
		return a, nil

	case tea.KeyPressMsg:
		return a.handleKeyPress(msg)

	case tea.MouseMsg:
		return a.handleMouseEvent(msg)

	case tea.PasteMsg:
		return a.handlePaste(msg.Content)

	case mouseOpenAccountMsg:
		return a, a.openAccountFromMouse(msg.accountID)

	case sidebarLoadedMsg:
		a.sidebar.SetAccounts(msg.accounts)
		// The start's first load carries a program resume, which opens
		// its screen now that the sidebar can select the account.
		if msg.resume != nil {
			return a, a.resolveResume(*msg.resume)
		}
		return a, nil

	case resumeResolvedMsg:
		return a, a.applyResume(msg)

	case resumeDroppedMsg:
		a.resumeInFlight = nil
		if msg.msg == nil {
			return a, nil
		}
		return a.Update(msg.msg)

	case scheduledDueCountMsg:
		a.applyScheduledDueCount(msg.count)
		return a, nil

	case widget.ToastClearMsg:
		// Auto-clear after widget.ToastDuration. If a newer toast was set in
		// the meantime, it carries its own clear cmd, so dropping the
		// current toast here is safe — the next clear will fire when
		// that one's timer expires.
		a.statusbar.ClearToast()
		return a, nil

	case dashboardLoadedMsg:
		a.dashboard.data = msg.data
		// Investment accounts start collapsed on the dashboard; the user
		// expands the ones they care about with the ←/→ toggle or a mouse
		// click (setDashboardAccountExpanded / handleMouseDashboard). Those
		// choices live in a.dashboard.expandedAccounts and are deliberately
		// left untouched here, so an expand/collapse survives a dashboard
		// reload (e.g. after posting a transaction) within the session.
		return a, nil

	case registerRowChangedMsg:
		return a, a.afterRegisterRowChange(msg.accountID)

	case registerLoadedMsg:
		a.register.data = msg.data
		a.buildRegisterTable()
		a.selectSavedRegisterRow()
		return a, nil

	case investmentRegisterLoadedMsg:
		a.investmentRegister.data = msg.data
		a.investmentRegister.buildTable(a.styles)
		return a, nil

	case portfolioLoadedMsg:
		// A load shows the holdings, also when it lands in the lot detail
		// (a reload after an undo or a corporate action): the holdings table
		// takes the focus from the lots table.
		a.portfolio.data = msg.data
		a.portfolio.buildHoldingsTable()
		a.portfolio.showHoldings(a.portfolioTableFocused())
		return a, nil

	case amortizationLoadedMsg:
		a.amortization.data = msg.data
		a.amortization.buildTable()
		return a, nil

	case portfolioLotDetailMsg:
		a.portfolio.applyLotDetail(msg.securityID, msg.lots, a.portfolioTableFocused())
		return a, nil

	case investmentTransactionDeletedMsg:
		a.statusbar.AddNotification("Transaction deleted", widget.NotificationInfo)
		return a, a.reloadInvestmentRegisterCmd()

	case investmentTransactionClearedMsg:
		return a, a.reloadInvestmentRegisterCmd()

	case buyDialogDataMsg:
		if seed, ok := a.takeInvestmentDialogSeed(); ok {
			a.buy.applyData(msg.data, seed)
		}
		return a, nil

	case buyDialogSavedMsg:
		a.invalidatePriceHistoryCache()
		return a, a.afterInvestmentSave(msg.savedDate, msg.savedID, "Buy transaction saved")

	case sellDialogDataMsg:
		if seed, ok := a.takeInvestmentDialogSeed(); ok {
			a.sell.applyData(msg.data, seed)
		}
		return a, nil

	case sellDialogSavedMsg:
		a.invalidatePriceHistoryCache()
		return a, a.afterInvestmentSave(msg.savedDate, msg.savedID, "Sell transaction saved")

	case feeLiquidationDialogDataMsg:
		if seed, ok := a.takeInvestmentDialogSeed(); ok {
			a.feeLiquidation.applyData(msg.data, seed)
		}
		return a, nil

	case feeLiquidationDialogSavedMsg:
		a.invalidatePriceHistoryCache()
		return a, a.afterInvestmentSave(msg.savedDate, msg.savedID, "Fee via liquidation saved")

	case dividendDialogDataMsg:
		if seed, ok := a.takeInvestmentDialogSeed(); ok {
			a.dividend.applyData(msg.data, seed)
		}
		return a, nil

	case dividendDialogSavedMsg:
		// Reinvest dividends auto-create a price row; cash dividends do
		// not. The chart history cache is cheap to rebuild, so clear
		// unconditionally rather than branching on the variant.
		a.invalidatePriceHistoryCache()
		return a, a.afterInvestmentSave(msg.savedDate, msg.savedID, msg.note)

	case cashOperationDialogSavedMsg:
		return a, a.afterInvestmentSave(msg.savedDate, msg.savedID, msg.note)

	case transferSharesDialogDataMsg:
		if seed, ok := a.takeInvestmentDialogSeed(); ok {
			a.transferShares.applyData(msg.data, seed, a.investmentRegisterAccountID())
		}
		return a, nil

	case transferSharesDialogSavedMsg:
		return a, a.afterInvestmentSave(msg.savedDate, msg.savedID, "Share transfer saved")

	case stockSplitDialogDataMsg:
		a.stockSplit.applyData(msg.data, a.txnDialogLastSavedDate)
		return a, nil

	case stockSplitDialogSavedMsg:
		return a, a.afterCorporateActionSaved(msg.savedDate, "Stock split executed")

	case mergerDialogDataMsg:
		a.merger.applyData(msg.data, a.txnDialogLastSavedDate)
		return a, nil

	case mergerConfirmDataMsg:
		a.mergerConfirm.data = msg.data
		return a, nil

	case mergerDialogSavedMsg:
		return a, a.afterCorporateActionSaved(msg.savedDate, "Merger executed")

	case spinOffDialogDataMsg:
		a.spinOff.applyData(msg.data, a.txnDialogLastSavedDate)
		return a, nil

	case spinOffDialogSavedMsg:
		return a, a.afterCorporateActionSaved(msg.savedDate, "Spin-off executed")

	case spinOffPriceLookupMsg:
		return a.handleSpinOffPriceLookupResult(msg)

	case corporateActionViewLoadedMsg:
		a.corporateActions.data = msg.data
		a.corporateActions.buildTable()
		return a, nil

	case corporateActionDeletedMsg:
		a.statusbar.AddNotification("Corporate action reversed", widget.NotificationInfo)
		// Invalidate downstream view caches so re-entering them refetches.
		// The reversal of a split multiplies the stored prices again.
		a.portfolio.data = nil
		a.invalidatePriceHistoryCache()
		return a, a.corporateActions.load(a.corporateActionDeps())

	case scheduledViewDataLoadedMsg:
		a.scheduled.data = msg.data
		a.buildScheduledTable()
		return a, nil

	case tea.BackgroundColorMsg:
		a.lightBackground = !msg.IsDark()
		return a, nil

	case tea.ColorProfileMsg:
		a.pie.profile = msg.Profile
		return a, nil

	case uv.CellSizeEvent:
		if msg.Width > 0 && msg.Height > 0 {
			a.pie.cellW, a.pie.cellH = msg.Width, msg.Height
		}
		return a, nil

	case uv.KittyGraphicsEvent:
		if msg.Options.ID == termimg.QueryID && string(msg.Payload) == "OK" {
			a.pie.kittyOK = true
		}
		return a, nil

	case pieDrawnMsg:
		return a, a.pieDrawn(msg)

	case pieWrittenMsg:
		a.pieWritten(msg)
		return a, nil

	case reportsEditSecurityMsg:
		// While the security loaded, the drill-down can have closed or
		// another dialog opened; then the reply is stale.
		if a.reports.takeEditRequest(msg.request) && a.frontmostModal() == nil {
			a.openEditSecurity(msg.sec)
		}
		return a, nil

	case reportsViewDataLoadedMsg:
		a.reports.setData(msg.data)
		return a, nil

	case scheduledPostedMsg:
		return a, a.afterScheduledPosted(msg.loanPaidOff)

	// Skipping and deleting differ only in what the service did; both leave
	// the same two lists stale.
	case scheduledSkippedMsg, scheduledDeletedMsg:
		return a, tea.Batch(
			a.loadScheduledViewData(),
			a.loadScheduledDueCount(),
		)

	case transactionDialogDataMsg:
		a.txn.applyData(msg.data, a.sidebar.SelectedAccount(), a.txnDialogLastSavedDate)
		return a, nil

	case dialogSaveMsg:
		return a.applyDialogSave(msg)

	case transactionDialogSavedMsg:
		a.rememberSavedDate(msg.savedDate)
		return a, a.afterRegisterSave(msg.savedID)

	case createCategoryRequestMsg:
		// The request of a sub-dialog that is no longer open does nothing: a
		// second Enter before the first request came back asked again for
		// the category that the first one made.
		if !a.createCat.IsVisible() {
			return a, nil
		}
		if err := a.applyCreatedCategory(msg.request); err != nil {
			a.err = err
		}
		return a, nil

	case splitDialogSavedMsg:
		return a, a.afterRegisterSave(msg.savedID)

	case transferDialogDataMsg:
		a.transfer.applyData(msg.data, a.sidebar.SelectedAccountID(), a.txnDialogLastSavedDate)
		return a, nil

	case transferDialogSavedMsg:
		return a, a.afterTransferSave(msg)

	case scheduledDialogDataMsg:
		if a.sched.applyData(msg.data) {
			a.maybeAddEditAsLoanButton(msg.data.scheduled)
		}
		return a, nil

	case scheduledDialogSavedMsg:
		return a, tea.Batch(
			a.loadScheduledViewData(),
			a.loadScheduledDueCount(),
			a.loadSidebarData(),
		)

	case schedulePreviewDataMsg:
		a.schedPreviewDialog = NewSchedulePreviewDialog(
			msg.template, msg.accounts, msg.payees,
			msg.categoryOptions, msg.categoryIDs, msg.loanSplits,
		)
		a.schedPreviewDialog.SetCategories(msg.categories)
		a.schedPreviewDialog.applyOpenSign()
		return a, nil

	case schedulePreviewLoanBlockedMsg:
		return a, a.handleSchedulePreviewLoanBlocked(msg.paidOff, msg.err)

	case paycheckWizardDataMsg:
		a.paycheck.applyData(msg)
		return a, nil

	case loanWizardDataMsg:
		a.loan.applyData(msg)
		return a, nil

	case loanWizardSavedMsg:
		return a, a.afterLoanWizardSave()

	case autoPostCompletedMsg:
		return a, a.applyAutoPostResult(msg.summary)

	case accountDialogDataMsg:
		a.acct.applyData(msg.data)
		return a, nil

	case accountDialogSavedMsg:
		return a, a.afterAccountDialogSave()

	case ledgerMoveSavedMsg:
		// The move is one-way, so the undo history of its file is cleared,
		// as after a restore. Update drops the message of a move of a file
		// that is no longer open: that file had its own history.
		if a.undoManager != nil {
			a.undoManager.Clear()
		}
		a.statusbar.AddNotification(
			fmt.Sprintf("Backup created before the move: %s", backupFilename(msg.backupPath)),
			widget.NotificationInfo,
		)
		return a, a.afterAccountDialogSave()

	case fileDialogSavedMsg:
		a.endFileOperation(msg.path)
		return a.switchDatabase(msg.db)

	case fileAlreadyOpenMsg:
		return a, a.alreadyOpen(msg)

	case retiredSettledMsg:
		return a, a.retiredSettled(msg)

	case fileOpFailedMsg:
		a.endFileOperation(msg.path)
		if msg.reopen {
			// The open after the restore failed (reopenRestored). The App
			// stays on the closed handle of the rows before. The failure of
			// another open of the same file does not end the wait.
			a.endRestore()
		}
		a.err = msg.err
		return a, nil

	case restoreFailedMsg:
		if msg.db == a.restoring {
			a.endRestore()
		}
		// A restore is a write of its file: its failure names that file
		// when it is no longer open (writeFailure).
		a.err = a.writeFailure(errMsg{err: msg.err, wrote: fileOf{db: msg.db}})
		return a, nil

	case backupCreatedMsg:
		a.statusbar.AddNotification(
			fmt.Sprintf("Backup created: %s", backupFilename(msg.path)),
			widget.NotificationInfo,
		)
		return a, nil

	case restoreConfirmedMsg:
		return a.afterRestore(msg)

	case reconciliationStartedMsg:
		a.reconDialogLastStatementDate = msg.session.StatementDate
		// Esc closed the dialog while the session started, and another dialog
		// is open now: the full-screen view must not open behind it. A new
		// start for the account replaces the session.
		if a.frontmostModal() != nil {
			a.statusbar.AddNotification(
				fmt.Sprintf("Reconciliation of %s started. Start it again to work in it.", msg.account.Name),
				widget.NotificationInfo,
			)
			return a, nil
		}
		// Session started, switch to reconciliation view and load data. The
		// last session leaves the view first: a reload of the view made
		// while the new session loads would reload it, and be the newest load
		// (see loadOf).
		a.reconciliation.data, a.reconciliation.table = nil, nil
		a.switchView(ViewReconciliation)
		return a, a.loadReconciliationData(msg.session, msg.account)

	case reconciliationLoadedMsg:
		if msg.reload {
			return a, a.applyReconciliationReload(msg.data)
		}
		a.reconciliation.data = msg.data
		a.buildReconciliationTable()
		return a, nil

	case reconciliationClearedTotalMsg:
		// A total of a session that is no longer on screen changes nothing.
		if d := a.reconciliation.data; d != nil && d.session != nil && d.session.ID == msg.sessionID {
			d.clearedTotal = msg.clearedTotal
		}
		return a, nil

	case reconciliationFinishedMsg:
		return a, a.afterReconciliationFinished()

	case reconciliationCancelledMsg:
		return a, a.afterReconciliationCancelled()

	case accountDeletedMsg:
		a.switchView(ViewDashboard)
		return a, tea.Batch(a.loadSidebarData(), a.dashboard.load(a.dashboardDeps()))

	case accountClosedMsg:
		return a, a.afterAccountClosed()

	case undoResultMsg:
		return a, a.applyUndoResult(msg)

	case securityViewDataLoadedMsg:
		if a.securities.data != nil {
			msg.data.showHidden = a.securities.data.showHidden
		}
		a.securities.data = msg.data
		a.buildSecurityTable()
		return a, nil

	case securityAddedMsg:
		// Select the new security after the reload so it scrolls into view,
		// even if it sorts off-screen in a long list.
		a.securities.pendingSelectID = msg.id
		return a, a.afterSecurityChange("Security added")

	case securityUpdatedMsg:
		return a, a.afterSecurityChange("Security updated")

	case securityDeletedMsg:
		return a, a.afterSecurityChange("Security deleted")

	case securityHiddenMsg:
		note := "Security unhidden"
		if msg.hidden {
			note = "Security hidden"
		}
		return a, a.afterSecurityChange(note)

	case priceViewDataLoadedMsg:
		return a, a.prices.applyData(msg.data)

	case priceChartDebounceTickMsg:
		return a, a.prices.handleChartDebounceTick(a.priceDeps(), msg)

	case priceChartHistoryLoadedMsg:
		a.prices.applyChartHistory(msg)
		return a, nil

	case priceAddedMsg:
		return a, a.afterPriceChange("Price added", msg.securityID)

	case priceUpdatedMsg:
		return a, a.afterPriceChange("Price updated", msg.securityID)

	case priceDeletedMsg:
		return a, a.afterPriceChange("Price deleted", msg.securityID)

	case priceLookupResultMsg:
		return a.handlePriceLookupResult(msg)

	case priceImportedMsg:
		return a, a.afterPriceChange(
			fmt.Sprintf("Imported %d prices (%d skipped)", msg.imported, msg.skipped),
			msg.securityIDs...,
		)

	case importDialogOpenMsg:
		a.importer.showOptions(msg.accounts, msg.defaultAccountID)
		return a, nil

	case importPreviewedMsg:
		a.importer.showConfirm(msg.state, msg.result)
		return a, nil

	case importNeedsSourceMsg:
		a.importer.showSourcePicker(msg.state, msg.sources)
		return a, nil

	case importCompletedMsg:
		return a, a.applyImportResult(msg)

	case linkTransfersPreviewedMsg:
		a.linkTransfers.showPreview(msg.result)
		return a, nil

	case linkTransfersCompletedMsg:
		return a, a.applyLinkTransfersResult(msg)

	case priceRefreshCompleteMsg:
		return a, a.applyPriceRefreshResult(msg)

	case errMsg:
		if a.cancelledOpening(msg) {
			return a, nil
		}
		a.err = a.writeFailure(msg)
		// A view that waits for this load stops saying that it loads.
		if l := msg.load; l.seq != nil {
			l.seq.fail(l.n)
		}
		return a, nil
	}

	return a, nil
}
