package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// accountDialogMode indicates whether the dialog is creating or editing.
type accountDialogMode int

const (
	accountDialogModeNew accountDialogMode = iota
	accountDialogModeEdit
)

// accountDialogData holds the loaded data needed for the account dialog.
type accountDialogData struct {
	mode    accountDialogMode
	account *account.Account // non-nil when editing
}

// accountDialogDataMsg is sent when account dialog data has been loaded.
type accountDialogDataMsg struct {
	data *accountDialogData
	fileOf
	loadOf
}

// accountDialogSavedMsg is sent when an account has been saved.
type accountDialogSavedMsg struct{ fileOf }

// ledgerMoveSavedMsg is sent when a confirmed ledger move has committed. It
// carries the pre-move backup so the status bar can name it. It is tagged with
// the file of the move, as the success of a write is (see fileOf).
type ledgerMoveSavedMsg struct {
	backupPath string
	fileOf
}

// accountDeletedMsg is sent when an account has been deleted.
type accountDeletedMsg struct {
	accountID types.ID
	from      View // the view on display when the delete started
	fileOf
}

// accountClosedMsg is sent when an account has been closed/reopened.
type accountClosedMsg struct{ fileOf }

// Account dialog field indices for new account dialog.
const (
	acctFieldName           = 0
	acctFieldType           = 1
	acctFieldCurrency       = 2
	acctFieldOpeningBalance = 3
	acctFieldOpeningDate    = 4
	acctFieldInstitution    = 5
	acctFieldAccountNumber  = 6
	acctFieldNotes          = 7
	acctFieldCreditLimit    = 8
	acctFieldInterestRate   = 9
	acctFieldTrackLots      = 10 // new-account dialog only
)

// buildAccountTypeOptions returns display names for all account types.
func buildAccountTypeOptions() []string {
	types := account.AllTypes()
	options := make([]string, len(types))
	for i, t := range types {
		options[i] = t.DisplayName()
	}
	return options
}

// accountTypeFromIndex returns the AccountType for a given select index.
func accountTypeFromIndex(index int) account.Type {
	types := account.AllTypes()
	if index < 0 || index >= len(types) {
		return account.TypeChecking
	}
	return types[index]
}

// accountTypeToIndex returns the select index for a given AccountType.
func accountTypeToIndex(at account.Type) int {
	types := account.AllTypes()
	for i, t := range types {
		if t == at {
			return i
		}
	}
	return 0
}

// accountTypeShowsCreditLimit returns true if the account type should show the credit limit field.
func accountTypeShowsCreditLimit(at account.Type) bool {
	return at == account.TypeCreditCard
}

// accountTypeShowsInterestRate returns true if the account type should show the interest rate field.
func accountTypeShowsInterestRate(at account.Type) bool {
	switch at {
	case account.TypeChecking, account.TypeSavings, account.TypeCreditCard,
		account.TypeInvestment, account.TypeHSA, account.TypeHSAInvestment, account.TypeLoan:
		return true
	default:
		return false
	}
}

// updateAccountFieldVisibility updates the Hidden state of credit limit and interest rate
// fields based on the currently selected account type.
func updateAccountFieldVisibility(d *dialog.Dialog) {
	fields := d.Fields()
	if len(fields) <= acctFieldInterestRate {
		return
	}

	accountType := accountTypeFromIndex(fields[acctFieldType].SelectedIndex)

	showCreditLimit := accountTypeShowsCreditLimit(accountType)
	showInterestRate := accountTypeShowsInterestRate(accountType)

	fields[acctFieldCreditLimit].Hidden = !showCreditLimit
	fields[acctFieldInterestRate].Hidden = !showInterestRate

	// Clear values of hidden fields so stale data isn't submitted
	if !showCreditLimit {
		fields[acctFieldCreditLimit].Value = ""
		fields[acctFieldCreditLimit].Error = ""
	}
	if !showInterestRate {
		fields[acctFieldInterestRate].Value = ""
		fields[acctFieldInterestRate].Error = ""
	}

	// Track Lots checkbox exists only on the new-account dialog (index 10);
	// show it only for investment-ledger account types.
	if len(fields) > acctFieldTrackLots {
		fields[acctFieldTrackLots].Hidden = !accountType.IsInvestmentType()
	}
}

