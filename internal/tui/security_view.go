package tui

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strings"

	"charm.land/bubbles/v2/key"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// securityViewState is everything the Securities view owns. Its zero value is
// the view before its first load.
type securityViewState struct {
	data  *securityViewData
	table *widget.Table

	// After adding a security, the table build step moves the cursor onto the
	// row whose security ID matches, so a freshly added ticker scrolls into
	// view rather than leaving the cursor wherever it was. Selecting by ID
	// (not position) lands on the row even though the list is sorted by ticker.
	// NilID means "no pending selection"; the build step clears it after use.
	pendingSelectID types.ID
	// loads orders the loads of the view (see loadOf).
	loads loadSeq
}

// reset gives the view the state that it has before its first load.
func (s *securityViewState) reset() { *s = securityViewState{} }

// securityViewData holds the loaded data for the security management view.
type securityViewData struct {
	securities  []*security.Security
	showHidden  bool
	searchQuery string
	searching   bool
}

// filteredSecurities returns securities filtered by hidden status and search query.
func (d *securityViewData) filteredSecurities() []*security.Security {
	var result []*security.Security
	query := strings.ToLower(strings.TrimSpace(d.searchQuery))

	for _, sec := range d.securities {
		// Filter by hidden status
		if !d.showHidden && sec.Hidden {
			continue
		}

		// Filter by search query
		if query != "" {
			tickerMatch := strings.Contains(strings.ToLower(sec.Ticker), query)
			nameMatch := strings.Contains(strings.ToLower(sec.Name), query)
			if !tickerMatch && !nameMatch {
				continue
			}
		}

		result = append(result, sec)
	}

	// Sort by ticker
	sort.Slice(result, func(i, j int) bool {
		return result[i].Ticker < result[j].Ticker
	})

	return result
}

// securityViewDataLoadedMsg is sent when security view data has been loaded.
type securityViewDataLoadedMsg struct {
	data *securityViewData
	fileOf
	loadOf
}

// securityAddedMsg is sent when a security has been added. id carries the new
// security's ID so the view can select it (and scroll it into view) after the
// reload.
type securityAddedMsg struct {
	id types.ID
	fileOf
}

// securityUpdatedMsg is sent when a security has been updated.
type securityUpdatedMsg struct{ fileOf }

// securityDeletedMsg is sent when a security has been deleted.
type securityDeletedMsg struct{ fileOf }

// securityHiddenMsg is sent when a security's hidden status changes.
type securityHiddenMsg struct {
	hidden bool
	fileOf
}

// loadSecurityViewData returns a command that loads security view data.
func (a *App) loadSecurityViewData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.securities.loads.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		if svc.Security == nil {
			return errMsg{err: fmt.Errorf("security service not available"), fileOf: file}
		}

		securities, err := svc.Security.List(ctx, security.Filter{})
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to load securities: %w", err), fileOf: file}
		}

		// The filters are set when the message comes (applySecurityViewData):
		// the user can change them while the load runs.
		data := &securityViewData{securities: securities}

		return securityViewDataLoadedMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// applySecurityViewData installs freshly loaded securities. The hidden filter
// and the search are the user's, not the load's, so they stay as they are now.
//
// A security that was just added must show. When the kept search leaves it out,
// the search ends.
func (a *App) applySecurityViewData(data *securityViewData) {
	if old := a.securities.data; old != nil {
		data.showHidden = old.showHidden
		data.searchQuery, data.searching = old.searchQuery, old.searching
	}
	a.securities.data = data
	a.buildSecurityTable()

	added := a.securities.pendingSelectID // nil when the build selected it
	if data.searching || data.searchQuery == "" || added.IsNil() {
		return
	}
	if slices.ContainsFunc(data.securities, func(sec *security.Security) bool { return sec.ID == added }) {
		data.searchQuery = ""
		a.buildSecurityTable()
	}
}

