package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// buyDialogData holds the loaded data needed for the buy transaction dialog.
type buyDialogData struct {
	securities []*security.Security
}

// buyDialogDataMsg is sent when buy dialog data has been loaded.
type buyDialogDataMsg struct {
	data *buyDialogData
	fileOf
	loadOf
}

// buyDialogSavedMsg is sent when a buy transaction has been saved.
// savedDate carries the transaction date so the App can use it as the
// session's sticky-date seed for subsequent dialog opens.
type buyDialogSavedMsg struct {
	savedDate types.Date
	// savedID is the ID of the saved transaction so the investment register
	// can move the cursor onto its row after reload.
	savedID types.ID
	fileOf
}

// buildSecurityOptions builds parallel display name and ID slices for the security selector.
// Non-hidden securities are listed as "TICKER - Name", sorted by ticker.
func buildSecurityOptions(securities []*security.Security) ([]string, []types.ID) {
	return securityOptionsKeeping(securities, nil)
}

// securityOptionsKeeping builds the security picker of an investment form as
// buildSecurityOptions does, and also lists the security of editTxn, the row
// in edit, when it is hidden, with "(hidden)" after its name. A user hides a
// security after the last of its shares are sold, but its rows stay in the
// register and can be edited. A picker cannot open with no selection, so
// without the row's security the edit form opened on the first security of
// the list, and Save moved the row to that security (HIGH-42). securities must
// hold the hidden securities too. editTxn is nil for a new row.
func securityOptionsKeeping(securities []*security.Security, editTxn *investment.Transaction) ([]string, []types.ID) {
	keep := types.NilID
	if editTxn != nil && editTxn.SecurityID.Valid {
		keep = editTxn.SecurityID.ID
	}
	type secEntry struct {
		display string
		id      types.ID
	}
	var entries []secEntry

	for _, sec := range securities {
		if sec.Hidden && sec.ID != keep {
			continue
		}
		display := sec.Name
		if sec.Ticker != "" {
			display = fmt.Sprintf("%s - %s", sec.Ticker, sec.Name)
		}
		if sec.Hidden {
			display += " (hidden)"
		}
		entries = append(entries, secEntry{
			display: display,
			id:      sec.ID,
		})
	}

	// Sort by display name (ticker first)
	for i := 0; i < len(entries); i++ {
		for j := i + 1; j < len(entries); j++ {
			if entries[i].display > entries[j].display {
				entries[i], entries[j] = entries[j], entries[i]
			}
		}
	}

	options := make([]string, len(entries))
	ids := make([]types.ID, len(entries))
	for i, e := range entries {
		options[i] = e.display
		ids[i] = e.id
	}

	return options, ids
}

