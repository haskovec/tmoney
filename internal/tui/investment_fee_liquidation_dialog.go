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

// feeLiquidationDialogData holds the loaded data for the fee-via-liquidation dialog.
type feeLiquidationDialogData struct {
	securities []*security.Security
}

// feeLiquidationDialogDataMsg is sent when fee-liquidation dialog data has loaded.
type feeLiquidationDialogDataMsg struct {
	data *feeLiquidationDialogData
	fileOf
	loadOf
}

// feeLiquidationDialogSavedMsg is sent when a fee-liquidation transaction is saved.
type feeLiquidationDialogSavedMsg struct {
	savedDate types.Date
	savedID   types.ID
	fileOf
}

// buildFeeLiquidationDialog creates the dialog for a fee-via-liquidation. Field
// order mirrors the Sell dialog minus the per-lot fields (lot allocation is
// FIFO-auto for lot-tracked accounts): Date(0), Security(1), Shares(2),
// Total(3), Price/Share(4), Commission(5), Memo(6). Total leads Price/Share
// because the statement quotes the fee total; Price/Share auto-computes.
func buildFeeLiquidationDialog(securityOptions []string, editTxn *investment.Transaction, securityIDs []types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Fee via Liquidation")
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

	// Shares (index 2)
	sharesVal := ""
	if editTxn != nil && editTxn.Shares.Valid && !editTxn.Shares.Quantity.IsZero() {
		sharesVal = editTxn.Shares.Quantity.String()
	}
	f = d.AddNumericField("Shares", sharesVal, "0.123", 12)
	f.Required = true

	// Total Amount — the fee (index 3)
	totalVal := ""
	if editTxn != nil && !editTxn.TotalAmount.IsZero() {
		amt := editTxn.TotalAmount
		if amt.IsNegative() {
			amt = amt.Neg()
		}
		totalVal = moneyFieldValue(amt)
	}
	d.AddNumericField("Total", totalVal, "5.00", 12)

	// Price Per Share (index 4)
	priceVal := ""
	if editTxn != nil && editTxn.PricePerShare.Valid {
		priceVal = perShareFieldValue(editTxn.PricePerShare.Money)
	}
	d.AddNumericField("Price/Share", priceVal, "40.65", 12)

	// Commission (index 5)
	commVal := ""
	if editTxn != nil && editTxn.Commission.Valid && !editTxn.Commission.Money.IsZero() {
		commVal = moneyFieldValue(editTxn.Commission.Money)
	}
	d.AddNumericField("Commission", commVal, "0.00", 12)

	// Memo (index 6)
	memoVal := ""
	if editTxn != nil && editTxn.Memo.Valid {
		memoVal = editTxn.Memo.String
	}
	d.AddTextField("Memo", memoVal, "Optional memo", 0)

	d.SetVisible(true)
	return d
}

// loadFeeLiquidationDialogData returns a command that loads securities for the dialog.
func (a *App) loadFeeLiquidationDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &feeLiquidationDialogData{}
		if svc.Security != nil {
			// Hidden securities too: the form keeps the hidden security of a
			// row in edit (securityOptionsKeeping).
			securities, err := svc.Security.List(ctx, security.Filter{})
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.securities = securities
		}
		return feeLiquidationDialogDataMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// feeLiquidationSurface is the Fee via Liquidation dialog together with the form state that
// belongs to it. Its zero value is closed; closeFeeLiquidationDialog resets it to that.
type feeLiquidationSurface struct {
	modalSurface
	data        *feeLiquidationDialogData
	securityIDs []types.ID
}

func (s *feeLiquidationSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData installs the loaded securities and builds the form over them. See
// buySurface.applyData for what the seed supplies in each mode.
func (s *feeLiquidationSurface) applyData(data *feeLiquidationDialogData, seed investmentDialogSeed) {
	s.data = data
	secOptions, secIDs := securityOptionsKeeping(data.securities, seed.editTxn)
	s.securityIDs = secIDs
	s.dlg = buildFeeLiquidationDialog(secOptions, seed.editTxn, secIDs)
	if seed.editTxn == nil {
		s.dlg.SeedDateField(seed.stickyDate)
		preselectSecurityCombo(s.dlg, secIDs, seed.preselect)
	}
}

// closeFeeLiquidationDialog clears the fee-liquidation dialog state.
func (a *App) closeFeeLiquidationDialog() {
	a.feeLiquidation = feeLiquidationSurface{}
}

// handleFeeLiquidationDialogKey routes key events to the fee-liquidation dialog.
func (a *App) handleFeeLiquidationDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.feeLiquidation.dlg == nil {
		return a, nil
	}
	return a.feeLiquidationDialogAction(a.feeLiquidation.dlg.HandleKey(msg))
}

// feeLiquidationDialogAction dispatches a DialogAction for the fee liquidation dialog, from either input path.
func (a *App) feeLiquidationDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitFeeLiquidationDialog()
	case dialog.DialogActionCancel:
		a.closeFeeLiquidationDialog()
		return a, nil
	}
	return a, nil
}

// submitFeeLiquidationDialog parses fields, validates, and saves the fee-via-liquidation.
func (a *App) submitFeeLiquidationDialog() (tea.Model, tea.Cmd) {
	if a.feeLiquidation.dlg == nil || a.feeLiquidation.data == nil {
		return a, nil
	}
	fields := a.feeLiquidation.dlg.Fields()
	if len(fields) < 7 {
		return a, nil
	}
	a.feeLiquidation.dlg.ClearErrors()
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
	if len(a.feeLiquidation.securityIDs) == 0 {
		fields[1].Error = "No securities available"
		hasErrors = true
	}
	secIdx := fields[1].SelectedIndex
	var securityID types.ID
	if secIdx >= 0 && secIdx < len(a.feeLiquidation.securityIDs) {
		securityID = a.feeLiquidation.securityIDs[secIdx]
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

	// Total — the fee (index 3)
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
	if pricePerShare == nil && totalAmount == nil {
		fields[4].Error = "Enter price or total"
		fields[3].Error = "Enter price or total"
		hasErrors = true
	}

	// Commission (index 5)
	commission := types.ZeroMoney
	commStr := strings.TrimPrefix(strings.TrimSpace(fields[5].Value), "$")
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

	// Lot allocation is left to the service: on a lot-tracked account it
	// auto-allocates FIFO against the (post-reverse, for edits) open lots, and
	// on a non-lot account it uses the average-cost path. Passing nil here keeps
	// the dialog free of stale pre-reverse lot snapshots.

	// Memo (index 6)
	memo := strings.TrimSpace(fields[6].Value)

	accountID := types.NilID
	if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
		accountID = a.investmentRegister.data.account.ID
	}
	editTxnID := a.investmentEditTxnID

	svc := a.services
	file, save := a.fileOfOpen(), a.undoable(saveDescription("fee liquidation", editTxnID))
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil {
			return errMsg{err: fmt.Errorf("investment service not available")}
		}
		var saved *investment.Transaction
		if err := save(ctx, func(ctx context.Context) (err error) {
			if editTxnID != types.NilID {
				saved, err = svc.InvestmentEdit.UpdateFeeLiquidation(ctx,
					editTxnID, accountID, securityID, date, shares,
					totalAmount, pricePerShare, commission, memo, nil,
				)
			} else {
				saved, err = svc.Investment.FeeLiquidation(ctx,
					accountID, securityID, date, shares,
					totalAmount, pricePerShare, commission, memo, nil,
				)
			}
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("failed to save fee liquidation transaction: %w", err)}
		}
		return feeLiquidationDialogSavedMsg{savedDate: date, savedID: saved.ID, fileOf: file}
	}))
}