// buildSecurityTable creates and populates the table for the security view.
func (a *App) buildSecurityTable() {
	if a.securities.data == nil {
		return
	}

	columns := []widget.Column{
		{Header: "Ticker", Width: 10, Align: widget.AlignLeft},
		{Header: "Name", MinWidth: 15, Align: widget.AlignLeft},
		{Header: "Type", Width: 12, Align: widget.AlignLeft},
		{Header: "Asset Class", Width: 20, Align: widget.AlignLeft},
		{Header: "Currency", Width: 8, Align: widget.AlignCenter},
		{Header: "Status", Width: 8, Align: widget.AlignCenter},
	}

	if a.securities.table == nil {
		a.securities.table = widget.NewTable(columns)
	} else {
		a.securities.table.SetColumns(columns)
	}

	filtered := a.securities.data.filteredSecurities()
	rows := make([][]string, len(filtered))
	for i, sec := range filtered {
		rows[i] = a.formatSecurityRow(sec)
	}
	a.securities.table.SetRows(rows)
	a.securities.table.SetFocused(true)

	// After adding a security, move the cursor onto the just-added row by
	// matching its ID. Selecting by ID (not position) lands on the row even
	// though the list is sorted by ticker, and the next render scrolls it into
	// view. The pending ID is cleared only once a matching row is found: this
	// table is also rebuilt synchronously by the 'f' hidden-filter toggle and by
	// search keystrokes, which can fire against the still-stale list in the
	// brief window before the post-add reload lands. Clearing only on a match
	// lets such a stale rebuild pass without consuming the request, so the
	// reload that actually contains the new security still selects it.
	if !a.securities.pendingSelectID.IsNil() {
		for i, sec := range filtered {
			if sec.ID == a.securities.pendingSelectID {
				a.securities.table.SetCursor(i)
				a.securities.pendingSelectID = types.NilID
				break
			}
		}
	}
}

// formatSecurityRow formats a security into a table row.
func (a *App) formatSecurityRow(sec *security.Security) []string {
	status := "Active"
	if sec.Hidden {
		status = "Hidden"
	}

	return []string{
		sec.Ticker,
		sec.Name,
		sec.SecurityType.DisplayName(),
		sec.AssetClass.DisplayName(),
		sec.Currency,
		status,
	}
}

// selectedSecurity returns the currently selected security based on table cursor.
func (a *App) selectedSecurity() *security.Security {
	if a.securities.data == nil || a.securities.table == nil {
		return nil
	}

	filtered := a.securities.data.filteredSecurities()
	cursor := a.securities.table.Cursor()
	if cursor < 0 || cursor >= len(filtered) {
		return nil
	}
	return filtered[cursor]
}

// renderSecurityView renders the security management view.
func (a *App) renderSecurityView() string {
	if a.securities.data == nil {
		return lipgloss.NewStyle().
			Padding(1, 2).
			Render(loadingText(a.securities.loads, "securities"))
	}

	contentWidth := a.styles.ContentWidth()

	var sections []string

	// Header: SECURITIES + filter status
	titleText := "SECURITIES"
	hiddenStatus := "Hidden: off"
	if a.securities.data.showHidden {
		hiddenStatus = "Hidden: on"
	}
	if a.securities.data.searchQuery != "" {
		hiddenStatus += "  Search: " + a.securities.data.searchQuery
	}
	padding := max(contentWidth-lipgloss.Width(titleText)-lipgloss.Width(hiddenStatus)-4, 1)
	headerRow := a.styles.Title.Render(titleText) + strings.Repeat(" ", padding) + a.styles.Muted.Render(hiddenStatus)
	sections = append(sections, headerRow)

	// Separator
	sepWidth := max(contentWidth-4, 1)
	sections = append(sections, a.styles.Muted.Render(strings.Repeat("─", sepWidth)))

	// widget.Table
	headerHeight := 1
	statusBarHeight := 1
	titleHeight := 2  // title + separator
	footerHeight := 1 // hint line
	paddingHeight := 2
	tableHeight := max(a.height-headerHeight-statusBarHeight-titleHeight-footerHeight-paddingHeight, 1)

	filtered := a.securities.data.filteredSecurities()
	if a.securities.table != nil && len(filtered) > 0 {
		tableWidth := max(contentWidth-4, 1)
		sections = append(sections, a.securities.table.Render(a.styles, tableWidth, tableHeight))
		if info := a.securities.table.ScrollInfo(tableHeight - 2); info != "" {
			sections = append(sections, a.styles.Muted.Render("  "+info))
		}
	} else {
		sections = append(sections, "")
		sections = append(sections, a.styles.Muted.Render("  No securities found"))
	}

	return lipgloss.NewStyle().
		Padding(1, 2).
		Render(strings.Join(sections, "\n"))
}