// buildBuyDialog creates a dialog.Dialog for entering a new buy transaction.
// dialog.Field order: Date(0), Security(1), Shares(2), Total(3), Price/Share(4),
// Commission(5), Memo(6) — Date leads for consistency with the regular
// transaction dialog and so batch-entry on the sticky date can tab
// straight through to the next field. Total leads Price/Share because
// the common workflow is to type the total (from a brokerage statement)
// and let Price/Share auto-compute.
func buildBuyDialog(securityOptions []string, editTxn *investment.Transaction, securityIDs []types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Buy Securities")
	d.SetWidth(70)

	// Date (index 0)
	dateVal := ""
	if editTxn != nil {
		dateVal = editTxn.Date.Time().Format("01/02/2006")
	}
	f := d.AddDateField("Date", dateVal)
	f.Required = true

	// Security selector (index 1)
	selectedIdx := 0
	if editTxn != nil && editTxn.SecurityID.Valid {
		for i, id := range securityIDs {
			if id == editTxn.SecurityID.ID {
				selectedIdx = i
				break
			}
		}
	}
	d.AddComboField("Security", securityOptions, selectedIdx)

	// Shares
	sharesVal := ""
	if editTxn != nil && editTxn.Shares.Valid && !editTxn.Shares.Quantity.IsZero() {
		sharesVal = editTxn.Shares.Quantity.String()
	}
	f = d.AddNumericField("Shares", sharesVal, "10", 12)
	f.Required = true

	// Total Amount
	totalVal := ""
	if editTxn != nil && !editTxn.TotalAmount.IsZero() {
		// Total is stored as negative for buys; display as positive
		amt := editTxn.TotalAmount
		if amt.IsNegative() {
			amt = amt.Neg()
		}
		totalVal = moneyFieldValue(amt)
	}
	d.AddNumericField("Total", totalVal, "1850.00", 12)

	// Price Per Share
	priceVal := ""
	if editTxn != nil && editTxn.PricePerShare.Valid {
		priceVal = perShareFieldValue(editTxn.PricePerShare.Money)
	}
	d.AddNumericField("Price/Share", priceVal, "185.00", 12)

	// Commission
	commVal := ""
	if editTxn != nil && editTxn.Commission.Valid && !editTxn.Commission.Money.IsZero() {
		commVal = moneyFieldValue(editTxn.Commission.Money)
	}
	d.AddNumericField("Commission", commVal, "0.00", 12)

	// Memo
	memoVal := ""
	if editTxn != nil && editTxn.Memo.Valid {
		memoVal = editTxn.Memo.String
	}
	d.AddTextField("Memo", memoVal, "Optional memo", 0)

	d.SetVisible(true)
	return d
}

// loadBuyDialogData returns a command that loads securities for the buy dialog.
func (a *App) loadBuyDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &buyDialogData{}

		if svc.Security != nil {
			// Hidden securities too: the form keeps the hidden security of a
			// row in edit (securityOptionsKeeping).
			securities, err := svc.Security.List(ctx, security.Filter{})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.securities = securities
		}

		return buyDialogDataMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// buySurface is the Buy dialog's state: the form, the loaded securities, and
// the security IDs parallel to the Security combo's options.
type buySurface struct {
	modalSurface
	data        *buyDialogData
	securityIDs []types.ID
}

// IsVisible is declared per surface; see modalSurface.
func (s *buySurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData installs the loaded securities and builds the form over them. In
// new mode the Date field takes the session sticky date and the Security combo
// pre-selects the seed's one-shot security; in edit mode the transaction being
// edited supplies both, so neither seed value is read.
func (s *buySurface) applyData(data *buyDialogData, seed investmentDialogSeed) {
	s.data = data
	secOptions, secIDs := securityOptionsKeeping(data.securities, seed.editTxn)
	s.securityIDs = secIDs
	s.dlg = buildBuyDialog(secOptions, seed.editTxn, secIDs)
	if seed.editTxn == nil {
		s.dlg.SeedDateField(seed.stickyDate)
		preselectSecurityCombo(s.dlg, secIDs, seed.preselect)
	}
}

// closeBuyDialog clears the buy dialog state.
func (a *App) closeBuyDialog() {
	a.buy = buySurface{}
}

// handleBuyDialogKey routes key events to the buy dialog.
func (a *App) handleBuyDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.buy.dlg == nil {
		return a, nil
	}
	return a.buyDialogAction(a.buy.dlg.HandleKey(msg))
}

// buyDialogAction dispatches a DialogAction for the buy dialog, from either input path.
func (a *App) buyDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitBuyDialog()
	case dialog.DialogActionCancel:
		a.closeBuyDialog()
		return a, nil
	}

	return a, nil
}

// parseSharesInput parses a shares/quantity string.
func parseSharesInput(input string) (types.Quantity, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return types.ZeroQuantity, fmt.Errorf("shares is required")
	}
	q, err := types.NewQuantity(s)
	if err != nil {
		return types.ZeroQuantity, fmt.Errorf("invalid shares: %w", err)
	}
	if q.IsZero() || q.IsNegative() {
		return types.ZeroQuantity, fmt.Errorf("shares must be positive")
	}
	return q, nil
}

