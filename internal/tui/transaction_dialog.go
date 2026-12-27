package tui

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// transactionDialogMode distinguishes a New-Transaction dialog from an
// Edit-Transaction dialog. The two share field layout and key handling but
// differ in title, pre-fill, and the submit command they dispatch.
type transactionDialogMode int

const (
	transactionDialogModeNew transactionDialogMode = iota
	transactionDialogModeEdit
)

// transactionDialogData holds the loaded data needed for the transaction dialog.
type transactionDialogData struct {
	payees     []*payee.Payee
	categories []*category.Category
	accounts   []*account.Account
	payeeMap   map[string]*payee.Payee // lowercase name -> payee

	// Edit-mode-only fields. All zero in new mode.
	mode           transactionDialogMode
	existing       *transaction.Transaction
	existingSplits []*transaction.Split
	// closedAccounts are for a split line that transfers to one (splitOpen).
	closedAccounts []*account.Account
}

// transactionDialogDataMsg is sent when transaction dialog data has been loaded.
type transactionDialogDataMsg struct {
	data *transactionDialogData
	fileOf
	loadOf
}

// transactionDialogSavedMsg is sent when a transaction has been saved.
// savedDate carries the date of the saved transaction so the App can use it
// as the sticky seed for the next dialog open.
type transactionDialogSavedMsg struct {
	savedDate types.Date
	// savedID is the ID of the saved transaction so the register can move the
	// cursor onto its row after reload.
	savedID types.ID
	fileOf
}

// parseDateInput parses a date string in MM/DD/YYYY format.
func parseDateInput(input string) (types.Date, error) {
	t, err := time.Parse("01/02/2006", input)
	if err != nil {
		return types.ZeroDate, fmt.Errorf("invalid date format (expected MM/DD/YYYY): %w", err)
	}
	return types.NewDate(t.Year(), t.Month(), t.Day()), nil
}

// openingDateFieldError returns the inline date-field error to show when d
// precedes acct's opening date, mirroring the service-layer guard so the user
// can fix the date in the dialog rather than after a failed submit. Returns ""
// when the date is acceptable (or acct is nil).
func openingDateFieldError(acct *account.Account, d types.Date) string {
	if acct == nil {
		return ""
	}
	if err := acct.ValidateTransactionDate(d); err != nil {
		return fmt.Sprintf("Before %s opened (%s)", acct.Name, acct.OpeningDate.Time().Format("01/02/2006"))
	}
	return ""
}

// investmentDialogOpeningDateError applies openingDateFieldError to the account
// backing the active investment register (the account every investment entry
// dialog operates on).
func (a *App) investmentDialogOpeningDateError(d types.Date) string {
	if a.investmentRegister.data == nil || a.investmentRegister.data.account == nil {
		return ""
	}
	return openingDateFieldError(a.investmentRegister.data.account, d)
}

// parseAmountInput parses a money string with an optional "$" and at most one
// sign, before or after the "$": -50.00, -$50.00, $-50.00, +50.00, +$50.00.
// A second sign ("--50", "-$-50", "+-5") is an error, not a negative amount.
func parseAmountInput(input string) (types.Money, error) {
	s := strings.TrimSpace(input)
	if s == "" {
		return types.ZeroMoney, fmt.Errorf("amount is required")
	}

	negative, signed := false, false
	takeSign := func() {
		if signed || s == "" {
			return
		}
		switch s[0] {
		case '-':
			negative, signed, s = true, true, s[1:]
		case '+':
			signed, s = true, s[1:]
		}
	}
	takeSign()
	s = strings.TrimPrefix(s, "$")
	takeSign()
	if s != "" && (s[0] == '-' || s[0] == '+') {
		return types.ZeroMoney, fmt.Errorf("invalid amount %q: more than one sign", input)
	}

	if negative {
		s = "-" + s
	}
	return types.NewMoney(s)
}

// splitCategoryQuery splits a typed category query on the first ':' into a
// (parent, name) pair, trimming whitespace on each side. A query without a
// ':' is treated as a plain child name with no parent. A leading ':' is
// treated as malformed and reduces to (parent="", name=<rest>) so the user
// gets the same UX as having typed only the child name.
func splitCategoryQuery(q string) (parent, name string) {
	q = strings.TrimSpace(q)
	before, after, ok := strings.Cut(q, ":")
	if !ok {
		return "", q
	}
	parent = strings.TrimSpace(before)
	name = strings.TrimSpace(after)
	return parent, name
}

