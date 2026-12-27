package tui

import (
	"context"
	"fmt"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// scheduledDueCountMsg is sent when the count of due scheduled transactions is loaded.
type scheduledDueCountMsg struct {
	count int
	fileOf
	loadOf
}

// scheduledViewState is everything the Scheduled view owns. Its zero value is
// the view before its first load.
type scheduledViewState struct {
	data  *scheduledViewData
	table *widget.Table
	// loads orders the loads of the view, and dueCounts the loads of the
	// count of due schedules on the status bar (see loadOf).
	loads, dueCounts loadSeq
}

// reset gives the view the state that it has before its first load.
func (s *scheduledViewState) reset() { *s = scheduledViewState{} }

// scheduledViewData holds the loaded data for the scheduled transactions view.
type scheduledViewData struct {
	dueTxns       []*scheduled.Transaction
	upcomingTxns  []*scheduled.Transaction
	allTxns       []*scheduled.Transaction // combined: due first, then upcoming
	dueCount      int                      // number of due items (index boundary)
	payeeNames    map[types.ID]string
	accountNames  map[types.ID]string
	categoryNames map[types.ID]string
	// accountCurrencies maps an account to its currency code, so a
	// schedule's amount shows in its account's currency. An account not in
	// it shows dollars.
	accountCurrencies map[types.ID]string
}

// scheduledViewDataLoadedMsg is sent when scheduled view data has been loaded.
type scheduledViewDataLoadedMsg struct {
	data *scheduledViewData
	fileOf
	loadOf
}

// scheduledPostedMsg is sent when a scheduled transaction has been posted.
// loanPaidOff is set when the post completed a loan-shaped schedule (the loan
// balance reached ≥ 0), so the handler can show the payoff toast.
type scheduledPostedMsg struct {
	loanPaidOff bool
	fileOf
}

// scheduledSkippedMsg is sent when a scheduled transaction has been skipped.
type scheduledSkippedMsg struct{ fileOf }

// scheduledDeletedMsg is sent when a scheduled transaction has been deleted.
type scheduledDeletedMsg struct{ fileOf }

// autoPostCompletedMsg is sent when auto-posting on file open completes.
type autoPostCompletedMsg struct {
	summary *scheduled.AutoPostSummary
	fileOf
}

// autoPostOnFileOpen returns a command that runs auto-posting on startup.
//
// A schedule that fails does not stop the others: AutoPost then returns the
// summary of what it posted together with the error. The command gives both:
// the summary in autoPostCompletedMsg, which pushes the undo step of the posts
// (tagged with its file, see fileOf), and the error in an errMsg, which is
// not tagged, as the failure of a write is not.
func (a *App) autoPostOnFileOpen() tea.Cmd {
	if a.services.Scheduled == nil {
		return nil
	}
	svc := a.services
	file := a.fileOfOpen()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		summary, err := svc.Scheduled.AutoPost(ctx)
		completed := autoPostCompletedMsg{summary: summary, fileOf: file}
		if err == nil {
			return completed
		}
		failed := errMsg{err: fmt.Errorf("auto-post of scheduled transactions failed: %w", err)}
		if summary == nil {
			return failed
		}
		return tea.BatchMsg{
			func() tea.Msg { return completed },
			func() tea.Msg { return failed },
		}
	})
}

// loadScheduledDueCount returns a command that loads the count of due scheduled transactions.
func (a *App) loadScheduledDueCount() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.scheduled.dueCounts.tag()
	return asFileLoad(file, func(ctx context.Context) tea.Msg {
		if svc.Scheduled == nil {
			return nil
		}
		due, err := svc.Scheduled.ListDue(ctx, types.Today())
		if err != nil {
			return errMsg{err: err, fileOf: file}
		}
		return scheduledDueCountMsg{count: len(due), fileOf: file, loadOf: load}
	})
}

