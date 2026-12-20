package tui

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

const splitConventionExplainer = "Ratio is N:M — N new shares for every M held. e.g. 2:1 = forward 2-for-1, 1:2 = halves shares."

// stockSplitDialogData holds the loaded data for the stock split dialog.
type stockSplitDialogData struct {
	securities []*security.Security
	// sharesMap is keyed by security ID; the value is the per-account
	// share total used to drive the dialog's live preview.
	sharesMap map[types.ID][]investment.AccountShares
}

// stockSplitDialogDataMsg is sent when stock split dialog data has been loaded.
type stockSplitDialogDataMsg struct {
	data *stockSplitDialogData
	fileOf
}

// stockSplitDialogSavedMsg is sent when a stock split has been executed.
// savedDate carries the executed date so the handler can update the session
// sticky date.
type stockSplitDialogSavedMsg struct {
	savedDate types.Date
	fileOf
}

// buildStockSplitDialog creates a dialog.Dialog for executing a stock split.
// If preSelectedSecurityID is non-nil, the security selector is pre-selected.
func buildStockSplitDialog(securityOptions []string, securityIDs []types.ID, sharesMap map[types.ID][]investment.AccountShares, preSelectedSecurityID *types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Stock Split")
	d.SetWidth(60)

	// Security selector
	selectedIdx := 0
	if preSelectedSecurityID != nil {
		for i, id := range securityIDs {
			if id == *preSelectedSecurityID {
				selectedIdx = i
				break
			}
		}
	}
	d.AddComboField("Security", securityOptions, selectedIdx)

	// Date
	f := d.AddDateField("Date", "")
	f.Required = true

	// Ratio (e.g., "4:1" for a 4-for-1 split, "1:10" for a reverse split)
	f = d.AddTextField("Ratio", "", "4:1", 10)
	f.Required = true

	d.SetButtons([]dialog.DialogButton{
		{Label: "Execute", Primary: true},
		{Label: "Cancel"},
	})

	// No date entered yet at build time; the per-account "affected as of date"
	// projection is filled in by refreshStockSplitDialogMessage once the dialog
	// (and its seeded date) is live.
	d.SetMessage(renderSplitDialogMessage(securityIDs, sharesMap, selectedIdx, "", nil))

	d.SetVisible(true)
	return d
}

// renderSplitDialogMessage produces the dialog body message: a convention
// explainer plus a per-account "before → after" preview when the
// currently-entered ratio parses successfully. affected is what
// SharesBySecurityAsOf gives for the split date: the shares that the split
// multiplies, in the units of today.
func renderSplitDialogMessage(secIDs []types.ID, sharesMap map[types.ID][]investment.AccountShares, secIdx int, ratioStr string, affected []investment.AccountShares) string {
	lines := []string{splitConventionExplainer}

	if secIdx < 0 || secIdx >= len(secIDs) {
		return strings.Join(lines, "\n")
	}
	shares := sharesMap[secIDs[secIdx]]

	params, perr := investment.ParseSplitRatio(strings.TrimSpace(ratioStr))
	validRatio := perr == nil && params != nil && !params.Validate().HasErrors()

	if len(shares) == 0 && (!validRatio || len(affected) == 0) {
		lines = append(lines, "", "No current positions in this security.")
		return strings.Join(lines, "\n")
	}

	if !validRatio {
		lines = append(lines, "", "Current positions:")
		for _, as := range shares {
			lines = append(lines, fmt.Sprintf("  %s: %s shares", as.AccountName, as.Shares.String()))
		}
		return strings.Join(lines, "\n")
	}

	// An account that sold all its shares after the split date holds none now,
	// but the split multiplies the shares it held then, so it holds some again.
	held := make(map[types.ID]types.Quantity, len(affected))
	rows := slices.Clone(shares)
	for _, as := range affected {
		held[as.AccountID] = as.Shares
		if !slices.ContainsFunc(shares, func(cur investment.AccountShares) bool { return cur.AccountID == as.AccountID }) {
			rows = append(rows, investment.AccountShares{AccountID: as.AccountID, AccountName: as.AccountName, Shares: types.ZeroQuantity})
		}
	}
	slices.SortStableFunc(rows, func(a, b investment.AccountShares) int { return strings.Compare(a.AccountName, b.AccountName) })

	ratio := alpacadecimal.NewFromInt(int64(params.Numerator)).
		Div(alpacadecimal.NewFromInt(int64(params.Denominator)))
	one := alpacadecimal.NewFromInt(1)
	lines = append(lines, "", "After split:")
	for _, as := range rows {
		// Only the shares held as of the split date are adjusted; shares acquired
		// afterward keep their post-split quantity. projected = current +
		// held × (ratio − 1). With nothing held as of the date the holding is
		// unchanged.
		projected := as.Shares.Add(held[as.AccountID].Mul(ratio.Sub(one)))
		lines = append(lines, fmt.Sprintf("  %s: %s → %s shares", as.AccountName, as.Shares.String(), projected.String()))
	}
	return strings.Join(lines, "\n")
}

