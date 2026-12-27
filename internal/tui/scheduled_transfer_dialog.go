package tui

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// Scheduled-transfer dialog field indices. The dialog mirrors the register's
// New Transfer dialog (From / To / Amount / Category / Memo) and appends the
// recurrence fields shared with the regular scheduled dialog. The optional
// Category combo labels the transfer for spending tracking (a monthly
// credit-card payment as Bills:Credit Card, etc.); it flows onto both posted
// legs.
const (
	schedXferFieldFrom       = 0
	schedXferFieldTo         = 1
	schedXferFieldAmount     = 2
	schedXferFieldCategory   = 3
	schedXferFieldMemo       = 4
	schedXferFieldFrequency  = 5
	schedXferFieldFirstDay   = 6
	schedXferFieldSecondDay  = 7
	schedXferFieldInterval   = 8
	schedXferFieldStartDate  = 9
	schedXferFieldDuration   = 10
	schedXferFieldEndDate    = 11
	schedXferFieldOccurrence = 12
	schedXferFieldAutoPost   = 13
	schedXferFieldLeadDays   = 14
	schedXferFieldCount      = 15
)

// buildTransferAccountOptions builds parallel name/ID slices for the transfer
// pickers, over EVERY account.
//
// It used to exclude investment-type accounts, on the premise that scheduled
// transfers were regular↔regular only. That premise expired when posting moved
// to the transfer owner, which writes all four kinds — and the exclusion was
// actively harmful in the meantime: the CLI could create a schedule targeting an
// investment account, and opening it here found neither endpoint in the list, so
// both pickers silently defaulted to the first bank account and saving re-pointed
// the transfer.
func buildTransferAccountOptions(accounts []*account.Account) ([]string, []types.ID) {
	options := make([]string, 0, len(accounts))
	ids := make([]types.ID, 0, len(accounts))
	for _, acct := range accounts {
		options = append(options, accountPickerLabel(acct))
		ids = append(ids, acct.ID)
	}
	return options, ids
}

// addScheduleRecurrenceFields appends the recurrence fields shared by the new
// and edit transfer dialogs, pre-filling from st when non-nil.
func addScheduleRecurrenceFields(d *dialog.Dialog, st *scheduled.Transaction) {
	freqIdx := frequencyToIndex(scheduled.FrequencyMonthly)
	intervalStr := "1"
	startStr := time.Now().Format("01/02/2006")
	durationIdx := durationIndefinite
	endStr := ""
	occStr := ""
	autoPost := false
	leadIdx := leadDaysOnTheDay

	if st != nil {
		freqIdx = frequencyToIndex(st.Frequency)
		intervalStr = strconv.Itoa(st.Interval)
		startStr = st.StartDate.Time().Format("01/02/2006")
		if st.EndDate.Valid {
			durationIdx = durationUntilDate
			endStr = st.EndDate.Date.Time().Format("01/02/2006")
		} else if st.Occurrences.Valid {
			durationIdx = durationOccurrences
			occStr = strconv.FormatInt(st.Occurrences.Int64, 10)
		}
		autoPost = st.AutoPost
		leadIdx = leadDaysToIndex(st.PostLeadDays)
	}

	d.AddSelectField("Frequency", buildFrequencyOptions(), freqIdx)
	addSemiMonthlyDayFields(d, st)
	f := d.AddTextField("Interval", intervalStr, "Every N periods", 5)
	f.Required = true
	f = d.AddDateField("Start Date", startStr)
	f.Required = true
	d.AddRadioField("Duration", []string{"Indefinite", "Until Date", "Occurrences"}, durationIdx)
	d.AddOptionalDateField("End Date", endStr)
	d.AddTextField("Occurrences", occStr, "Number of times", 5)
	d.AddCheckboxField("Auto-post", autoPost)
	d.AddRadioField("Lead time", []string{"On the day", "3 days early", "1 week early"}, leadIdx)
}

