package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// spinOffDialogData holds the loaded data for the spin-off dialog.
type spinOffDialogData struct {
	securities []*security.Security
}

// spinOffDialogDataMsg is sent when spin-off dialog data has been loaded.
type spinOffDialogDataMsg struct {
	data *spinOffDialogData
	fileOf
	loadOf
}

// spinOffDialogSavedMsg is sent when a spin-off has been executed. savedDate
// carries the executed date so the handler can update the session sticky date.
type spinOffDialogSavedMsg struct {
	savedDate types.Date
	fileOf
}

// buildSpinOffDialog creates a dialog.Dialog for executing a corporate spin-off.
// If preSelectedParentID is non-nil, the parent security selector is pre-selected.
func buildSpinOffDialog(securityOptions []string, securityIDs []types.ID, preSelectedParentID *types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Spin-Off")
	d.SetWidth(60)

	// Parent Security selector
	parentIdx := 0
	if preSelectedParentID != nil {
		for i, id := range securityIDs {
			if id == *preSelectedParentID {
				parentIdx = i
				break
			}
		}
	}
	d.AddComboField("Parent Security", securityOptions, parentIdx)

	// Spin-Off Security selector
	d.AddComboField("Spin-Off Security", securityOptions, 0)

	// Date
	f := d.AddDateField("Date", "")
	f.Required = true

	// Resulting Shares — the spun-off share count from the statement. The
	// engine's share ratio is derived as resulting_shares / parent_shares_held.
	f = d.AddTextField("Resulting Shares", "", "227", 12)
	f.Required = true

	// Parent Allocation % (e.g., "80" means parent keeps 80% of cost basis)
	f = d.AddTextField("Parent Allocation %", "", "80", 10)
	f.Required = true

	// Spin-Off Price (initial price per share of spin-off security)
	f = d.AddTextField("Spin-Off Price", "", "25.00", 10)
	f.Required = true

	d.SetButtons([]dialog.DialogButton{
		{Label: "Execute", Primary: true},
		{Label: "Lookup", Action: dialog.DialogActionAlternate},
		{Label: "Cancel"},
	})

	d.SetVisible(true)
	return d
}

// loadSpinOffDialogData returns a command that loads securities for the spin-off dialog.
func (a *App) loadSpinOffDialogData() tea.Cmd {
	svc := a.services
	file := a.fileOfOpen()
	load := a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &spinOffDialogData{}

		if svc.Security != nil {
			excludeHidden := true
			securities, err := svc.Security.List(ctx, security.Filter{ExcludeHidden: &excludeHidden})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.securities = securities
		}

		return spinOffDialogDataMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// spinOffSurface is the Spin-Off dialog together with the form state that
// belongs to it. Its zero value is closed; closeSpinOffDialog resets it to that.
//
// lookups numbers the Lookups of the dialog (see loadOf): only the result of
// the newest one fills the dialog, and never that of a dialog that is closed or
// replaced.
//
// noted is the content of the dialog that the note about an earlier close is
// for (see dropStaleNote).
type spinOffSurface struct {
	modalSurface
	data          *spinOffDialogData
	securityIDs   []types.ID
	preSelectedID *types.ID
	lookups       loadSeq
	noted         spinOffNoted
}

func (s *spinOffSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData installs the loaded securities and builds the form over them,
// seeding the Date field from the session sticky date. The one-shot
// preSelectedID set by the opener is consumed here.
func (s *spinOffSurface) applyData(data *spinOffDialogData, stickyDate types.Date) {
	s.data = data
	secOptions, secIDs := buildSecurityOptions(data.securities)
	s.securityIDs = secIDs
	s.dlg = buildSpinOffDialog(secOptions, secIDs, s.preSelectedID)
	s.dlg.SeedDateField(stickyDate)
	s.preSelectedID = nil
	s.lookups = 0
}

// closeSpinOffDialog clears the spin-off dialog state.
func (a *App) closeSpinOffDialog() {
	a.spinOff = spinOffSurface{}
}

// handleSpinOffDialogKey routes key events to the spin-off dialog.
func (a *App) handleSpinOffDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.spinOff.dlg == nil {
		return a, nil
	}
	return a.spinOffDialogAction(a.spinOff.dlg.HandleKey(msg))
}

// spinOffDialogAction dispatches a DialogAction for the spin off dialog, from either input path.
func (a *App) spinOffDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	a.spinOff.dropStaleNote()
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitSpinOffDialog()
	case dialog.DialogActionAlternate:
		return a.startSpinOffPriceLookup()
	case dialog.DialogActionCancel:
		a.closeSpinOffDialog()
		return a, nil
	}

	return a, nil
}