// partitionClosed gives the open and the closed accounts of accounts, each in
// the same order.
func partitionClosed(accounts []*account.Account) (open, closed []*account.Account) {
	for _, a := range accounts {
		if a.IsClosed() {
			closed = append(closed, a)
		} else {
			open = append(open, a)
		}
	}
	return open, closed
}

// buildSplitTransferAccountOptions builds parallel display name and ID
// slices for the split-row transfer-target picker. Closed accounts are
// skipped; the caller is expected to pass the parent transaction's
// account ID to SplitDialog.SetTransferTargets so self-transfers are
// filtered out at that stage.
func buildSplitTransferAccountOptions(accounts []*account.Account) ([]string, []types.ID) {
	options := make([]string, 0, len(accounts))
	ids := make([]types.ID, 0, len(accounts))
	for _, a := range accounts {
		if a == nil || !a.Active {
			continue
		}
		options = append(options, a.Name)
		ids = append(ids, a.ID)
	}
	return options, ids
}

// buildCategoryOptions builds parallel display name and ID slices for the category selector.
// First entry is "(None)" with a nil ID. Subcategories are formatted as "Parent > Child".
// System categories are excluded. Results are sorted alphabetically.
func buildCategoryOptions(categories []*category.Category) ([]string, []types.ID) {
	return buildCategoryOptionsFor(categories, false)
}

// buildCategoryOptionsForAccount is buildCategoryOptions with the Value
// Adjustment system category surfaced when acct is of type asset
// specifically (Type == TypeAsset, not the broader IsAssetType). A nil
// account behaves like buildCategoryOptions (all system categories
// hidden).
func buildCategoryOptionsForAccount(categories []*category.Category, acct *account.Account) ([]string, []types.ID) {
	return buildCategoryOptionsFor(categories, acct != nil && acct.Type == account.TypeAsset)
}

// buildCategoryOptionsFor is buildCategoryOptions with an escape hatch:
// when includeValueAdjustment is true the system Value Adjustment
// category is surfaced (for asset-account pickers). Every other system
// category — Transfer in particular — stays hidden regardless, because
// the exception is scoped to that one name.
func buildCategoryOptionsFor(categories []*category.Category, includeValueAdjustment bool) ([]string, []types.ID) {
	options := []string{"(None)"}
	ids := []types.ID{types.NilID}

	// Build parent name map
	parentNames := make(map[types.ID]string)
	for _, c := range categories {
		if c.IsTopLevel() && !c.IsSystem {
			parentNames[c.ID] = c.Name
		}
	}

	type catEntry struct {
		name string
		id   types.ID
	}
	var entries []catEntry

	for _, c := range categories {
		// System categories are hidden, with one exception: the Value
		// Adjustment category is surfaced for asset-account pickers.
		valueAdjustmentException := includeValueAdjustment && c.Name == category.ValueAdjustmentCategoryName
		if c.IsSystem && !valueAdjustmentException {
			continue
		}
		var displayName string
		if c.IsSubcategory() {
			if parentName, ok := parentNames[c.ParentID.ID]; ok {
				displayName = parentName + " > " + c.Name
			} else {
				displayName = c.Name
			}
		} else {
			displayName = c.Name
		}
		entries = append(entries, catEntry{name: displayName, id: c.ID})
	}

	sort.Slice(entries, func(i, j int) bool {
		return entries[i].name < entries[j].name
	})

	for _, e := range entries {
		options = append(options, e.name)
		ids = append(ids, e.id)
	}

	return options, ids
}