// buildNewAccountDialog creates a dialog.Dialog for creating a new account.
func buildNewAccountDialog() *dialog.Dialog {
	d := dialog.NewDialog("New Account")

	// Name
	f := d.AddTextField("Name", "", "Account name", 0)
	f.Required = true

	// Type
	d.AddSelectField("Type", buildAccountTypeOptions(), 0)

	// Currency
	f = d.AddTextField("Currency", "USD", "ISO 4217", 5)
	f.Required = true

	// Opening balance
	f = d.AddTextField("Opening Balance", "0.00", "0.00", 12)
	f.Required = true

	// Opening date
	f = d.AddDateField("Opening Date", "")
	f.Required = true

	// Institution (optional)
	d.AddTextField("Institution", "", "Bank name (optional)", 0)

	// Account number (optional)
	d.AddTextField("Account #", "", "Account number (optional)", 0)

	// Notes (optional)
	d.AddTextField("Notes", "", "Optional notes", 0)

	// Credit limit (shown for credit cards)
	d.AddTextField("Credit Limit", "", "e.g. 5000.00", 12)

	// Interest rate (shown for most account types)
	d.AddTextField("Interest Rate", "", "APR, e.g. 5.25", 8)

	// Track lots (shown for investment/HSA; default on). New-account dialog
	// only — existing accounts enable lot tracking via `investment enable-lots`
	// so the historical lots get backfilled, not via a bare flag flip on edit.
	d.AddCheckboxField("Track Lots", true)

	updateAccountFieldVisibility(d)
	d.SetVisible(true)
	return d
}

// buildEditAccountDialog creates a dialog.Dialog for editing an existing account.
func buildEditAccountDialog(acct *account.Account) *dialog.Dialog {
	d := dialog.NewDialog("Edit Account")

	// Name
	f := d.AddTextField("Name", acct.Name, "Account name", 0)
	f.Required = true

	// Type
	d.AddSelectField("Type", buildAccountTypeOptions(), accountTypeToIndex(acct.Type))

	// Currency
	f = d.AddTextField("Currency", acct.Currency, "ISO 4217", 5)
	f.Required = true

	// Type, opening balance and opening date. These are locked while the
	// account is closed (a message line signals it): accountDialogAction
	// keeps the stored type in the Type field, and submitAccountDialog writes
	// the stored values. The hint is not put in the labels: the widest label
	// sets the label column, and a long one squeezes every input until values
	// wrap.
	if acct.IsClosed() {
		d.SetMessage("Type, opening balance and date are locked while closed.")
	}
	f = d.AddTextField("Opening Balance", moneyFieldValue(acct.OpeningBalance), "0.00", 12)
	f.Required = true

	dateStr := acct.OpeningDate.Time().Format("01/02/2006")
	f = d.AddDateField("Opening Date", dateStr)
	f.Required = true

	// Institution
	institution := ""
	if acct.Institution.Valid {
		institution = acct.Institution.String
	}
	d.AddTextField("Institution", institution, "Bank name (optional)", 0)

	// Account number
	acctNum := ""
	if acct.AccountNumber.Valid {
		acctNum = acct.AccountNumber.String
	}
	d.AddTextField("Account #", acctNum, "Account number (optional)", 0)

	// Notes
	notes := ""
	if acct.Notes.Valid {
		notes = acct.Notes.String
	}
	d.AddTextField("Notes", notes, "Optional notes", 0)

	// Credit limit (shown for credit cards)
	creditLimit := ""
	if acct.CreditLimit.Valid {
		creditLimit = moneyFieldValue(acct.CreditLimit.Money)
	}
	d.AddTextField("Credit Limit", creditLimit, "e.g. 5000.00", 12)

	// Interest rate (shown for most account types)
	interestRate := ""
	if acct.InterestRate.Valid {
		interestRate = moneyFieldValue(acct.InterestRate.Money)
	}
	d.AddTextField("Interest Rate", interestRate, "APR, e.g. 5.25", 8)

	updateAccountFieldVisibility(d)
	d.SetVisible(true)
	return d
}

// loadNewAccountDialogData returns a command that prepares the new account
// dialog. It reads no data, but it is tagged: a New Account asked for on the
// screen of one file does not open on the screen of the next.
func (a *App) loadNewAccountDialogData() tea.Cmd {
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(func() tea.Msg {
		return accountDialogDataMsg{
			data: &accountDialogData{
				mode: accountDialogModeNew,
			},
			fileOf: file,
			loadOf: load,
		}
	})
}

// loadEditAccountDialogData returns a command that loads the selected account for editing.
func (a *App) loadEditAccountDialogData() tea.Cmd {
	accountID := a.sidebar.SelectedAccountID()
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		if svc.Account == nil {
			return errMsg{err: fmt.Errorf("account service not available"), fileOf: file}
		}

		account, err := svc.Account.GetByID(ctx, accountID)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to load account: %w", err), fileOf: file}
		}

		return accountDialogDataMsg{
			data: &accountDialogData{
				mode:    accountDialogModeEdit,
				account: account,
			},
			fileOf: file,
			loadOf: load,
		}
	}))
}