// spinOffLookupInput is what a Lookup of the spin-off dialog reads from it: the
// spin-off security and the text of the Date field.
type spinOffLookupInput struct {
	securityID types.ID
	date       string
}

// lookupInput reads the dialog's current Lookup input. ok is false when no
// spin-off security is selected.
func (s *spinOffSurface) lookupInput() (in spinOffLookupInput, ok bool) {
	fields := s.dlg.Fields()
	in.date = strings.TrimSpace(fields[2].Value)
	idx := fields[1].SelectedIndex // Spin-Off Security
	if idx < 0 || idx >= len(s.securityIDs) {
		return in, false
	}
	in.securityID = s.securityIDs[idx]
	return in, true
}

// spinOffNoted is the price of a Lookup and the input that it was for.
type spinOffNoted struct {
	input spinOffLookupInput
	price string
}

// dropStaleNote removes the note about an earlier close when the user changed
// the price, the security or the date: the note is then not about the price in
// the field.
func (s *spinOffSurface) dropStaleNote() {
	if s.dlg == nil || s.dlg.Message() == "" {
		return
	}
	input, _ := s.lookupInput()
	if s.noted != (spinOffNoted{input: input, price: s.dlg.Fields()[5].Value}) {
		s.dlg.SetMessage("")
	}
}

// spinOffPriceLookupMsg carries the outcome of the spin-off dialog's Lookup.
// asked is the input that the Lookup was for, and date is the day of the
// close: the last session on or before the asked date.
type spinOffPriceLookupMsg struct {
	asked    spinOffLookupInput
	ticker   string
	price    types.Money
	date     types.Date
	currency string
	err      error
	fileOf
	loadOf
}

// startSpinOffPriceLookup fetches the spin-off (child) security's close on the
// dialog's date and fills the Spin-Off Price field.
func (a *App) startSpinOffPriceLookup() (tea.Model, tea.Cmd) {
	if a.spinOff.dlg == nil || len(a.spinOff.securityIDs) == 0 {
		return a, nil
	}
	a.spinOff.dlg.SetMessage("")
	asked, ok := a.spinOff.lookupInput()
	if !ok {
		a.spinOff.dlg.SetErrorMsg("Select a spin-off security first")
		return a, nil
	}
	a.spinOff.dlg.SetErrorMsg("")
	return a, a.spinOffPriceLookupCmd(a.spinOff.lookups.tag(), asked)
}

// spinOffPriceLookupCmd resolves the child ticker and fetches its as-of close,
// and delivers it tagged with load.
func (a *App) spinOffPriceLookupCmd(load loadOf, asked spinOffLookupInput) tea.Cmd {
	svc := a.services
	file := a.fileOfOpen()
	return asLoad(file, func(ctx context.Context) tea.Msg {
		msg := spinOffPriceLookupMsg{asked: asked, fileOf: file, loadOf: load}
		quote, ticker, err := fetchSpinOffQuote(ctx, svc, asked)
		if err != nil {
			msg.err = err
			return msg
		}
		msg.ticker, msg.price, msg.date, msg.currency = ticker, quote.Price, quote.Date, quote.Currency
		return msg
	})
}