// handleSecurityViewKeys handles key presses in the securities view.
func (a *App) handleSecurityViewKeys(msg tea.KeyPressMsg) (handled bool, cmd tea.Cmd) {
	if a.securities.data == nil {
		return false, nil
	}

	// Handle search mode
	if a.securities.data.searching {
		a.handleSecuritySearchKey(msg)
		return true, nil
	}
	// Esc clears a kept search and stays, as in the register.
	if key.Matches(msg, a.keys.Escape) && a.securities.data.searchQuery != "" {
		a.clearSecuritySearch()
		return true, nil
	}

	switch {
	case key.Matches(msg, a.keys.Up):
		if a.securities.table != nil {
			a.securities.table.MoveUp()
		}
	case key.Matches(msg, a.keys.Down):
		if a.securities.table != nil {
			a.securities.table.MoveDown()
		}
	case msg.String() == "home" || msg.String() == "g":
		if a.securities.table != nil {
			a.securities.table.MoveToTop()
		}
	case msg.String() == "end" || msg.String() == "G":
		if a.securities.table != nil {
			a.securities.table.MoveToBottom()
		}
	case msg.String() == "pgup":
		if a.securities.table != nil {
			tableHeight := max(a.height-10, 1)
			a.securities.table.PageUp(tableHeight)
		}
	case msg.String() == "pgdown":
		if a.securities.table != nil {
			tableHeight := max(a.height-10, 1)
			a.securities.table.PageDown(tableHeight)
		}
	case msg.String() == "f":
		// Toggle hidden filter
		a.securities.data.showHidden = !a.securities.data.showHidden
		a.buildSecurityTable()
	case key.Matches(msg, a.keys.Search):
		// Enter search mode
		a.securities.data.searching = true
		a.securities.data.searchQuery = ""
	case key.Matches(msg, a.keys.New):
		// Open add security dialog
		d := buildAddSecurityDialog()
		d.SetVisible(true)
		a.security = securitySurface{dlg: d, mode: securityDialogModeAdd}
		return true, nil
	case key.Matches(msg, a.keys.Enter):
		// Open edit dialog for selected security
		if sec := a.selectedSecurity(); sec != nil {
			a.openEditSecurity(sec)
		}
		return true, nil
	case msg.String() == "h":
		// Toggle hidden status of selected security
		sec := a.selectedSecurity()
		if sec != nil {
			return true, a.toggleSecurityHidden(sec)
		}
	case key.Matches(msg, a.keys.Delete):
		// Delete selected security (with confirmation)
		sec := a.selectedSecurity()
		if sec != nil {
			secID := sec.ID
			label := sec.Name
			if sec.Ticker != "" {
				label = fmt.Sprintf("%s (%s)", sec.Ticker, sec.Name)
			}
			svc := a.services
			file, save := a.fileOfOpen(), a.undoable("Delete security")
			a.showConfirmDialog(
				"Delete Security",
				fmt.Sprintf("Delete %s?", label),
				asWrite(file, func(ctx context.Context) tea.Msg {
					if svc.Security == nil {
						return errMsg{err: fmt.Errorf("security service not available")}
					}
					if err := save(ctx, func(ctx context.Context) error { return svc.Security.Delete(ctx, secID) }); err != nil {
						return errMsg{err: err}
					}
					return securityDeletedMsg{fileOf: file}
				}),
			)
		}
	case msg.String() == "s":
		// Open stock split dialog for selected security
		sec := a.selectedSecurity()
		if sec != nil {
			secID := sec.ID
			a.stockSplit.preSelectedID = &secID
		}
		return true, a.loadStockSplitDialogData()
	case msg.String() == "m":
		// Open merger dialog for selected security
		sec := a.selectedSecurity()
		if sec != nil {
			secID := sec.ID
			a.merger.preSelectedID = &secID
		}
		return true, a.loadMergerDialogData()
	case msg.String() == "o":
		// Open spin-off dialog for selected security
		sec := a.selectedSecurity()
		if sec != nil {
			secID := sec.ID
			a.spinOff.preSelectedID = &secID
		}
		return true, a.loadSpinOffDialogData()
	case msg.String() == "p":
		// Navigate to prices view for selected security
		sec := a.selectedSecurity()
		if sec != nil {
			a.switchView(ViewPrices)
			return true, a.prices.loadForSecurity(a.priceDeps(), sec)
		}
	case msg.String() == "u":
		// Refresh prices for all visible securities from the default provider.
		return true, a.startPriceRefresh()
	case msg.String() == "a":
		// Open the global corporate-action register, pre-filtered to the
		// highlighted ticker (so it acts as a per-security drill-in).
		if sec := a.selectedSecurity(); sec != nil {
			a.corporateActions.filter = sec.Ticker
		} else {
			a.corporateActions.filter = ""
		}
		a.switchView(ViewCorporateActions)
		return true, a.corporateActions.load(a.corporateActionDeps())
	default:
		return false, nil
	}

	return true, nil
}