// acctSurface is the Account dialog together with the form state that
// belongs to it. Its zero value is closed; closeAccountDialog resets it to that.
type acctSurface struct {
	modalSurface
	data *accountDialogData
}

func (s *acctSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData builds the edit form when data names an account to edit, and the
// new-account form otherwise.
func (s *acctSurface) applyData(data *accountDialogData) {
	s.data = data
	if data.mode == accountDialogModeEdit && data.account != nil {
		s.dlg = buildEditAccountDialog(data.account)
		return
	}
	s.dlg = buildNewAccountDialog()
}

// closeAccountDialog clears the account dialog state.
func (a *App) closeAccountDialog() {
	a.acct = acctSurface{}
}

// handleAccountDialogKey routes key events to the account dialog.
func (a *App) handleAccountDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.acct.dlg == nil {
		return a, nil
	}
	return a.accountDialogAction(a.acct.dlg.HandleKey(msg))
}

// accountDialogAction dispatches a DialogAction for the account dialog, from either input path.
func (a *App) accountDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionSubmit:
		return a.submitAccountDialog()
	case dialog.DialogActionCancel:
		a.closeAccountDialog()
		return a, nil
	}

	// The type of a closed account is locked: a key on the Type field does
	// not change it, so the fields that the type shows stay as they are.
	if data := a.acct.data; data != nil && data.mode == accountDialogModeEdit &&
		data.account != nil && data.account.IsClosed() {
		a.acct.dlg.Fields()[acctFieldType].SelectedIndex = accountTypeToIndex(data.account.Type)
	}

	// Update field visibility when account type changes
	updateAccountFieldVisibility(a.acct.dlg)

	return a, nil
}

