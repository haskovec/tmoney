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

// dividendDialogData holds the loaded data needed for the dividend dialog.
type dividendDialogData struct {
	securities []*security.Security
}

// dividendDialogDataMsg is sent when dividend dialog data has been loaded.
type dividendDialogDataMsg struct {
	data *dividendDialogData
	fileOf
	loadOf
}

// dividendDialogSavedMsg is sent when a dividend transaction has been saved.
// savedDate carries the transaction date so the App can use it as the
// session's sticky-date seed for subsequent dialog opens.
type dividendDialogSavedMsg struct {
	savedDate types.Date
	// savedID is the ID of the saved transaction so the investment register
	// can move the cursor onto its row after reload.
	savedID types.ID
	// note is the status-bar text. The two submit paths each know their own
	// variant; the surface's reinvest flag is already cleared by the time
	// this message arrives, so it cannot be consulted then.
	note string
	fileOf
}

// buildDividendDialog creates a dialog.Dialog for entering a cash dividend transaction.
// dialog.Field order: Date(0), Security(1), Amount(2), Memo(3).
func buildDividendDialog(securityOptions []string, editTxn *investment.Transaction, securityIDs []types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Cash Dividend")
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

	// Amount
	amountVal := ""
	if editTxn != nil && !editTxn.TotalAmount.IsZero() {
		amt := editTxn.TotalAmount
		if amt.IsNegative() {
			amt = amt.Neg()
		}
		amountVal = moneyFieldValue(amt)
	}
	f = d.AddNumericField("Amount", amountVal, "50.00", 12)
	f.Required = true

	// Memo
	memoVal := ""
	if editTxn != nil && editTxn.Memo.Valid {
		memoVal = editTxn.Memo.String
	}
	d.AddTextField("Memo", memoVal, "Optional memo", 0)

	d.SetVisible(true)
	return d
}

// buildReinvestDividendDialog creates a dialog.Dialog for entering a reinvested dividend transaction.
// dialog.Field order: Date(0), Security(1), Shares(2), Total(3), Price/Share(4), Memo(5).
// Total leads Price/Share because the common workflow is to type the total
// (from a brokerage statement) and let Price/Share auto-compute.
func buildReinvestDividendDialog(securityOptions []string, editTxn *investment.Transaction, securityIDs []types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Reinvest Dividend")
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

	// Memo
	memoVal := ""
	if editTxn != nil && editTxn.Memo.Valid {
		memoVal = editTxn.Memo.String
	}
	d.AddTextField("Memo", memoVal, "Optional memo", 0)

	d.SetVisible(true)
	return d
}

// loadDividendDialogData returns a command that loads securities for the dividend dialog.
func (a *App) loadDividendDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &dividendDialogData{}

		if svc.Security != nil {
			// Hidden securities too: the form keeps the hidden security of a
			// row in edit (securityOptionsKeeping).
			securities, err := svc.Security.List(ctx, security.Filter{})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.securities = securities
		}

		return dividendDialogDataMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// dividendSurface is the Dividend and Reinvest Dividend dialog together with the form state that
// belongs to it. Its zero value is closed; closeDividendDialog resets it to that.
type dividendSurface struct {
	modalSurface
	data        *dividendDialogData
	securityIDs []types.ID
	reinvest    bool // true when the dialog is for a reinvested dividend
}

func (s *dividendSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData installs the loaded securities and builds whichever of the two
// forms the open variant asked for. reinvest is set by the opener, before the
// securities arrive, so it is read here rather than passed in.
func (s *dividendSurface) applyData(data *dividendDialogData, seed investmentDialogSeed) {
	s.data = data
	secOptions, secIDs := securityOptionsKeeping(data.securities, seed.editTxn)
	s.securityIDs = secIDs
	if s.reinvest {
		s.dlg = buildReinvestDividendDialog(secOptions, seed.editTxn, secIDs)
	} else {
		s.dlg = buildDividendDialog(secOptions, seed.editTxn, secIDs)
	}
	if seed.editTxn == nil {
		s.dlg.SeedDateField(seed.stickyDate)
		preselectSecurityCombo(s.dlg, secIDs, seed.preselect)
	}
}

// closeDividendDialog clears the dividend dialog state.
func (a *App) closeDividendDialog() {
	a.dividend = dividendSurface{}
}

// handleDividendDialogKey routes key events to the dividend dialog.
func (a *App) handleDividendDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.dividend.dlg == nil {
		return a, nil
	}
	return a.dividendDialogAction(a.dividend.dlg.HandleKey(msg))
}

// dividendDialogAction dispatches a DialogAction for the dividend dialog, from either input path.
func (a *App) dividendDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitActiveDividendDialog()
	case dialog.DialogActionCancel:
		a.closeDividendDialog()
		return a, nil
	}

	return a, nil
}