// buildNewScheduledTransferDialog creates the New Scheduled Transfer dialog.
// categoryOptions is the "(None)"-led combo list produced by
// buildCategoryOptions; the parallel ID slice is held on the App as
// schedDialogCategoryIDs.
func buildNewScheduledTransferDialog(accountOptions, categoryOptions []string) *dialog.Dialog {
	d := dialog.NewDialog("New Scheduled Transfer")
	d.SetWidth(62)

	d.AddComboField("From", accountOptions, 0)
	toIndex := 0
	if len(accountOptions) > 1 {
		toIndex = 1
	}
	d.AddComboField("To", accountOptions, toIndex)

	f := d.AddTextField("Amount", "", "100.00", 12)
	f.Required = true

	// Category — optional label for the transfer, with inline creation.
	catField := d.AddComboField("Category", categoryOptions, 0)
	catField.AddNewLabel = "[+ Add new category…]"

	d.AddTextField("Memo", "", "Optional memo", 0)

	addScheduleRecurrenceFields(d, nil)

	d.SetVisible(true)
	return d
}

// buildEditScheduledTransferDialog creates the edit-mode transfer dialog,
// pre-filled from an existing transfer schedule. From/To are editable here —
// editing the series may re-orient the transfer.
func buildEditScheduledTransferDialog(st *scheduled.Transaction, accountOptions, categoryOptions []string, accountIDs, categoryIDs []types.ID) *dialog.Dialog {
	d := dialog.NewDialog("Edit Scheduled Transfer")
	d.SetWidth(62)

	// The edit loader puts both endpoints in the list, closed ones included
	// (withScheduleAccounts). That matters: a combo cannot open with no
	// selection (AddComboField turns -1 into 0), so an endpoint missing from
	// the list would open as the first account and Save would re-point the
	// transfer.
	fromIdx := indexOfID(accountIDs, st.AccountID)
	toIdx := -1
	if st.TransferAccountID.Valid {
		toIdx = indexOfID(accountIDs, st.TransferAccountID.ID)
	}
	d.AddComboField("From", accountOptions, fromIdx)
	d.AddComboField("To", accountOptions, toIdx)

	amountStr := ""
	if st.HasAmount() {
		amountStr = st.Amount.Money.Abs().String()
	}
	f := d.AddTextField("Amount", amountStr, "100.00", 12)
	f.Required = true

	// Category — seeded from the schedule's existing category. Index 0 is the
	// "(None)" sentinel, which is also the right answer for a category that no
	// longer exists, so an unknown ID falls back to it here.
	catIdx := 0
	if st.HasCategory() {
		if i := indexOfID(categoryIDs, st.CategoryID.ID); i > 0 {
			catIdx = i
		}
	}
	catField := d.AddComboField("Category", categoryOptions, catIdx)
	catField.AddNewLabel = "[+ Add new category…]"

	memo := ""
	if st.Memo.Valid {
		memo = st.Memo.String
	}
	d.AddTextField("Memo", memo, "Optional memo", 0)

	addScheduleRecurrenceFields(d, st)

	d.SetVisible(true)
	return d
}

// accountNameByID returns the display name of the account with the given ID,
// or an empty string if not found.
func accountNameByID(accounts []*account.Account, id types.ID) string {
	for _, acct := range accounts {
		if acct.ID == id {
			return acct.Name
		}
	}
	return ""
}

// accountCurrencyByID is the currency code of the account with id in
// accounts, or "" (dollars) when it is not there.
func accountCurrencyByID(accounts []*account.Account, id types.ID) string {
	for _, acct := range accounts {
		if acct.ID == id {
			return acct.Currency
		}
	}
	return ""
}

// indexOfID returns the position of id in ids, or -1 if not found.
//
// Reporting -1 rather than 0 is deliberate: a caller that treats a missing ID
// as the first entry presents an option the user did not choose. Callers
// must decide what an unknown ID means. For the category combo it is
// "(None)". The account pickers cannot express it, because a combo cannot
// open with no selection, so the edit loader makes sure that the schedule's
// accounts are in the list (withScheduleAccounts).
func indexOfID(ids []types.ID, id types.ID) int {
	for i, candidate := range ids {
		if candidate == id {
			return i
		}
	}
	return -1
}