// handleSecuritySearchKey handles key presses while in search mode.
func (a *App) handleSecuritySearchKey(msg tea.KeyPressMsg) {
	switch {
	case key.Matches(msg, a.keys.Escape):
		a.clearSecuritySearch()
	case key.Matches(msg, a.keys.Enter):
		a.securities.data.searching = false
		// Keep the search query active
	case msg.String() == "backspace":
		if a.securities.data.searchQuery != "" {
			a.securities.data.searchQuery = widget.DropLastGrapheme(a.securities.data.searchQuery)
			a.buildSecurityTable()
		}
	case msg.Text != "":
		a.securities.data.searchQuery += msg.Text
		a.buildSecurityTable()
	}
}

// clearSecuritySearch ends the search and drops its query, so every security
// shows again, with the cursor kept on the security that it was on.
func (a *App) clearSecuritySearch() {
	if sel := a.selectedSecurity(); sel != nil {
		a.securities.pendingSelectID = sel.ID
	}
	a.securities.data.searching = false
	a.securities.data.searchQuery = ""
	a.buildSecurityTable()
}

// toggleSecurityHidden toggles the hidden status of a security.
func (a *App) toggleSecurityHidden(sec *security.Security) tea.Cmd {
	hidden := sec.Hidden
	secID := sec.ID
	svc := a.services
	description := "Hide security"
	if hidden {
		description = "Unhide security"
	}
	file, save := a.fileOfOpen(), a.undoable(description)
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Security == nil {
			return errMsg{err: fmt.Errorf("security service not available")}
		}
		if err := save(ctx, func(ctx context.Context) error {
			if hidden {
				return svc.Security.Unhide(ctx, secID)
			}
			return svc.Security.Hide(ctx, secID)
		}); err != nil {
			return errMsg{err: err}
		}
		return securityHiddenMsg{hidden: !hidden, fileOf: file}
	})
}

// Security dialog types and builders

// securitySurface is the Security add/edit dialog's state. mode selects add vs
// edit; editID is meaningful only when mode is securityDialogModeEdit.
type securitySurface struct {
	modalSurface
	mode   securityDialogMode
	editID types.ID
}