// buildTransactionDialog creates a dialog.Dialog for entering or editing a transaction.
//
// In new mode (data.mode == transactionDialogModeNew, the zero value), the
// dialog is titled "New Transaction" and the Date field is seeded from
// seedDate (or today when seedDate is zero); other fields start empty.
//
// In edit mode (data.mode == transactionDialogModeEdit, data.existing
// non-nil), the dialog is titled "Edit Transaction" and every field is
// pre-filled from data.existing — Date, Payee (resolved via data.payees),
// Category (resolved via the parallel categoryIDs slice), Amount, Memo, and
// Status. seedDate is ignored in edit mode.
func buildTransactionDialog(data *transactionDialogData, categoryOptions []string, categoryIDs []types.ID, seedDate types.Date) *dialog.Dialog {
	editing := data != nil && data.mode == transactionDialogModeEdit && data.existing != nil

	title := "New Transaction"
	if editing {
		title = "Edit Transaction"
	}
	d := dialog.NewDialog(title)

	// Date — pre-filled from existing in edit mode, otherwise from sticky
	// seed or today.
	var dateStr string
	switch {
	case editing:
		dateStr = data.existing.Date.Time().Format("01/02/2006")
	case seedDate.IsZero():
		dateStr = time.Now().Format("01/02/2006")
	default:
		dateStr = seedDate.Time().Format("01/02/2006")
	}
	f := d.AddDateField("Date", dateStr)
	f.Required = true

	// Payee — pre-filled by looking up existing.PayeeID in data.payees.
	payeeValue := ""
	if editing && data.existing.PayeeID.Valid {
		for _, p := range data.payees {
			if p.ID == data.existing.PayeeID.ID {
				payeeValue = p.Name
				break
			}
		}
	}
	d.AddTextField("Payee", payeeValue, "Payee name", 0)

	// Category — resolve SelectedIndex from existing.CategoryID against
	// the parallel categoryIDs slice.
	catIdx := 0
	if editing && data.existing.CategoryID.Valid {
		for i, id := range categoryIDs {
			if id == data.existing.CategoryID.ID {
				catIdx = i
				break
			}
		}
	}
	catField := d.AddComboField("Category", categoryOptions, catIdx)
	catField.AddNewLabel = "[+ Add new category…]"

	// Amount
	amountValue := ""
	if editing {
		amountValue = data.existing.Amount.String()
	}
	f = d.AddTextField("Amount", amountValue, "-50.00", 12)
	f.Required = true
	f.SignedAmount = true

	// Memo
	memoValue := ""
	if editing && data.existing.Memo.Valid {
		memoValue = data.existing.Memo.String
	}
	d.AddTextField("Memo", memoValue, "Optional memo", 0)

	// Status — radio: 0 = Uncleared, 1 = Cleared.
	statusIdx := 0
	if editing && data.existing.Status == transaction.StatusCleared {
		statusIdx = 1
	}
	d.AddRadioField("Status", []string{"Uncleared", "Cleared"}, statusIdx)

	// Split transaction checkbox — pre-checked when editing a transaction
	// that already carries splits.
	splitChecked := editing && len(data.existingSplits) > 0
	d.AddCheckboxField("Split transaction", splitChecked)

	d.SetVisible(true)
	return d
}

// loadTransactionDialogData returns a command that loads payees and categories for the dialog.
func (a *App) loadTransactionDialogData() tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(func() tea.Msg {
		data := &transactionDialogData{
			payeeMap: make(map[string]*payee.Payee),
		}

		if svc.Payee != nil {
			payees, err := svc.Payee.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.payees = payees
			for _, p := range payees {
				data.payeeMap[strings.ToLower(p.Name)] = p
			}
		}

		if svc.Category != nil {
			categories, err := svc.Category.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.categories = categories
		}

		if svc.Account != nil {
			accounts, err := svc.Account.List(context.TODO(), true)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.accounts = accounts
		}

		return transactionDialogDataMsg{data: data, fileOf: file, loadOf: load}
	})
}

// loadEditTransactionDialogData returns a command that loads payees,
// categories, and the existing transaction identified by txnID, then emits a
// transactionDialogDataMsg with mode = transactionDialogModeEdit so the
// transaction dialog opens pre-filled for editing.
func (a *App) loadEditTransactionDialogData(txnID types.ID) tea.Cmd {
	svc := a.services
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(func() tea.Msg {
		data := &transactionDialogData{
			payeeMap: make(map[string]*payee.Payee),
			mode:     transactionDialogModeEdit,
		}

		if svc.Payee != nil {
			payees, err := svc.Payee.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.payees = payees
			for _, p := range payees {
				data.payeeMap[strings.ToLower(p.Name)] = p
			}
		}

		if svc.Category != nil {
			categories, err := svc.Category.List(context.TODO())
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.categories = categories
		}

		if svc.Account != nil {
			accounts, err := svc.Account.List(context.TODO(), false)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.accounts, data.closedAccounts = partitionClosed(accounts)
		}

		if svc.Transaction != nil {
			txn, err := svc.Transaction.GetByID(context.TODO(), txnID)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.existing = txn

			splits, err := svc.Transaction.GetSplits(context.TODO(), txnID)
			if err != nil {
				return errMsg{err: err, fileOf: file}
			}
			data.existingSplits = splits
		}

		return transactionDialogDataMsg{data: data, fileOf: file, loadOf: load}
	})
}