// submitAccountDialog parses dialog fields, validates, and saves the account.
func (a *App) submitAccountDialog() (tea.Model, tea.Cmd) {
	if a.acct.dlg == nil || a.acct.data == nil {
		return a, nil
	}

	fields := a.acct.dlg.Fields()
	if len(fields) < 10 {
		return a, nil
	}

	a.acct.dlg.ClearErrors()
	hasErrors := false

	// Name
	name := strings.TrimSpace(fields[acctFieldName].Value)
	if name == "" {
		fields[acctFieldName].Error = "Account name is required"
		hasErrors = true
	}

	// Type. The type of a closed account is locked
	// (account.LockedWhileClosedError), so its save writes the stored type.
	accountType := accountTypeFromIndex(fields[acctFieldType].SelectedIndex)
	if d := a.acct.data; d.mode == accountDialogModeEdit && d.account != nil && d.account.IsClosed() {
		accountType = d.account.Type
	}

	// Currency
	currency := strings.TrimSpace(fields[acctFieldCurrency].Value)
	if currency == "" {
		fields[acctFieldCurrency].Error = "Currency is required"
		hasErrors = true
	} else {
		currency = strings.ToUpper(currency)
	}

	// Opening balance
	openingBalance, err := parseAmountInput(fields[acctFieldOpeningBalance].Value)
	if err != nil {
		fields[acctFieldOpeningBalance].Error = "Invalid amount"
		hasErrors = true
	}

	// Opening date
	openingDate, err := parseDateInput(fields[acctFieldOpeningDate].Value)
	if err != nil {
		fields[acctFieldOpeningDate].Error = "Invalid date (MM/DD/YYYY)"
		hasErrors = true
	}

	// Optional fields
	institution := strings.TrimSpace(fields[acctFieldInstitution].Value)
	accountNumber := strings.TrimSpace(fields[acctFieldAccountNumber].Value)
	notes := strings.TrimSpace(fields[acctFieldNotes].Value)

	// Parse credit limit if field is visible and provided
	var creditLimit types.NullableMoney
	if !fields[acctFieldCreditLimit].Hidden {
		creditLimitStr := strings.TrimSpace(fields[acctFieldCreditLimit].Value)
		if creditLimitStr != "" {
			cl, err := parseAmountInput(creditLimitStr)
			if err != nil {
				fields[acctFieldCreditLimit].Error = "Invalid amount"
				hasErrors = true
			} else {
				creditLimit = types.NullableMoney{Money: cl, Valid: true}
			}
		}
	}

	// Parse interest rate if field is visible and provided
	var interestRate types.NullableMoney
	if !fields[acctFieldInterestRate].Hidden {
		interestRateStr := strings.TrimSpace(fields[acctFieldInterestRate].Value)
		if interestRateStr != "" {
			ir, err := parseAmountInput(interestRateStr)
			if err != nil {
				fields[acctFieldInterestRate].Error = "Invalid amount"
				hasErrors = true
			} else {
				interestRate = types.NullableMoney{Money: ir, Valid: true}
			}
		}
	}

	if hasErrors {
		return a, nil
	}

	// Track lots (new-account dialog only; default on for investment/HSA).
	trackLots := false
	if len(fields) > acctFieldTrackLots {
		trackLots = fields[acctFieldTrackLots].Checked
	}

	mode := a.acct.data.mode
	existingAccount := a.acct.data.account

	// applyFields writes the parsed dialog values onto acct. It is shared by
	// the plain save and the confirmed ledger move so both write the same
	// thing.
	applyFields := func(acct *account.Account) {
		acct.Name = name
		acct.Type = accountType
		acct.Currency = currency
		if mode == accountDialogModeEdit && existingAccount != nil {
			// Opening balance/date are locked while an account is closed —
			// editing them would silently move a frozen account's balance off
			// zero. Metadata stays editable. Reopen to change these.
			if !existingAccount.IsClosed() {
				acct.OpeningBalance = openingBalance
				acct.OpeningDate = openingDate
			}
		}
		acct.SetInstitution(institution)
		acct.SetAccountNumber(accountNumber)
		acct.SetNotes(notes)
		acct.CreditLimit = creditLimit
		acct.InterestRate = interestRate
		// The edit dialog has no Track Lots control, so a change to a
		// non-investment type must clear it here or validation refuses the
		// save (the CLI does the same in applyAccountEdits).
		if !accountType.IsInvestmentType() {
			acct.TrackLots = false
		}
	}

	// A type change that crosses ledgers is planned first. A refusal lands on
	// the Type field; a move needs the user's confirmation because it cannot
	// be undone (specs/design-hsa-split.md §5.5).
	if mode == accountDialogModeEdit && existingAccount != nil &&
		accountType != existingAccount.Type && a.services.Transfer != nil {
		plan, err := a.services.Transfer.PlanAccountTypeChange(uncancelled(), existingAccount.ID, accountType)
		if err != nil {
			fields[acctFieldType].Error = err.Error()
			return a, nil
		}
		if plan.MovesRows() {
			// Build and check the whole edit before the confirm dialog, on a
			// copy so the sidebar's account is untouched until it commits.
			edited := *existingAccount
			applyFields(&edited)
			if errs := edited.Validate(); errs.HasErrors() {
				a.acct.dlg.SetErrorMsg(errs.Error())
				return a, nil
			}
			if a.services.Account != nil {
				if other, err := a.services.Account.GetByName(uncancelled(), edited.Name); err == nil && other.ID != edited.ID {
					fields[acctFieldName].Error = "An account with this name already exists"
					return a, nil
				}
			}

			// Both belong to the file of this edit. The command reads no App
			// field: a File > Open can switch a.services while it runs. Update
			// clears the undo history (ledgerMoveSavedMsg).
			database, transferSvc, file := a.db, a.services.Transfer, a.fileOfOpen()
			a.confirmSave("Move "+existingAccount.Name+" to the register?",
				ledgerMoveMessage(plan), asWrite(file, func(ctx context.Context) tea.Msg {
					backupPath, err := backupBeforeLedgerMove(database)
					if err != nil {
						return errMsg{err: err}
					}
					// The move and every other field edit commit in one
					// transaction, so a failure here changes nothing.
					if err := transferSvc.ChangeAccountType(ctx, plan, &edited); err != nil {
						return errMsg{err: fmt.Errorf("failed to change the account; nothing was moved: %w", err)}
					}
					return ledgerMoveSavedMsg{backupPath: backupPath, fileOf: file}
				}))
			return a, nil
		}
	}

	svc := a.services
	undoManager := a.undoManager
	file := a.fileOfOpen()
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Account == nil || undoManager == nil {
			return errMsg{err: fmt.Errorf("account service not available")}
		}

		var acct *account.Account
		if mode == accountDialogModeEdit && existingAccount != nil {
			// A copy: the sidebar shows this account, and a save that fails
			// must not change it.
			edited := *existingAccount
			acct = &edited
			applyFields(acct)
		} else {
			acct = account.NewAccount(name, accountType, currency, openingBalance, openingDate)
			acct.TrackLots = accountType.IsInvestmentType() && trackLots
			applyFields(acct)
		}

		if mode == accountDialogModeEdit {
			cmd := undo.NewEditAccountCommand(svc.Account, acct)
			if err := undoManager.Execute(ctx, cmd); err != nil {
				return errMsg{err: fmt.Errorf("failed to update account: %w", err)}
			}
		} else {
			cmd := undo.NewCreateAccountCommand(svc.Account, acct)
			if err := undoManager.Execute(ctx, cmd); err != nil {
				return errMsg{err: fmt.Errorf("failed to create account: %w", err)}
			}
		}

		return accountDialogSavedMsg{fileOf: file}
	}))
}