// loadScheduledViewData returns a command that loads all data needed for the scheduled transactions view.
func (a *App) loadScheduledViewData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.scheduled.loads.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &scheduledViewData{
			payeeNames:        make(map[types.ID]string),
			accountNames:      make(map[types.ID]string),
			categoryNames:     make(map[types.ID]string),
			accountCurrencies: make(map[types.ID]string),
		}

		// Load due scheduled transactions
		if svc.Scheduled != nil {
			due, err := svc.Scheduled.ListDue(ctx, types.Today())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.dueTxns = due
			data.dueCount = len(due)

			// Every active schedule belongs on this view — the user wants to
			// see the next occurrence of each, regardless of how far out it
			// is. A bounded "upcoming" window hid monthly+ schedules from
			// view right after posting, since the next occurrence was past
			// the cutoff.
			all, err := svc.Scheduled.List(ctx)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			dueIDs := make(map[string]bool, len(due))
			for _, d := range due {
				dueIDs[d.ID.String()] = true
			}
			var filteredUpcoming []*scheduled.Transaction
			for _, u := range all {
				if dueIDs[u.ID.String()] {
					continue
				}
				if u.IsCompleted() {
					continue
				}
				filteredUpcoming = append(filteredUpcoming, u)
			}
			data.upcomingTxns = filteredUpcoming

			// Build combined list: due first, then upcoming
			data.allTxns = make([]*scheduled.Transaction, 0, len(due)+len(filteredUpcoming))
			data.allTxns = append(data.allTxns, due...)
			data.allTxns = append(data.allTxns, filteredUpcoming...)
		}

		// Load payee names
		if svc.Payee != nil {
			payees, err := svc.Payee.List(ctx)
			if err == nil {
				for _, p := range payees {
					data.payeeNames[p.ID] = p.Name
				}
			}
		}

		// Load account names, closed accounts included: a closed account
		// keeps its schedules until they are redirected.
		if svc.Account != nil {
			accounts, err := svc.Account.List(ctx, false)
			if err == nil {
				for _, acc := range accounts {
					data.accountNames[acc.ID] = acc.Name
					data.accountCurrencies[acc.ID] = acc.Currency
				}
			}
		}

		// Load category names
		if svc.Category != nil {
			categories, err := svc.Category.List(ctx)
			if err == nil {
				for _, c := range categories {
					data.categoryNames[c.ID] = c.Name
				}
			}
		}

		return scheduledViewDataLoadedMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// handleScheduledKeys handles key presses in the scheduled transactions view.
func (a *App) handleScheduledKeys(msg tea.KeyPressMsg) (handled bool, cmd tea.Cmd) {
	// Handle Tab to switch focus between sidebar and table
	if key.Matches(msg, a.keys.Tab) || key.Matches(msg, a.keys.ShiftTab) {
		if a.sidebar.IsFocused() {
			a.sidebar.SetFocused(false)
			if a.scheduled.table != nil {
				a.scheduled.table.SetFocused(true)
			}
		} else {
			a.sidebar.SetFocused(true)
			if a.scheduled.table != nil {
				a.scheduled.table.SetFocused(false)
			}
		}
		return true, nil
	}

	// If sidebar has focus, delegate to sidebar handling
	if a.sidebar.IsFocused() {
		return a.handleSidebarKeys(msg)
	}

	// widget.Table-focused key handling
	if a.scheduled.table == nil || a.scheduled.data == nil {
		return false, nil
	}

	switch {
	case key.Matches(msg, a.keys.Up):
		a.scheduled.table.MoveUp()
	case key.Matches(msg, a.keys.Down):
		a.scheduled.table.MoveDown()
	case msg.String() == "home" || msg.String() == "g":
		a.scheduled.table.MoveToTop()
	case msg.String() == "end" || msg.String() == "G":
		a.scheduled.table.MoveToBottom()
	case msg.String() == "pgup":
		tableHeight := max(a.height-6, 1)
		a.scheduled.table.PageUp(tableHeight)
	case msg.String() == "pgdown":
		tableHeight := max(a.height-6, 1)
		a.scheduled.table.PageDown(tableHeight)
	case key.Matches(msg, a.keys.Enter):
		// MS-019: Enter opens the preview dialog instead of posting
		// directly. The save handler (which creates the real
		// transaction and advances the schedule) lands in MS-020 via
		// the preview dialog's Submit action.
		return true, a.loadSchedulePreviewData()
	case msg.String() == "s":
		return true, a.skipSelectedScheduled()
	case key.Matches(msg, a.keys.Delete):
		return true, a.deleteSelectedScheduled()
	case key.Matches(msg, a.keys.New):
		return true, a.loadNewScheduledDialogData()
	case msg.String() == "t":
		return true, a.loadNewScheduledTransferDialogData()
	case key.Matches(msg, a.keys.Edit):
		return true, a.loadEditScheduledDialogData()
	default:
		return false, nil
	}

	return true, nil
}