// IsVisible must be declared here rather than promoted from modalSurface — see
// the note on modalSurface.
func (s *securitySurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

type securityDialogMode int

const (
	securityDialogModeAdd securityDialogMode = iota
	securityDialogModeEdit
)

// buildAddSecurityDialog builds the dialog for adding a new security.
func buildAddSecurityDialog() *dialog.Dialog {
	d := dialog.NewDialog("Add Security")
	d.SetWidth(76)

	d.AddTextField("Ticker", "", "e.g. AAPL (optional)", 20)

	f := d.AddTextField("Name", "", "e.g. Apple Inc.", 50)
	f.Required = true

	d.AddTextField("ISIN", "", "e.g. US0378331005 (optional)", 12)

	typeOptions := make([]string, len(security.AllTypes()))
	for i, t := range security.AllTypes() {
		typeOptions[i] = t.DisplayName()
	}
	d.AddSelectField("Type", typeOptions, 0)

	acOptions := make([]string, len(security.AllAssetClasses()))
	for i, ac := range security.AllAssetClasses() {
		acOptions[i] = ac.DisplayName()
	}
	d.AddSelectField("Asset Class", acOptions, len(acOptions)-1) // Default: Unclassified (last)

	currencyOptions, usd := securityCurrencyOptions("USD")
	d.AddSelectField("Currency", currencyOptions, usd)

	d.AddTextField("Exchange", "", "e.g. NASDAQ", 20)

	d.SetButtons([]dialog.DialogButton{
		{Label: "Save", Primary: true},
		{Label: "Cancel"},
	})

	return d
}

// commonSecurityCurrencies are the codes that the Currency picker of the
// security form always lists.
var commonSecurityCurrencies = []string{"USD", "EUR", "GBP", "CAD", "JPY", "CHF", "AUD"}

// securityCurrencyOptions gives the options of the Currency picker of the
// security form and the index of current in them. The picker lists the common
// codes. A security in another code (the CLI takes any 3-letter code) gets
// its own code as one more option. Without it the edit form opened on USD, and
// Save changed the currency of the security (HIGH-42). A code is found without
// case, as account.CheckTransferCurrency compares codes, so "eur" selects EUR.
func securityCurrencyOptions(current string) ([]string, int) {
	options := slices.Clone(commonSecurityCurrencies)
	for i, c := range options {
		if strings.EqualFold(c, current) {
			return options, i
		}
	}
	if current == "" {
		return options, 0
	}
	return append(options, current), len(options)
}

// buildEditSecurityDialog builds the dialog for editing an existing security.
func buildEditSecurityDialog(sec *security.Security) *dialog.Dialog {
	d := dialog.NewDialog("Edit Security")
	d.SetWidth(76)

	d.AddTextField("Ticker", sec.Ticker, "e.g. AAPL (optional)", 20)

	f := d.AddTextField("Name", sec.Name, "e.g. Apple Inc.", 50)
	f.Required = true

	d.AddTextField("ISIN", sec.ISIN, "e.g. US0378331005 (optional)", 12)

	// Type selection
	allTypes := security.AllTypes()
	typeOptions := make([]string, len(allTypes))
	selectedType := 0
	for i, t := range allTypes {
		typeOptions[i] = t.DisplayName()
		if t == sec.SecurityType {
			selectedType = i
		}
	}
	d.AddSelectField("Type", typeOptions, selectedType)

	// Asset class selection
	allClasses := security.AllAssetClasses()
	acOptions := make([]string, len(allClasses))
	selectedClass := 0
	for i, ac := range allClasses {
		acOptions[i] = ac.DisplayName()
		if ac == sec.AssetClass {
			selectedClass = i
		}
	}
	d.AddSelectField("Asset Class", acOptions, selectedClass)

	// Currency selection
	currencyOptions, selectedCurrency := securityCurrencyOptions(sec.Currency)
	d.AddSelectField("Currency", currencyOptions, selectedCurrency)

	exchange := ""
	if sec.Exchange.Valid {
		exchange = sec.Exchange.String
	}
	d.AddTextField("Exchange", exchange, "e.g. NASDAQ", 20)

	d.SetButtons([]dialog.DialogButton{
		{Label: "Save", Primary: true},
		{Label: "Cancel"},
	})

	return d
}

// handleSecurityDialogKey handles key presses in the security add/edit dialog.
func (a *App) handleSecurityDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.securityDialogAction(a.security.dlg.HandleKey(msg))
}

// securityDialogAction dispatches a DialogAction for the security dialog, from either input path.
func (a *App) securityDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionCancel:
		a.security = securitySurface{}
		return a, nil
	case dialog.DialogActionSubmit:
		return a.submitSecurityDialog()
	}
	return a, nil
}