// fetchSpinOffQuote fetches the close for asked, with the ticker it is of.
func fetchSpinOffQuote(ctx context.Context, svc app.Services, asked spinOffLookupInput) (*price.Quote, string, error) {
	date, err := parseDateInput(asked.date)
	if err != nil {
		return nil, "", fmt.Errorf("enter a valid date first (MM/DD/YYYY)")
	}
	if svc.Security == nil || svc.Price == nil {
		return nil, "", fmt.Errorf("price/security service not available")
	}
	sec, err := svc.Security.GetByID(ctx, asked.securityID)
	if err != nil {
		return nil, "", err
	}
	provider, err := svc.Price.ProviderRegistry().Get(defaultRefreshProviderName)
	if err != nil {
		return nil, "", err
	}
	quote, err := provider.FetchQuoteOn(ctx, sec.Ticker, date)
	return quote, sec.Ticker, err
}

// handleSpinOffPriceLookupResult fills the Spin-Off Price field from a completed
// lookup, or surfaces the error on the still-open dialog. The result of an
// older Lookup, or of a closed dialog, is dropped (see spinOffSurface.lookups);
// Update drops it before it comes here.
//
// The Date field keeps its value: it is the date of the corporate action, not
// of the price. So the dialog says of which day the close is when it is not of
// that date.
func (a *App) handleSpinOffPriceLookupResult(msg spinOffPriceLookupMsg) (tea.Model, tea.Cmd) {
	if a.spinOff.dlg == nil || msg.superseded() {
		return a, nil
	}
	if now, _ := a.spinOff.lookupInput(); now != msg.asked {
		a.spinOff.dlg.SetErrorMsg("The security or date changed during the lookup. Use Lookup again.")
		return a, nil
	}
	if msg.err != nil {
		a.spinOff.dlg.SetErrorMsg("Lookup failed: " + msg.err.Error())
		return a, nil
	}
	// Execute while the Lookup ran can have reported the empty price.
	priceField := a.spinOff.dlg.Fields()[5]
	a.spinOff.dlg.SetErrorMsg("")
	priceField.Error = ""
	prefillField(priceField, perShareFieldValue(msg.price))
	if day := msg.date.Time().Format("01/02/2006"); day != msg.asked.date {
		a.spinOff.dlg.SetMessage(fmt.Sprintf("Lookup gave the %s close of %s.", msg.ticker, day))
		a.spinOff.noted = spinOffNoted{input: msg.asked, price: priceField.Value}
	}
	a.statusbar.AddNotification(
		fmt.Sprintf("Fetched %s %s on %s", perShareFieldValue(msg.price), msg.currency, msg.date.String()),
		widget.NotificationInfo,
	)
	return a, nil
}