// loadNewScheduledTransferDialogData loads accounts for a new scheduled
// transfer and dispatches a scheduledDialogDataMsg flagged as a transfer so
// the data handler builds the transfer-shaped dialog.
func (a *App) loadNewScheduledTransferDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		data := &scheduledDialogData{
			mode:       scheduledDialogModeNew,
			isTransfer: true,
		}
		if svc.Account != nil {
			accounts, err := svc.Account.List(ctx, true)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.accounts = accounts
		}
		if svc.Category != nil {
			categories, err := svc.Category.List(ctx)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.categories = categories
		}
		return scheduledDialogDataMsg{data: data, fileOf: file, loadOf: load}
	}))
}

// submitScheduledTransferDialog parses the transfer dialog, validates, and
// saves the transfer schedule.
func (a *App) submitScheduledTransferDialog() (tea.Model, tea.Cmd) {
	if a.sched.dlg == nil || a.sched.data == nil {
		return a, nil
	}

	fields := a.sched.dlg.Fields()
	if len(fields) < schedXferFieldCount {
		return a, nil
	}

	a.sched.dlg.ClearErrors()
	hasErrors := false

	fromIdx := fields[schedXferFieldFrom].SelectedIndex
	toIdx := fields[schedXferFieldTo].SelectedIndex
	fromID, toID := types.NilID, types.NilID
	if fromIdx >= 0 && fromIdx < len(a.sched.accountIDs) {
		fromID = a.sched.accountIDs[fromIdx]
	} else {
		fields[schedXferFieldFrom].Error = "Please select an account"
		hasErrors = true
	}
	if toIdx >= 0 && toIdx < len(a.sched.accountIDs) {
		toID = a.sched.accountIDs[toIdx]
	} else {
		fields[schedXferFieldTo].Error = "Please select an account"
		hasErrors = true
	}
	if !fromID.IsNil() && fromID == toID {
		a.sched.dlg.SetErrorMsg("From and To must be different accounts")
		hasErrors = true
	}
	// The Edit form shows the schedule's own closed accounts, so that Save
	// keeps the transfer where it is. Each leg may keep its closed account,
	// but a swap must not put a closed account into the other leg.
	wasFrom, wasTo := types.NilID, types.NilID
	if st := a.sched.data.scheduled; a.sched.data.mode == scheduledDialogModeEdit && st != nil {
		wasFrom, wasTo = st.AccountID, st.TransferAccountID.ID
	}
	if movesOntoClosed(a.sched.data.accounts, fromID, wasFrom) {
		fields[schedXferFieldFrom].Error = closedAccountPickError
		hasErrors = true
	}
	if movesOntoClosed(a.sched.data.accounts, toID, wasTo) {
		fields[schedXferFieldTo].Error = closedAccountPickError
		hasErrors = true
	}

	// Amount is required and entered as a positive magnitude; stored as the
	// signed effect on the source (negative).
	amountStr := strings.TrimSpace(fields[schedXferFieldAmount].Value)
	var magnitude types.Money
	if amountStr == "" {
		fields[schedXferFieldAmount].Error = "Amount is required"
		hasErrors = true
	} else if m, err := parseAmountInput(amountStr); err != nil {
		fields[schedXferFieldAmount].Error = "Invalid amount"
		hasErrors = true
	} else {
		magnitude = m.Abs()
	}

	// Category is optional; index 0 is the "(None)" sentinel (NilID).
	categoryID := types.NilID
	catIdx := fields[schedXferFieldCategory].SelectedIndex
	if catIdx > 0 && catIdx < len(a.sched.categoryIDs) {
		categoryID = a.sched.categoryIDs[catIdx]
	}
	// An investment-to-investment pair keeps both legs in investment_transactions,
	// which has no category column, so the transfer owner refuses one. Refusing it
	// here — by CALLING the domain predicate rather than restating the rule — is
	// what stops the dialog creating a schedule that can never post.
	if !categoryID.IsNil() && !fromID.IsNil() && !toID.IsNil() && a.sched.data != nil {
		fromType := accountTypeByID(a.sched.data.accounts, fromID)
		toType := accountTypeByID(a.sched.data.accounts, toID)
		if !transfer.ClassifyKind(fromType, toType).StoresCategory() {
			fields[schedXferFieldCategory].Error = "Not supported between two investment accounts"
			hasErrors = true
		}
	}

	memo := strings.TrimSpace(fields[schedXferFieldMemo].Value)
	frequency := frequencyFromIndex(fields[schedXferFieldFrequency].SelectedIndex)

	interval := 1
	if s := strings.TrimSpace(fields[schedXferFieldInterval].Value); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 {
			fields[schedXferFieldInterval].Error = "Must be a positive number"
			hasErrors = true
		} else {
			interval = n
		}
	}

	// The service refuses an interval and wrong days. Refuse them here first,
	// with the message on the field.
	var days semiMonthlyDays
	if frequency == scheduled.FrequencySemiMonthly {
		if interval > 1 {
			fields[schedXferFieldInterval].Error = semiMonthlyInterval
			hasErrors = true
		}
		var ok bool
		if days, ok = readSemiMonthlyDays(a.sched.data.scheduled, fields[schedXferFieldFirstDay], fields[schedXferFieldSecondDay]); !ok {
			hasErrors = true
		}
	}

	startDate, err := parseDateInput(fields[schedXferFieldStartDate].Value)
	if err != nil {
		fields[schedXferFieldStartDate].Error = "Invalid date (MM/DD/YYYY)"
		hasErrors = true
	}

	var endDate types.NullableDate
	var occurrences types.NullableInt
	switch fields[schedXferFieldDuration].SelectedIndex {
	case durationUntilDate:
		raw := fields[schedXferFieldEndDate].Value
		if dialog.IsBlankDateInput(raw) {
			fields[schedXferFieldEndDate].Error = "End date is required"
			hasErrors = true
		} else if ed, err := parseDateInput(raw); err != nil {
			fields[schedXferFieldEndDate].Error = "Invalid date (MM/DD/YYYY)"
			hasErrors = true
		} else {
			endDate = types.NullableDate{Date: ed, Valid: true}
		}
	case durationOccurrences:
		s := strings.TrimSpace(fields[schedXferFieldOccurrence].Value)
		if s == "" {
			fields[schedXferFieldOccurrence].Error = "Occurrences is required"
			hasErrors = true
		} else if n, err := strconv.ParseInt(s, 10, 64); err != nil || n < 1 {
			fields[schedXferFieldOccurrence].Error = "Must be a positive number"
			hasErrors = true
		} else {
			occurrences = types.NullableInt{Int64: n, Valid: true}
		}
	}

	autoPost := fields[schedXferFieldAutoPost].Checked
	leadDays := leadDaysFromIndex(fields[schedXferFieldLeadDays].SelectedIndex)

	if hasErrors {
		return a, nil
	}

	mode := a.sched.data.mode
	// The save edits a copy, made here on the Update goroutine: the schedule
	// is the row that the Scheduled view shows, and the save runs on a
	// goroutine of its own (HIGH-37, see submitScheduledDialog).
	existing := a.sched.data.scheduled.Clone()
	signedAmount := magnitude.Neg()

	undoManager := a.undoManager
	svc := a.services
	file := a.fileOfOpen()
	return a, a.saveOpenDialog(asWrite(file, func(ctx context.Context) tea.Msg {
		if undoManager == nil {
			return errMsg{err: fmt.Errorf("undo manager not available")}
		}

		if mode == scheduledDialogModeEdit && existing != nil {
			st := existing
			st.Splits = nil
			st.ClearPayee()
			st.AccountID = fromID
			days.applyTo(st, frequency)
			st.Interval = interval
			st.StartDate = startDate
			st.SetTransfer(toID)
			st.SetAmount(signedAmount)
			st.SetMemo(memo)
			if categoryID.IsNil() {
				st.ClearCategory()
			} else {
				st.SetCategory(categoryID)
			}
			st.ClearEndDate()
			st.ClearOccurrences()
			if endDate.Valid {
				st.SetEndDate(endDate.Date)
			} else if occurrences.Valid {
				st.SetOccurrences(occurrences.Int64)
			}
			st.SetAutoPost(autoPost)
			st.SetPostLeadDays(leadDays)

			cmd := undo.NewEditScheduledTransactionCommand(svc.Scheduled, st)
			if err := undoManager.Execute(ctx, cmd); err != nil {
				return errMsg{err: fmt.Errorf("failed to update scheduled transfer: %w", err)}
			}
			return scheduledDialogSavedMsg{fileOf: file}
		}

		st := scheduled.NewTransaction(fromID, frequency, startDate)
		days.applyTo(st, frequency)
		st.Interval = interval
		st.SetTransfer(toID)
		st.SetAmount(signedAmount)
		st.SetMemo(memo)
		if !categoryID.IsNil() {
			st.SetCategory(categoryID)
		}
		if endDate.Valid {
			st.SetEndDate(endDate.Date)
		} else if occurrences.Valid {
			st.SetOccurrences(occurrences.Int64)
		}
		st.SetAutoPost(autoPost)
		st.SetPostLeadDays(leadDays)

		cmd := undo.NewCreateScheduledTransactionCommand(svc.Scheduled, st)
		if err := undoManager.Execute(ctx, cmd); err != nil {
			return errMsg{err: fmt.Errorf("failed to create scheduled transfer: %w", err)}
		}
		return scheduledDialogSavedMsg{fileOf: file}
	}))
}