// parseOptionalMoneyInput parses an optional money string. Returns nil if empty.
func parseOptionalMoneyInput(input string) (*types.Money, error) {
	s := strings.TrimSpace(input)
	s = strings.TrimPrefix(s, "$")
	if s == "" {
		return nil, nil
	}
	m, err := types.NewMoney(s)
	if err != nil {
		return nil, fmt.Errorf("invalid amount: %w", err)
	}
	return &m, nil
}

// submitBuyDialog parses dialog fields, validates, and saves the buy transaction.
func (a *App) submitBuyDialog() (tea.Model, tea.Cmd) {
	if a.buy.dlg == nil || a.buy.data == nil {
		return a, nil
	}

	fields := a.buy.dlg.Fields()
	if len(fields) < 7 {
		return a, nil
	}

	a.buy.dlg.ClearErrors()
	hasErrors := false

	// Date (index 0)
	date, err := parseDateInput(fields[0].Value)
	if err != nil {
		fields[0].Error = "Invalid date (MM/DD/YYYY)"
		hasErrors = true
	} else if msg := a.investmentDialogOpeningDateError(date); msg != "" {
		fields[0].Error = msg
		hasErrors = true
	}

	// Security (index 1)
	if len(a.buy.securityIDs) == 0 {
		fields[1].Error = "No securities available"
		hasErrors = true
	}
	secIdx := fields[1].SelectedIndex
	var securityID types.ID
	if secIdx >= 0 && secIdx < len(a.buy.securityIDs) {
		securityID = a.buy.securityIDs[secIdx]
	} else {
		fields[1].Error = "Select a security"
		hasErrors = true
	}

	// Shares (index 2)
	shares, err := parseSharesInput(fields[2].Value)
	if err != nil {
		fields[2].Error = "Shares must be positive"
		hasErrors = true
	}

	// Total (index 3)
	totalAmount, err := parseOptionalMoneyInput(fields[3].Value)
	if err != nil {
		fields[3].Error = "Invalid amount"
		hasErrors = true
	}

	// Price/Share (index 4)
	pricePerShare, err := parseOptionalMoneyInput(fields[4].Value)
	if err != nil {
		fields[4].Error = "Invalid price"
		hasErrors = true
	}

	// Need at least one of price or total
	if pricePerShare == nil && totalAmount == nil {
		fields[3].Error = "Enter price or total"
		fields[4].Error = "Enter price or total"
		hasErrors = true
	}

	// Commission (index 5)
	commission := types.ZeroMoney
	commStr := strings.TrimSpace(fields[5].Value)
	commStr = strings.TrimPrefix(commStr, "$")
	if commStr != "" {
		commission, err = types.NewMoney(commStr)
		if err != nil {
			fields[5].Error = "Invalid commission"
			hasErrors = true
		}
	}

	if hasErrors {
		return a, nil
	}

	// Memo (index 6)
	memo := strings.TrimSpace(fields[6].Value)

	// Get account ID
	accountID := types.NilID
	if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
		accountID = a.investmentRegister.data.account.ID
	}

	editTxnID := a.investmentEditTxnID

	svc := a.services
	file, save := a.fileOfOpen(), a.undoable(saveDescription("buy", editTxnID))
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil {
			return errMsg{err: fmt.Errorf("investment service not available")}
		}

		var saved *investment.Transaction
		if err := save(ctx, func(ctx context.Context) (err error) {
			if editTxnID != types.NilID {
				saved, err = svc.InvestmentEdit.UpdateBuy(ctx,
					editTxnID,
					accountID,
					securityID,
					date,
					shares,
					totalAmount,
					pricePerShare,
					commission,
					memo,
				)
			} else {
				saved, err = svc.Investment.Buy(ctx,
					accountID,
					securityID,
					date,
					shares,
					totalAmount,
					pricePerShare,
					commission,
					memo,
				)
			}
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("failed to save buy transaction: %w", err)}
		}

		return buyDialogSavedMsg{savedDate: date, savedID: saved.ID, fileOf: file}
	}))
}