// ledgerMoveMessage renders a LedgerMovePlan for the confirm dialog.
func ledgerMoveMessage(plan *transfer.LedgerMovePlan) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s -> %s\n", plan.From.DisplayName(), plan.To.DisplayName())
	fmt.Fprintf(&b, "This moves %d row(s) from the investment ledger to the register:\n", plan.Total)
	for _, t := range plan.SortedTypes() {
		fmt.Fprintf(&b, "  %s: %d\n", t, plan.RowsByType[t])
	}
	fmt.Fprintf(&b, "Net worth today: %s before, %s after.\n",
		formatDashboardMoney(plan.NetWorthBefore), formatDashboardMoney(plan.NetWorthAfter))
	if plan.FutureRows > 0 {
		fmt.Fprintf(&b, "%d row(s) are dated after today. The register counts each one from its date.\n", plan.FutureRows)
	}
	b.WriteString("Moved rows keep their transfer links. They get no payee and no category.\n")
	b.WriteString("This cannot be undone. A backup is written first.")
	return b.String()
}

// backupBeforeLedgerMove writes a manual backup through db.WithFileClosed, so
// the same handle, services and undo stack stay valid afterward. A manual
// backup has its own file name and retention never deletes it, so the backup
// written on exit cannot replace it.
func backupBeforeLedgerMove(database *db.DB) (string, error) {
	if database == nil {
		return "", fmt.Errorf("no database is open; nothing was moved")
	}
	var backupPath string
	err := database.WithFileClosed(func(path string) error {
		p, err := createManualBackup(path)
		backupPath = p
		return err
	})
	if errors.Is(err, db.ErrClosedForGood) {
		return "", didNotStart("backup before the move", database.Path(), "Nothing was moved.")
	}
	if err != nil {
		return "", fmt.Errorf("failed to write the backup; nothing was moved: %w", err)
	}
	return backupPath, nil
}

// deleteSelectedAccount deletes the currently selected account.
func (a *App) deleteSelectedAccount() tea.Cmd {
	accountID, from := a.sidebar.SelectedAccountID(), a.currentView
	svc := a.services
	undoManager := a.undoManager
	file := a.fileOfOpen()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Account == nil || undoManager == nil {
			return errMsg{err: fmt.Errorf("account service not available")}
		}

		cmd := undo.NewDeleteAccountCommand(svc.Account, accountID)
		if err := undoManager.Execute(ctx, cmd); err != nil {
			return errMsg{err: fmt.Errorf("failed to delete account: %w", err)}
		}

		return accountDeletedMsg{accountID: accountID, from: from, fileOf: file}
	})
}

// afterAccountDeleted opens the Dashboard, because the account on screen is
// gone. When the user went on while the delete ran, to another account or to
// a view that is not of one account, the screen stays and loads again.
func (a *App) afterAccountDeleted(msg accountDeletedMsg) tea.Cmd {
	e, _ := viewFor(a.currentView)
	onScreen := a.sidebar.SelectedAccountID() == msg.accountID &&
		(a.currentView == msg.from || e.resume.subject == resumeAccount)
	if !onScreen {
		a.forgetAccount(msg.accountID)
		return a.reloadAfterAccountWrite()
	}
	a.switchView(ViewDashboard)
	a.forgetAccount(msg.accountID)
	return tea.Batch(a.loadSidebarData(), a.dashboard.load(a.dashboardDeps()))
}

// forgetAccount empties each view that has the account id, and drops it from
// the selection of the sidebar, so that Esc does not come back to an account
// that is gone.
func (a *App) forgetAccount(id types.ID) {
	for view, shown := range map[View]types.ID{
		ViewRegister:           a.sidebar.SelectedAccountID(), // see its reload
		ViewReconciliation:     a.reconciliation.accountID(),
		ViewInvestmentRegister: a.investmentRegister.accountID,
		ViewPortfolio:          a.portfolio.accountID,
		ViewAmortization:       a.amortization.accountID,
	} {
		if shown != id {
			continue
		}
		if e, ok := viewFor(view); ok {
			e.reset(a)
		}
		if a.previousView == view {
			a.previousView = ViewDashboard
		}
	}
	if a.sidebar.SelectedAccountID() == id {
		a.sidebar.SelectAccount(types.NilID)
	}
}