// submitSpinOffDialog validates and executes the spin-off.
func (a *App) submitSpinOffDialog() (tea.Model, tea.Cmd) {
	if a.spinOff.dlg == nil || a.spinOff.data == nil {
		return a, nil
	}

	fields := a.spinOff.dlg.Fields()
	if len(fields) < 6 {
		return a, nil
	}

	a.spinOff.dlg.ClearErrors()
	hasErrors := false

	// Parent Security (index 0)
	if len(a.spinOff.securityIDs) == 0 {
		fields[0].Error = "No securities available"
		hasErrors = true
	}
	parentIdx := fields[0].SelectedIndex
	var parentSecurityID types.ID
	if parentIdx >= 0 && parentIdx < len(a.spinOff.securityIDs) {
		parentSecurityID = a.spinOff.securityIDs[parentIdx]
	} else {
		fields[0].Error = "Select a parent security"
		hasErrors = true
	}

	// Spin-Off Security (index 1)
	spinOffIdx := fields[1].SelectedIndex
	var spinOffSecurityID types.ID
	if spinOffIdx >= 0 && spinOffIdx < len(a.spinOff.securityIDs) {
		spinOffSecurityID = a.spinOff.securityIDs[spinOffIdx]
	} else {
		fields[1].Error = "Select a spin-off security"
		hasErrors = true
	}

	// Parent and spin-off must differ
	if !hasErrors && parentSecurityID == spinOffSecurityID {
		fields[1].Error = "Spin-off must differ from parent"
		hasErrors = true
	}

	// Date (index 2)
	spinOffDate, err := parseDateInput(fields[2].Value)
	if err != nil {
		fields[2].Error = "Invalid date (MM/DD/YYYY)"
		hasErrors = true
	}

	// Resulting Shares (index 3). The engine's share ratio is derived at
	// execution time from the parent shares held on the spin-off date
	// (ratio = resulting_shares / parent_shares).
	resultingStr := strings.TrimSpace(fields[3].Value)
	var resultingShares float64
	if resultingStr == "" {
		fields[3].Error = "Resulting shares is required"
		hasErrors = true
	} else if resultingShares, err = strconv.ParseFloat(resultingStr, 64); err != nil {
		fields[3].Error = "Invalid number"
		hasErrors = true
	} else if resultingShares <= 0 {
		fields[3].Error = "Must be positive"
		hasErrors = true
	}

	// Parent Allocation % (index 4)
	allocStr := strings.TrimSpace(fields[4].Value)
	if allocStr == "" {
		fields[4].Error = "Parent allocation is required"
		hasErrors = true
	}
	var parentAllocPct float64
	if allocStr != "" {
		parentAllocPct, err = strconv.ParseFloat(allocStr, 64)
		if err != nil {
			fields[4].Error = "Invalid number"
			hasErrors = true
		} else if parentAllocPct <= 0 || parentAllocPct >= 100 {
			fields[4].Error = "Must be between 0 and 100 (exclusive)"
			hasErrors = true
		}
	}

	// Spin-Off Price (index 5)
	priceStr := strings.TrimSpace(fields[5].Value)
	if priceStr == "" {
		fields[5].Error = "Spin-off price is required"
		hasErrors = true
	}
	var spinOffPrice float64
	if priceStr != "" {
		spinOffPrice, err = strconv.ParseFloat(priceStr, 64)
		if err != nil {
			fields[5].Error = "Invalid number"
			hasErrors = true
		} else if spinOffPrice <= 0 {
			fields[5].Error = "Must be positive"
			hasErrors = true
		}
	}

	if hasErrors {
		return a, nil
	}

	priceMoney := types.NewMoneyFromFloat(spinOffPrice)
	// The result of a Lookup that still runs must not change the price that
	// this saves.
	a.spinOff.lookups = 0

	svc := a.services
	file, save := a.fileOfOpen(), a.undoable("Create spin-off")
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil || svc.CorporateAction == nil {
			return errMsg{err: fmt.Errorf("investment services not available")}
		}

		// Derive the engine's share ratio from the parent shares held on the
		// spin-off date: the shares that the spin-off applies to (HIGH-17).
		// Shares bought after the date get no shares of the new security.
		held, terr := svc.Investment.SharesBySecurityAsOf(ctx, parentSecurityID, spinOffDate)
		if terr != nil {
			return errMsg{err: fmt.Errorf("failed to read parent holding: %w", terr)}
		}
		total := types.ZeroQuantity
		for _, h := range held {
			total = total.Add(h.Shares)
		}
		totalF, _ := strconv.ParseFloat(total.String(), 64)
		if totalF <= 0 {
			return errMsg{err: fmt.Errorf("parent security has no shares on %s to spin off from", spinOffDate)}
		}

		params := investment.SpinOffParams{
			ShareRatio:          resultingShares / totalF,
			ParentAllocationPct: parentAllocPct,
		}
		if err := save(ctx, func(ctx context.Context) error {
			_, err := svc.CorporateAction.SpinOff(ctx, parentSecurityID, spinOffSecurityID, spinOffDate, params, priceMoney)
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("failed to execute spin-off: %w", err)}
		}

		return spinOffDialogSavedMsg{savedDate: spinOffDate, fileOf: file}
	}))
}