// skipSelectedScheduled skips the currently selected scheduled transaction.
func (a *App) skipSelectedScheduled() tea.Cmd {
	if a.scheduled.data == nil || a.scheduled.table == nil || a.services.Scheduled == nil {
		return nil
	}

	cursor := a.scheduled.table.Cursor()
	if cursor < 0 || cursor >= len(a.scheduled.data.allTxns) {
		return nil
	}

	st := a.scheduled.data.allTxns[cursor]
	svc := a.services
	undoManager := a.undoManager
	file := a.fileOfOpen()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if undoManager == nil {
			return errMsg{err: fmt.Errorf("undo manager not available")}
		}
		cmd := undo.NewSkipScheduledTransactionCommand(svc.Scheduled, st.ID)
		if err := undoManager.Execute(ctx, cmd); err != nil {
			return errMsg{err: err}
		}
		return scheduledSkippedMsg{fileOf: file}
	})
}

// deleteSelectedScheduled deletes the currently selected scheduled transaction.
func (a *App) deleteSelectedScheduled() tea.Cmd {
	if a.scheduled.data == nil || a.scheduled.table == nil || a.services.Scheduled == nil {
		return nil
	}

	cursor := a.scheduled.table.Cursor()
	if cursor < 0 || cursor >= len(a.scheduled.data.allTxns) {
		return nil
	}

	st := a.scheduled.data.allTxns[cursor]
	svc := a.services
	undoManager := a.undoManager
	file := a.fileOfOpen()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if undoManager == nil {
			return errMsg{err: fmt.Errorf("undo manager not available")}
		}
		cmd := undo.NewDeleteScheduledTransactionCommand(svc.Scheduled, st.ID)
		if err := undoManager.Execute(ctx, cmd); err != nil {
			return errMsg{err: err}
		}
		return scheduledDeletedMsg{fileOf: file}
	})
}

// renderScheduled renders the scheduled transactions view.
func (a *App) renderScheduled() string {
	if a.scheduled.data == nil {
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render(loadingText(a.scheduled.loads, "scheduled transactions"))
	}

	contentWidth := a.styles.ContentWidth()

	var sections []string

	// Title row: SCHEDULED + counts
	titleText := "SCHEDULED TRANSACTIONS"
	countText := ""
	if a.scheduled.data.dueCount > 0 {
		countText = fmt.Sprintf("%d due", a.scheduled.data.dueCount)
	}
	padding := max(contentWidth-lipgloss.Width(titleText)-lipgloss.Width(countText)-4, 1)
	titleRow := a.styles.Title.Render(titleText)
	if countText != "" {
		titleRow += strings.Repeat(" ", padding) + a.styles.Alert.Render(countText)
	}
	sections = append(sections, titleRow)

	// Separator
	sepWidth := max(contentWidth-4, 1)
	sections = append(sections, a.styles.Muted.Render(strings.Repeat("─", sepWidth)))

	if len(a.scheduled.data.allTxns) == 0 {
		sections = append(sections, "")
		sections = append(sections, a.styles.Muted.Render("  No scheduled transactions"))
		sections = append(sections, "")
		sections = append(sections, a.styles.Muted.Render("  Press 'n' to create a new scheduled transaction"))
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render(strings.Join(sections, "\n"))
	}

	// widget.Table
	headerHeight := 1
	statusBarHeight := 1
	titleHeight := 2   // title + separator
	paddingHeight := 2 // top/bottom padding
	tableHeight := max(a.height-headerHeight-statusBarHeight-titleHeight-paddingHeight, 1)

	if a.scheduled.table != nil {
		tableWidth := max(contentWidth-4, 1)
		sections = append(sections, a.scheduled.table.Render(a.styles, tableWidth, tableHeight))
		if info := a.scheduled.table.ScrollInfo(tableHeight - 2); info != "" {
			sections = append(sections, a.styles.Muted.Render("  "+info))
		}
	}

	return lipgloss.NewStyle().
		Padding(1, 2).
		Render(strings.Join(sections, "\n"))
}

// buildScheduledTable creates and populates the table for the scheduled view.
func (a *App) buildScheduledTable() {
	if a.scheduled.data == nil {
		return
	}

	rows := make([][]string, len(a.scheduled.data.allTxns))
	for i, st := range a.scheduled.data.allTxns {
		rows[i] = a.formatScheduledRow(st, i < a.scheduled.data.dueCount)
	}

	columns := fitNumberColumns([]widget.Column{
		{Header: " ", Width: 3, Align: widget.AlignCenter},
		{Header: "Next Date", Width: 10, Align: widget.AlignLeft},
		{Header: "Payee", MinWidth: 12, Align: widget.AlignLeft},
		{Header: "Amount", Width: 12, Align: widget.AlignRight},
		{Header: "Frequency", Width: 10, Align: widget.AlignLeft},
		{Header: "Account", MinWidth: 10, Align: widget.AlignLeft},
		{Header: "Auto", Width: 10, Align: widget.AlignLeft},
	}, rows)

	if a.scheduled.table == nil {
		a.scheduled.table = widget.NewTable(columns)
	} else {
		a.scheduled.table.SetColumns(columns)
	}
	a.scheduled.table.SetRows(rows)
}