// submitActiveDividendDialog dispatches Save to the reinvest or cash dividend
// submit path based on which variant of the shared dialog is open. Both the
// keyboard and mouse handlers must route through this so the two input paths
// cannot disagree on the transaction type being saved.
func (a *App) submitActiveDividendDialog() (tea.Model, tea.Cmd) {
	if a.dividend.reinvest {
		return a.submitReinvestDividendDialog()
	}
	return a.submitDividendDialog()
}

// submitDividendDialog parses dialog fields, validates, and saves a cash dividend transaction.
func (a *App) submitDividendDialog() (tea.Model, tea.Cmd) {
	if a.dividend.dlg == nil || a.dividend.data == nil {
		return a, nil
	}

	fields := a.dividend.dlg.Fields()
	if len(fields) < 4 {
		return a, nil
	}

	a.dividend.dlg.ClearErrors()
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
	if len(a.dividend.securityIDs) == 0 {
		fields[1].Error = "No securities available"
		hasErrors = true
	}
	secIdx := fields[1].SelectedIndex
	var securityID types.ID
	if secIdx >= 0 && secIdx < len(a.dividend.securityIDs) {
		securityID = a.dividend.securityIDs[secIdx]
	} else {
		fields[1].Error = "Select a security"
		hasErrors = true
	}

	// Amount (index 2)
	amount, err := parseOptionalMoneyInput(fields[2].Value)
	if err != nil {
		fields[2].Error = "Invalid amount"
		hasErrors = true
	}
	if amount == nil {
		fields[2].Error = "Amount is required"
		hasErrors = true
	}

	if hasErrors {
		return a, nil
	}

	// Memo (index 3)
	memo := strings.TrimSpace(fields[3].Value)

	// Get account ID
	accountID := types.NilID
	if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
		accountID = a.investmentRegister.data.account.ID
	}

	editTxnID := a.investmentEditTxnID

	svc := a.services
	file, save := a.fileOfOpen(), a.undoable(saveDescription("dividend", editTxnID))
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil {
			return errMsg{err: fmt.Errorf("investment service not available")}
		}

		var saved *investment.Transaction
		if err := save(ctx, func(ctx context.Context) (err error) {
			if editTxnID != types.NilID {
				saved, err = svc.InvestmentEdit.UpdateDividend(ctx, editTxnID, accountID, securityID, date, *amount, memo)
			} else {
				saved, err = svc.Investment.Dividend(ctx, accountID, securityID, date, *amount, memo)
			}
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("failed to save dividend transaction: %w", err)}
		}

		return dividendDialogSavedMsg{savedDate: date, savedID: saved.ID, note: "Dividend transaction saved", fileOf: file}
	}))
}

// submitReinvestDividendDialog parses dialog fields, validates, and saves a reinvest dividend transaction.
func (a *App) submitReinvestDividendDialog() (tea.Model, tea.Cmd) {
	if a.dividend.dlg == nil || a.dividend.data == nil {
		return a, nil
	}

	fields := a.dividend.dlg.Fields()
	if len(fields) < 6 {
		return a, nil
	}

	a.dividend.dlg.ClearErrors()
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
	if len(a.dividend.securityIDs) == 0 {
		fields[1].Error = "No securities available"
		hasErrors = true
	}
	secIdx := fields[1].SelectedIndex
	var securityID types.ID
	if secIdx >= 0 && secIdx < len(a.dividend.securityIDs) {
		securityID = a.dividend.securityIDs[secIdx]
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

	if hasErrors {
		return a, nil
	}

	// Memo (index 5)
	memo := strings.TrimSpace(fields[5].Value)

	// Get account ID
	accountID := types.NilID
	if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
		accountID = a.investmentRegister.data.account.ID
	}

	editTxnID := a.investmentEditTxnID

	svc := a.services
	file, save := a.fileOfOpen(), a.undoable(saveDescription("reinvested dividend", editTxnID))
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil {
			return errMsg{err: fmt.Errorf("investment service not available")}
		}

		var saved *investment.Transaction
		if err := save(ctx, func(ctx context.Context) (err error) {
			if editTxnID != types.NilID {
				saved, err = svc.InvestmentEdit.UpdateReinvestDividend(ctx,
					editTxnID,
					accountID,
					securityID,
					date,
					shares,
					totalAmount,
					pricePerShare,
					memo,
				)
			} else {
				saved, err = svc.Investment.ReinvestDividend(ctx,
					accountID,
					securityID,
					date,
					shares,
					totalAmount,
					pricePerShare,
					memo,
				)
			}
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("failed to save reinvest dividend transaction: %w", err)}
		}

		return dividendDialogSavedMsg{savedDate: date, savedID: saved.ID, note: "Reinvest dividend transaction saved", fileOf: file}
	}))
}