// txnSurface is the Transaction dialog together with the form state that
// belongs to it. Its zero value is closed; closeTransactionDialog resets it to that.
type txnSurface struct {
	modalSurface
	data        *transactionDialogData
	categoryIDs []types.ID

	// sign is the category sign rule's state (specs/transactions.md).
	sign categorySignState
	// checkedPayee is the lower-cased Payee text that payee auto-fill last
	// checked. Auto-fill runs only when the text changes, so moving focus
	// back to Payee does not replace a category the user picked.
	checkedPayee string
}

func (s *txnSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// applyData builds the form over the loaded payees and categories. selected is
// the sidebar's account, which decides whether the Value Adjustment category is
// offered; stickyDate seeds the Date field.
func (s *txnSurface) applyData(data *transactionDialogData, selected *account.Account, stickyDate types.Date) {
	s.data = data
	categoryOptions, categoryIDs := buildCategoryOptionsForAccount(data.categories, selected)
	s.categoryIDs = categoryIDs
	s.dlg = buildTransactionDialog(data, categoryOptions, categoryIDs, stickyDate)

	// What the dialog opened with is not a change for the sign rule. The
	// category comes from the built combo, not from data.existing, because a
	// category the picker hides opens as "(None)".
	fields := s.dlg.Fields()
	s.sign.open(fields[3].Value, categoryIDAt(s.categoryIDs, fields[2].SelectedIndex))
	// An Edit that opens with a category has a choice for auto-fill to keep,
	// so its loaded payee counts as checked. One that opens on "(None)" (an
	// uncategorized import) lets the payee default fill on the first visit.
	s.checkedPayee = ""
	if fields[2].SelectedIndex > 0 {
		s.checkedPayee = strings.ToLower(strings.TrimSpace(fields[1].Value))
	}
}

// syncCategorySign runs the category sign rule on the Amount when the
// selected category has changed since the last call. With apply false it
// only records the category (see categorySignState.sync).
func (s *txnSurface) syncCategorySign(apply bool) {
	if s.dlg == nil {
		return
	}
	fields := s.dlg.Fields()
	if len(fields) < 4 {
		return
	}
	var cats []*category.Category
	if s.data != nil {
		cats = s.data.categories
	}
	s.sign.sync(fields[3], categoryIDAt(s.categoryIDs, fields[2].SelectedIndex), cats, apply)
}

// closeTransactionDialog clears the transaction dialog state.
func (a *App) closeTransactionDialog() {
	a.txn = txnSurface{}
}

// checkPayeeAutoFill checks if the current payee field matches a known payee
// and auto-fills the category dropdown if that payee has a default category.
func (a *App) checkPayeeAutoFill() {
	if a.txn.dlg == nil || a.txn.data == nil {
		return
	}

	// Get the payee field (index 1)
	fields := a.txn.dlg.Fields()
	if len(fields) < 2 {
		return
	}
	payeeField := fields[1]
	payeeName := strings.ToLower(strings.TrimSpace(payeeField.Value))
	if payeeName == a.txn.checkedPayee {
		// Only a change of the Payee text auto-fills. Without this, focus
		// moving back to Payee (Shift+Tab, a click, Tab from Date in Edit)
		// put the payee default over the category the user had chosen.
		return
	}
	a.txn.checkedPayee = payeeName
	if payeeName == "" {
		return
	}

	py, ok := a.txn.data.payeeMap[payeeName]
	if !ok || !py.HasDefaultCategory() {
		return
	}

	// Find the category index
	defaultCatID := py.DefaultCategoryID.ID
	for i, catID := range a.txn.categoryIDs {
		if catID == defaultCatID {
			// Category field is at index 2. SelectIndex also moves the
			// combo highlight, so the dropdown opens on the auto-filled row.
			if len(fields) > 2 {
				fields[2].SelectIndex(i)
			}
			return
		}
	}
}

// handleTransactionDialogKey routes key events to the transaction dialog.
func (a *App) handleTransactionDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.txn.dlg == nil {
		return a, nil
	}
	return a.transactionDialogAction(a.txn.dlg.HandleKey(msg))
}

// transactionDialogAction dispatches a DialogAction for the transaction dialog, from either input path.
func (a *App) transactionDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	// Every key and click has already changed the dialog. A category pick
	// applies the sign rule now, so the user sees the Amount change; a click
	// on Save that also committed a category only records it.
	a.txn.syncCategorySign(action != dialog.DialogActionSubmit)

	switch action {
	case dialog.DialogActionSubmit:
		return a.submitTransactionDialog()
	case dialog.DialogActionCancel:
		a.closeTransactionDialog()
		return a, nil
	case dialog.DialogActionAddNew:
		return a.openCreateCategorySubDialog()
	}

	// Check for payee auto-fill after text input
	if a.txn.dlg.FocusIndex() == 1 {
		a.checkPayeeAutoFill()
		a.txn.syncCategorySign(true)
	}

	return a, nil
}