// formatScheduledRow formats a scheduled transaction into table row strings.
func (a *App) formatScheduledRow(st *scheduled.Transaction, isDue bool) []string {
	// Status indicator
	status := " ○"
	if isDue {
		today := types.Today()
		if st.NextDate.Equal(today) {
			status = " ●"
		} else {
			status = "!●"
		}
	}

	// Next date
	dateStr := st.NextDate.Time().Format("01/02/06")

	// Payee — for a transfer schedule there is no payee; show the
	// destination account as "→ To" in this column instead.
	payee := ""
	if st.IsTransfer() {
		if name, ok := a.scheduled.data.accountNames[st.TransferAccountID.ID]; ok {
			payee = "→ " + name
		} else {
			payee = "→ transfer"
		}
	} else if st.HasPayee() {
		if name, ok := a.scheduled.data.payeeNames[st.PayeeID.ID]; ok {
			payee = name
		}
	}

	// Amount
	amount := "~variable"
	if st.HasAmount() {
		amount = formatDashboardMoneyIn(st.Amount.Money, a.scheduled.data.accountCurrencies[st.AccountID])
	}

	// Frequency
	freq := st.Frequency.DisplayName()

	// Account
	account := ""
	if name, ok := a.scheduled.data.accountNames[st.AccountID]; ok {
		account = name
	}

	// Auto-post indicator
	autoIndicator := ""
	if st.IsAutoPost() {
		switch st.PostLeadDays {
		case 3:
			autoIndicator = "[Auto 3d]"
		case 7:
			autoIndicator = "[Auto 7d]"
		default:
			autoIndicator = "[Auto]"
		}
	}

	return []string{status, dateStr, payee, amount, freq, account, autoIndicator}
}

// loanPaidOffToast is shown when a posting retires a loan. Closing the account
// is the user's call, so the app invites rather than acts. Both the post path
// and the blocked-preview path use it.
const loanPaidOffToast = "Loan paid off — close the account from the Accounts menu when ready."

// applyScheduledDueCount replaces the due-count alert of the status bar, or
// removes it when nothing is due. The other notifications stay: a count lands
// after each post and each open of a file, and it must not remove what they
// just told the user ("Auto-posted 2 scheduled transaction(s)").
func (a *App) applyScheduledDueCount(count int) {
	a.statusbar.RemoveNotification(a.dueNotifID)
	a.dueNotifID = 0
	if count <= 0 {
		return
	}
	text := fmt.Sprintf("%d scheduled due", count)
	if count == 1 {
		text = "1 scheduled due"
	}
	a.dueNotifID = a.statusbar.AddNotificationWithID(text, widget.NotificationAlert)
}

// afterScheduledPosted reloads everything a posting can change and, when the
// posting retired a loan, toasts the invitation to close the account.
func (a *App) afterScheduledPosted(loanPaidOff bool) tea.Cmd {
	cmds := []tea.Cmd{
		a.loadScheduledViewData(),
		a.loadSidebarData(),
		a.loadScheduledDueCount(),
	}
	if loanPaidOff && a.statusbar != nil {
		a.statusbar.SetToast(loanPaidOffToast, widget.NotificationInfo)
		cmds = append(cmds, widget.ClearToastCmd())
	}
	return tea.Batch(cmds...)
}

// applyAutoPostResult notifies, registers the whole batch as one undo step,
// and reloads what auto-posting changed. A run that posted nothing is silent.
func (a *App) applyAutoPostResult(summary *scheduled.AutoPostSummary) tea.Cmd {
	if summary == nil || summary.PostedCount == 0 {
		return nil
	}
	a.statusbar.AddNotification(
		fmt.Sprintf("Auto-posted %d scheduled transaction(s)", summary.PostedCount),
		widget.NotificationInfo,
	)
	// Register auto-post as a single undo step
	if a.undoManager != nil && a.db != nil && a.services.Transaction != nil && a.services.Scheduled != nil {
		a.undoManager.Push(undo.NewAutoPostCommand(a.db, a.services.Transaction, a.services.Transfer, a.services.Scheduled, summary))
	}
	// Reload data since auto-posting created transactions
	return tea.Batch(
		a.loadSidebarData(),
		a.loadScheduledDueCount(),
		a.dashboard.load(a.dashboardDeps()),
	)
}
