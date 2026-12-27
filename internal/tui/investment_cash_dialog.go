package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// cashOperationDialogSavedMsg is sent when a cash operation transaction has been saved.
// savedDate carries the transaction date so the App can use it as the
// session's sticky-date seed for subsequent dialog opens.
type cashOperationDialogSavedMsg struct {
	savedDate types.Date
	// savedID is the ID of the saved transaction so the investment register
	// can move the cursor onto its row after reload.
	savedID types.ID
	// note is the status-bar text. The save builds it: Esc can close the
	// dialog, which holds the operation type that it names, before this
	// message arrives.
	note string
	fileOf
}

// buildCashOperationDialog creates a dialog.Dialog for cash-only investment operations
// (Deposit, Withdrawal, Fee, Interest). These share the same fields: Date, Amount, Memo.
func buildCashOperationDialog(title string, editTxn *investment.Transaction) *dialog.Dialog {
	d := dialog.NewDialog(title)
	d.SetWidth(70)

	// Date
	dateVal := ""
	if editTxn != nil {
		dateVal = editTxn.Date.Time().Format("01/02/2006")
	}
	f := d.AddDateField("Date", dateVal)
	f.Required = true

	// Amount
	amountVal := ""
	if editTxn != nil && !editTxn.TotalAmount.IsZero() {
		amt := editTxn.TotalAmount
		if amt.IsNegative() {
			amt = amt.Neg()
		}
		amountVal = moneyFieldValue(amt)
	}
	f = d.AddNumericField("Amount", amountVal, "500.00", 12)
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

// cashOperationSurface is the cash operation (deposit, withdrawal, fee, interest) dialog together with the form state that
// belongs to it. Its zero value is closed; closeCashOperationDialog resets it to that.
type cashOperationSurface struct {
	modalSurface
	opType investment.TransactionType
}

func (s *cashOperationSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// cashOperationSavedNote is the status-bar note for a saved cash operation.
// Call it with the type that the save copied, not with the one of the surface:
// Esc can close the dialog while the save runs.
func cashOperationSavedNote(t investment.TransactionType) string {
	if t == "" {
		return "Cash operation transaction saved"
	}
	return t.DisplayName() + " transaction saved"
}

// closeCashOperationDialog clears the cash operation dialog state.
func (a *App) closeCashOperationDialog() {
	a.cashOperation = cashOperationSurface{}
}

// handleCashOperationDialogKey routes key events to the cash operation dialog.
func (a *App) handleCashOperationDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.cashOperation.dlg == nil {
		return a, nil
	}
	return a.cashOperationDialogAction(a.cashOperation.dlg.HandleKey(msg))
}

// cashOperationDialogAction dispatches a DialogAction for the cash operation dialog, from either input path.
func (a *App) cashOperationDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitCashOperationDialog()
	case dialog.DialogActionCancel:
		a.closeCashOperationDialog()
		return a, nil
	}

	return a, nil
}

// submitCashOperationDialog parses dialog fields, validates, and saves a cash operation transaction.
func (a *App) submitCashOperationDialog() (tea.Model, tea.Cmd) {
	if a.cashOperation.dlg == nil {
		return a, nil
	}

	fields := a.cashOperation.dlg.Fields()
	if len(fields) < 3 {
		return a, nil
	}

	a.cashOperation.dlg.ClearErrors()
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

	// Amount (index 1)
	amount, err := parseOptionalMoneyInput(fields[1].Value)
	if err != nil {
		fields[1].Error = "Invalid amount"
		hasErrors = true
	}
	if amount == nil {
		fields[1].Error = "Amount is required"
		hasErrors = true
	}

	if hasErrors {
		return a, nil
	}

	// Memo (index 2)
	memo := strings.TrimSpace(fields[2].Value)

	// Get account ID
	accountID := types.NilID
	if a.investmentRegister.data != nil && a.investmentRegister.data.account != nil {
		accountID = a.investmentRegister.data.account.ID
	}

	editTxnID := a.investmentEditTxnID
	txnType := a.cashOperation.opType
	amountVal := *amount

	svc := a.services
	file, save := a.fileOfOpen(), a.undoable(saveDescription(strings.ToLower(txnType.DisplayName()), editTxnID))
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Investment == nil {
			return errMsg{err: fmt.Errorf("investment service not available")}
		}

		var saved *investment.Transaction
		if err := save(ctx, func(ctx context.Context) (err error) {
			if editTxnID != types.NilID {
				switch txnType {
				case investment.TransactionTypeDeposit:
					saved, err = svc.InvestmentEdit.UpdateDeposit(ctx, editTxnID, accountID, date, amountVal, memo)
				case investment.TransactionTypeWithdrawal:
					saved, err = svc.InvestmentEdit.UpdateWithdrawal(ctx, editTxnID, accountID, date, amountVal, memo)
				case investment.TransactionTypeFee:
					saved, err = svc.InvestmentEdit.UpdateFee(ctx, editTxnID, accountID, date, amountVal, memo)
				case investment.TransactionTypeInterest:
					saved, err = svc.InvestmentEdit.UpdateInterest(ctx, editTxnID, accountID, date, amountVal, memo)
				default:
					return fmt.Errorf("unsupported cash operation type: %s", txnType)
				}
			} else {
				switch txnType {
				case investment.TransactionTypeDeposit:
					saved, err = svc.Investment.Deposit(ctx, accountID, date, amountVal, memo)
				case investment.TransactionTypeWithdrawal:
					saved, err = svc.Investment.Withdrawal(ctx, accountID, date, amountVal, memo)
				case investment.TransactionTypeFee:
					saved, err = svc.Investment.Fee(ctx, accountID, date, amountVal, memo)
				case investment.TransactionTypeInterest:
					saved, err = svc.Investment.Interest(ctx, accountID, date, amountVal, memo)
				default:
					return fmt.Errorf("unsupported cash operation type: %s", txnType)
				}
			}
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("failed to save %s transaction: %w", txnType.DisplayName(), err)}
		}

		return cashOperationDialogSavedMsg{savedDate: date, savedID: saved.ID, note: cashOperationSavedNote(txnType), fileOf: file}
	}))
}