// openCreateCategorySubDialog hides the transaction dialog and opens the
// inline create-category sub-dialog seeded with the typed query from the
// Category combo. The transaction dialog's field state is preserved by
// keeping the dialog instance alive (just hidden) for the duration of the
// divert; restoration on cancel and post-create wiring happens through the
// createCatDialog handlers.
func (a *App) openCreateCategorySubDialog() (tea.Model, tea.Cmd) {
	if a.txn.dlg == nil {
		return a, nil
	}
	fields := a.txn.dlg.Fields()
	if len(fields) < 3 {
		return a, nil
	}
	catField := fields[2]
	query := catField.TakeAddNewQuery()

	parents := a.createCatParentsFor(createCatSourceTxnDialog)
	parent, name := splitCategoryQuery(query)
	defaultType := category.TypeExpense
	if len(fields) > 3 {
		defaultType = inferCategoryTypeFromAmount(fields[3].Value)
	}
	a.createCat.open(originFrom(createCatSourceTxnDialog), name, parent, parents, defaultType)
	a.txn.dlg.SetVisible(false)
	return a, nil
}

// topLevelParentNames returns the names of non-system top-level categories.
// Used to populate the Parent combo in the create-category sub-dialog.
// Returns an empty slice for an empty or nil input.
func topLevelParentNames(categories []*category.Category) []string {
	var names []string
	for _, c := range categories {
		if c.IsSystem || !c.IsTopLevel() {
			continue
		}
		names = append(names, c.Name)
	}
	sort.Strings(names)
	return names
}

// applyCreatedCategoryToTxn is the per-surface applier called by the
// createCategoryRequestMsg router when the originating surface was the New /
// Edit Transaction dialog. It reloads the dialog's category list with newCat
// pre-selected on the Category combo, advances focus to Amount, re-shows the
// transaction dialog, and clears the create-category sub-dialog. The actual
// persistence happens in persistCategory; the router has already called it
// and passes the freshly-created category in.
func (a *App) applyCreatedCategoryToTxn(newCat *category.Category, cats []*category.Category) {
	if a.txn.data != nil {
		a.txn.data.categories = cats
	}
	options, ids := buildCategoryOptionsForAccount(cats, a.sidebar.SelectedAccount())
	a.txn.categoryIDs = ids

	if a.txn.dlg != nil && len(a.txn.dlg.Fields()) >= 3 {
		catField := a.txn.dlg.Fields()[2]
		catField.Options = options
		newIdx := 0
		for i, id := range ids {
			if id == newCat.ID {
				newIdx = i
				break
			}
		}
		catField.SelectIndex(newIdx)
		a.txn.syncCategorySign(true)
		// Focus advances to Amount (field index 3).
		a.txn.dlg.SetFocusIndex(3)
		a.txn.dlg.SetVisible(true)
	}
	a.createCat.close()
}