// openCreateCategorySubDialogFromSchedTransfer hides the scheduled transfer
// dialog and opens the inline create-category sub-dialog seeded from the
// Category combo's typed query. The dialog is kept alive (hidden) so its field
// state survives the divert; applyCreatedCategoryToSchedTransfer re-shows it
// with the new category selected. Transfers are labeled for spending tracking
// and their always-positive amount carries no income/expense signal, so the
// sub-dialog defaults to an Expense type (matching the register Transfer
// dialog).
func (a *App) openCreateCategorySubDialogFromSchedTransfer() (tea.Model, tea.Cmd) {
	if a.sched.dlg == nil {
		return a, nil
	}
	fields := a.sched.dlg.Fields()
	if len(fields) <= schedXferFieldCategory {
		return a, nil
	}
	catField := fields[schedXferFieldCategory]
	query := catField.TakeAddNewQuery()

	parents := a.createCatParentsFor(createCatSourceSchedTransferDialog)
	parent, name := splitCategoryQuery(query)
	a.createCat.open(originFrom(createCatSourceSchedTransferDialog), name, parent, parents, category.TypeExpense)
	a.sched.dlg.SetVisible(false)
	return a, nil
}

// applyCreatedCategoryToSchedTransfer is the per-surface applier called by the
// createCategoryRequestMsg router when the originating surface was the scheduled
// transfer dialog. It reloads the Category combo with newCat pre-selected,
// advances focus to Memo, re-shows the dialog, and clears the sub-dialog.
func (a *App) applyCreatedCategoryToSchedTransfer(newCat *category.Category, cats []*category.Category) {
	if a.sched.dlg == nil {
		a.createCat.close()
		return
	}
	options, ids := buildCategoryOptions(cats)
	a.sched.categoryIDs = ids
	a.sched.categoryOptions = options

	if len(a.sched.dlg.Fields()) > schedXferFieldCategory {
		catField := a.sched.dlg.Fields()[schedXferFieldCategory]
		catField.Options = options
		newIdx := 0
		for i, id := range ids {
			if id == newCat.ID {
				newIdx = i
				break
			}
		}
		catField.SelectIndex(newIdx)
		// Focus advances to Memo so the user can keep typing.
		a.sched.dlg.SetFocusIndex(schedXferFieldMemo)
		a.sched.dlg.SetVisible(true)
	}
	a.createCat.close()
}