// refreshStockSplitDialogMessage updates the dialog's message body to
// reflect the currently-selected security and typed ratio.
func (a *App) refreshStockSplitDialogMessage() {
	if a.stockSplit.dlg == nil || a.stockSplit.data == nil {
		return
	}
	fields := a.stockSplit.dlg.Fields()
	if len(fields) < 3 {
		return
	}
	secIdx := fields[0].SelectedIndex
	dateStr := fields[1].Value
	ratioStr := fields[2].Value

	// Compute the shares each account actually held as of the entered split
	// date — the only shares the split will adjust — so the projection reflects
	// the date-scoped engine instead of naively scaling every holding.
	var affected []investment.AccountShares
	if a.services.Investment != nil && secIdx >= 0 && secIdx < len(a.stockSplit.securityIDs) {
		if d, err := parseDateInput(dateStr); err == nil {
			if asOf, err := a.services.Investment.SharesBySecurityAsOf(a.stockSplit.securityIDs[secIdx], d); err == nil {
				affected = asOf
			}
		}
	}

	a.stockSplit.dlg.SetMessage(renderSplitDialogMessage(
		a.stockSplit.securityIDs,
		a.stockSplit.data.sharesMap,
		secIdx,
		ratioStr,
		affected,
	))
}

// loadStockSplitDialogData returns a command that loads securities and
// per-account share totals for the stock split dialog.
func (a *App) loadStockSplitDialogData() tea.Cmd {
	svc := a.services
	file := a.fileOfOpen()
	return func() tea.Msg {
		data := &stockSplitDialogData{
			sharesMap: make(map[types.ID][]investment.AccountShares),
		}

		if svc.Security != nil {
			excludeHidden := true
			securities, err := svc.Security.List(security.Filter{ExcludeHidden: &excludeHidden})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.securities = securities
		}

		if svc.Investment != nil {
			for _, sec := range data.securities {
				shares, err := svc.Investment.SharesBySecurity(sec.ID)
				if err != nil {
					return errMsg{err: err, fileOf: file}
				}
				if len(shares) > 0 {
					data.sharesMap[sec.ID] = shares
				}
			}
		}

		return stockSplitDialogDataMsg{data: data, fileOf: file}
	}
}

// stockSplitSurface is the Stock Split dialog together with the form state that
// belongs to it. Its zero value is closed; closeStockSplitDialog resets it to that.
type stockSplitSurface struct {
	modalSurface
	data          *stockSplitDialogData
	securityIDs   []types.ID
	preSelectedID *types.ID
}

func (s *stockSplitSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData installs the loaded securities and builds the form over them,
// seeding the Date field from the session sticky date. The one-shot
// preSelectedID set by the opener is consumed here.
func (s *stockSplitSurface) applyData(data *stockSplitDialogData, stickyDate types.Date) {
	s.data = data
	secOptions, secIDs := buildSecurityOptions(data.securities)
	s.securityIDs = secIDs
	s.dlg = buildStockSplitDialog(secOptions, secIDs, data.sharesMap, s.preSelectedID)
	s.dlg.SeedDateField(stickyDate)
	s.preSelectedID = nil
}

// closeStockSplitDialog clears the stock split dialog state.
func (a *App) closeStockSplitDialog() {
	a.stockSplit = stockSplitSurface{}
}

// handleStockSplitDialogKey routes key events to the stock split dialog.
func (a *App) handleStockSplitDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.stockSplit.dlg == nil {
		return a, nil
	}
	return a.stockSplitDialogAction(a.stockSplit.dlg.HandleKey(msg))
}

// stockSplitDialogAction dispatches a DialogAction for the stock split dialog, from either input path.
func (a *App) stockSplitDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitStockSplitDialog()
	case dialog.DialogActionCancel:
		a.closeStockSplitDialog()
		return a, nil
	}

	a.refreshStockSplitDialogMessage()
	return a, nil
}

// submitStockSplitDialog validates and executes the stock split.
func (a *App) submitStockSplitDialog() (tea.Model, tea.Cmd) {
	if a.stockSplit.dlg == nil || a.stockSplit.data == nil {
		return a, nil
	}

	fields := a.stockSplit.dlg.Fields()
	if len(fields) < 3 {
		return a, nil
	}

	a.stockSplit.dlg.ClearErrors()
	hasErrors := false

	// Security (index 0)
	if len(a.stockSplit.securityIDs) == 0 {
		fields[0].Error = "No securities available"
		hasErrors = true
	}
	secIdx := fields[0].SelectedIndex
	var securityID types.ID
	if secIdx >= 0 && secIdx < len(a.stockSplit.securityIDs) {
		securityID = a.stockSplit.securityIDs[secIdx]
	} else {
		fields[0].Error = "Select a security"
		hasErrors = true
	}

	// Date (index 1)
	splitDate, err := parseDateInput(fields[1].Value)
	if err != nil {
		fields[1].Error = "Invalid date (MM/DD/YYYY)"
		hasErrors = true
	}

	// Ratio (index 2)
	ratioStr := strings.TrimSpace(fields[2].Value)
	if ratioStr == "" {
		fields[2].Error = "Ratio is required (e.g., 4:1)"
		hasErrors = true
	}
	var splitParams *investment.SplitParams
	if ratioStr != "" {
		splitParams, err = investment.ParseSplitRatio(ratioStr)
		if err != nil {
			fields[2].Error = fmt.Sprintf("Invalid ratio: %s", err.Error())
			hasErrors = true
		} else if errs := splitParams.Validate(); errs.HasErrors() {
			fields[2].Error = fmt.Sprintf("Invalid ratio: %s", errs.Error())
			hasErrors = true
		}
	}

	if hasErrors {
		return a, nil
	}

	// Close dialog before async execution
	a.closeStockSplitDialog()

	svc := a.services
	file := a.fileOfOpen()
	return a, asWrite(file, func() tea.Msg {
		if svc.CorporateAction == nil {
			return errMsg{err: fmt.Errorf("corporate action service not available")}
		}

		_, err := svc.CorporateAction.Split(securityID, splitDate, *splitParams)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to execute stock split: %w", err)}
		}

		return stockSplitDialogSavedMsg{savedDate: splitDate, fileOf: file}
	})
}