// submitSecurityDialog processes the security dialog submission.
func (a *App) submitSecurityDialog() (tea.Model, tea.Cmd) {
	fields := a.security.dlg.Fields()
	a.security.dlg.ClearErrors()

	ticker := strings.TrimSpace(fields[0].Value)
	name := strings.TrimSpace(fields[1].Value)
	isin := strings.TrimSpace(fields[2].Value)

	if name == "" {
		a.security.dlg.SetErrorMsg("Name is required.")
		return a, nil
	}
	if isin != "" && !security.IsValidISIN(isin) {
		a.security.dlg.SetErrorMsg("ISIN is not a valid ISO 6166 identifier.")
		return a, nil
	}

	allTypes := security.AllTypes()
	secType := allTypes[fields[3].SelectedIndex]

	allClasses := security.AllAssetClasses()
	assetClass := allClasses[fields[4].SelectedIndex]

	// The options of the field, not the common codes: an edit form also
	// lists the security's own code (securityCurrencyOptions).
	currency := fields[5].Options[fields[5].SelectedIndex]

	exchange := strings.TrimSpace(fields[6].Value)

	if a.security.mode == securityDialogModeAdd {
		return a, a.saveOpenDialog(a.createSecurity(ticker, name, isin, secType, assetClass, currency, exchange))
	}
	return a, a.saveOpenDialog(a.updateSecurity(a.security.editID, ticker, name, isin, secType, assetClass, currency, exchange))
}

// createSecurity creates a new security via the service.
func (a *App) createSecurity(ticker, name, isin string, secType security.Type, assetClass security.AssetClass, currency, exchange string) tea.Cmd {
	svc := a.services
	file, save := a.fileOfOpen(), a.undoable("Create security")
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Security == nil {
			return errMsg{err: fmt.Errorf("security service not available")}
		}

		sec := security.NewSecurity(ticker, name, secType)
		sec.AssetClass = assetClass
		sec.Currency = currency
		sec.SetExchange(exchange)
		sec.SetISIN(isin)

		if err := save(ctx, func(ctx context.Context) error { return svc.Security.Create(ctx, sec) }); err != nil {
			return errMsg{err: err}
		}
		return securityAddedMsg{id: sec.ID, fileOf: file}
	})
}

// updateSecurity updates an existing security via the service.
func (a *App) updateSecurity(id types.ID, ticker, name, isin string, secType security.Type, assetClass security.AssetClass, currency, exchange string) tea.Cmd {
	svc := a.services
	file, save := a.fileOfOpen(), a.undoable("Edit security")
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Security == nil {
			return errMsg{err: fmt.Errorf("security service not available")}
		}

		sec, err := svc.Security.GetByID(ctx, id)
		if err != nil {
			return errMsg{err: err}
		}

		sec.Ticker = ticker
		sec.Name = name
		sec.SecurityType = secType
		sec.AssetClass = assetClass
		sec.Currency = currency
		sec.SetExchange(exchange)
		sec.SetISIN(isin)

		if err := save(ctx, func(ctx context.Context) error { return svc.Security.Update(ctx, sec) }); err != nil {
			return errMsg{err: err}
		}
		return securityUpdatedMsg{fileOf: file}
	})
}

// openEditSecurity opens the Edit Security dialog on sec. The Securities
// view and the allocation report's drill-down both open it.
func (a *App) openEditSecurity(sec *security.Security) {
	d := buildEditSecurityDialog(sec)
	d.SetVisible(true)
	a.security = securitySurface{
		dlg:    d,
		mode:   securityDialogModeEdit,
		editID: sec.ID,
	}
}

// afterSecurityChange notes the change and reloads the securities view, and
// the allocation report when the Reports view is on screen and asked for it
// last: a new class moves a holding to another slice. Every security CRUD
// result ends this way; only the note differs.
func (a *App) afterSecurityChange(note string) tea.Cmd {
	a.statusbar.AddNotification(note, widget.NotificationInfo)
	cmds := []tea.Cmd{a.loadSecurityViewData()}
	if r, ok := a.reports.request(); ok && a.currentView == ViewReports && r.rtype == reportTypeAllocation {
		cmds = append(cmds, a.reports.reload(a.reportsDeps()))
	}
	return tea.Batch(cmds...)
}