// submitTransactionDialog parses dialog fields, validates, and saves the transaction.
func (a *App) submitTransactionDialog() (tea.Model, tea.Cmd) {
	if a.txn.dlg == nil || a.txn.data == nil {
		return a, nil
	}

	fields := a.txn.dlg.Fields()
	if len(fields) < 7 {
		return a, nil
	}

	a.txn.dlg.ClearErrors()
	hasErrors := false

	// Parse date
	date, err := parseDateInput(fields[0].Value)
	if err != nil {
		fields[0].Error = "Invalid date (MM/DD/YYYY)"
		hasErrors = true
	} else if acct := a.sidebar.SelectedAccount(); acct != nil {
		if msg := openingDateFieldError(acct, date); msg != "" {
			fields[0].Error = msg
			hasErrors = true
		}
	}

	// Payee name
	payeeName := strings.TrimSpace(fields[1].Value)

	// Category
	catIdx := fields[2].SelectedIndex
	var categoryID types.ID
	if catIdx > 0 && catIdx < len(a.txn.categoryIDs) {
		categoryID = a.txn.categoryIDs[catIdx]
	}

	// Parse amount
	amount, err := parseAmountInput(fields[3].Value)
	if err != nil {
		fields[3].Error = "Invalid amount"
		hasErrors = true
	}

	if hasErrors {
		return a, nil
	}

	// Memo
	memo := strings.TrimSpace(fields[4].Value)

	// Status
	status := transaction.StatusUncleared
	if fields[5].SelectedIndex == 1 {
		status = transaction.StatusCleared
	}

	// Split transaction checkbox
	isSplit := fields[6].Checked

	// Get account ID from sidebar
	accountID := a.sidebar.SelectedAccountID()

	editing := a.txn.data.mode == transactionDialogModeEdit && a.txn.data.existing != nil
	var existing *transaction.Transaction
	hadSplits := false
	if editing {
		existing = a.txn.data.existing
		hadSplits = len(a.txn.data.existingSplits) > 0
	}

	if isSplit {
		// Save pending split transaction data and open split editor
		pending := &pendingSplitTransaction{
			accountID: accountID,
			date:      date,
			payeeName: payeeName,
			amount:    amount,
			memo:      memo,
			status:    status,
		}
		if editing {
			pending.existing = existing
		}
		// Build category options for the split dialog (reuse loaded data). The
		// lines follow the dialog's own rule: Value Adjustment is offered on an
		// asset account, so a line on it opens on it and not on "(None)".
		categoryOptions, categoryIDs := buildCategoryOptionsForAccount(a.txn.data.categories, a.sidebar.SelectedAccount())
		accountOptions, accountIDs := buildSplitTransferAccountOptions(a.txn.data.accounts)
		open := splitOpen{
			amount:          amount,
			categoryOptions: categoryOptions,
			categoryIDs:     categoryIDs,
			accountOptions:  accountOptions,
			accountIDs:      accountIDs,
			closedAccounts:  a.txn.data.closedAccounts,
			accountID:       accountID,
			currency:        accountCurrencyByID(a.txn.data.accounts, accountID),
			categories:      a.txn.data.categories,
		}
		// Seed the editor with the existing splits when editing a transaction
		// that already had them.
		if editing && hadSplits {
			open.seedSplits = a.txn.data.existingSplits
		}

		// Close the transaction dialog, then open the split editor.
		a.closeTransactionDialog()
		a.split.openForTransaction(pending, open)

		return a, nil
	}

	svc := a.services
	undoManager := a.undoManager
	database := a.db
	file := a.fileOfOpen()
	return a, a.saveOpenDialog(asWrite(file, func() tea.Msg {
		// The payee is found or created in the transaction of the write
		// (withNewPayee), so a save that is refused leaves no new payee.
		if editing {
			updated := *existing
			updated.Date = date
			updated.Amount = amount
			updated.Status = status
			updated.SetMemo(memo)
			updated.PayeeID = types.NullableID{Valid: false}
			if !categoryID.IsNil() {
				updated.CategoryID = types.NullableID{ID: categoryID, Valid: true}
			} else {
				updated.CategoryID = types.NullableID{Valid: false}
			}

			if svc.Transaction != nil && undoManager != nil {
				// Use the splits-aware edit command when the prior state had
				// splits — this clears them as part of the same undo unit
				// (split→plain conversion). Otherwise the plain edit command
				// is sufficient.
				var cmd undo.Joinable
				if hadSplits {
					cmd = undo.NewEditTransactionWithSplitsCommand(svc.Transaction, &updated, nil)
				} else {
					cmd = undo.NewEditTransactionCommand(svc.Transaction, &updated)
				}
				setPayee := func(id types.ID) { updated.PayeeID = types.NullableID{ID: id, Valid: true} }
				if err := undoManager.Execute(context.TODO(), withNewPayee(database, svc.Payee, payeeName, setPayee, cmd)); err != nil {
					return errMsg{err: fmt.Errorf("failed to save transaction: %w", err)}
				}
			}
			return transactionDialogSavedMsg{savedDate: date, savedID: updated.ID, fileOf: file}
		}

		// Build transaction
		txn := transaction.NewTransactionFull(accountID, date, amount, types.NilID, categoryID, memo)
		txn.Status = status

		// Save via undo manager
		if svc.Transaction != nil && undoManager != nil {
			cmd := withNewPayee(database, svc.Payee, payeeName, txn.SetPayee, undo.NewCreateTransactionCommand(svc.Transaction, txn))
			if err := undoManager.Execute(context.TODO(), cmd); err != nil {
				return errMsg{err: fmt.Errorf("failed to save transaction: %w", err)}
			}
		}

		return transactionDialogSavedMsg{savedDate: date, savedID: txn.ID, fileOf: file}
	}))
}
