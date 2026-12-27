package tui

import (
	"context"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/loan"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// Save: the new-loan path builds the loan account, the optional asset account
// and the payment schedule inside one compound undo command; the edit path
// rewrites the live schedule in place.

// resolveLoanPrincipalSelection reads the Principal Category combo into a
// save-time decision. useDefault=true means the synthetic Loan > Principal row
// is selected — resolve via GetOrCreateLoanPrincipalCategory at save. Otherwise
// pickedID is the chosen category, or NilID for "(None)" (an unlabeled
// principal line). A real Loan:Principal category selects normally (its own ID,
// no get-or-create needed).
func resolveLoanPrincipalSelection(st *loanWizardData, f *dialog.Field) (useDefault bool, pickedID types.ID) {
	idx := f.SelectedIndex
	if idx <= 0 || idx >= len(st.principalOptions) {
		return false, types.NilID // "(None)" or out of range → unlabeled
	}
	if st.principalOptions[idx] == loanPrincipalDefaultDisplay && st.principalIDs[idx].IsNil() {
		return true, types.NilID
	}
	return false, st.principalIDs[idx]
}

// submit dispatches to the new-loan or Edit-as-loan save path. A nil command
// means validation failed: the wizard stays open carrying its field errors.
// On success the surface is closed before the command runs.
func (s *loanSurface) submit(deps loanDeps) tea.Cmd {
	if s.dlg == nil {
		return nil
	}
	if s.state != nil && s.state.mode == loanWizardModeEdit {
		return s.submitEdit(deps)
	}
	return s.submitNew(deps)
}

// submitNew validates the wizard's fields and, on success, persists
// the loan account, optional asset account, and monthly loan-shaped schedule as
// one atomic, single-undo operation. Validation errors leave the wizard open
// with per-field errors set.
func (s *loanSurface) submitNew(deps loanDeps) tea.Cmd {
	d, st := s.dlg, s.state
	if d == nil || st == nil {
		return nil
	}
	fields := d.Fields()
	if len(fields) < loanFieldFieldsCount {
		return nil
	}
	d.ClearErrors()
	hasErr := false

	setErr := func(idx int, msg string) {
		fields[idx].Error = msg
		hasErr = true
	}

	name := strings.TrimSpace(fields[loanFieldName].Value)
	if name == "" {
		setErr(loanFieldName, "Loan name is required")
	}

	owed, err := parseAmountInput(fields[loanFieldCurrentBalance].Value)
	if err != nil || !owed.IsPositive() {
		setErr(loanFieldCurrentBalance, "Enter the (positive) balance you owe today")
	}

	apr, err := parseAmountInput(fields[loanFieldAPR].Value)
	if err != nil {
		setErr(loanFieldAPR, "Invalid APR")
	} else if apr.Float64() < 0 || apr.Float64() >= 100 {
		setErr(loanFieldAPR, "APR must be between 0 and 100")
	}

	pi, err := parseAmountInput(fields[loanFieldPayment].Value)
	if err != nil || !pi.IsPositive() {
		setErr(loanFieldPayment, "Enter the monthly P&I payment")
	}

	nextDate, err := parseDateInput(fields[loanFieldNextPaymentDate].Value)
	dateOK := err == nil
	if !dateOK {
		setErr(loanFieldNextPaymentDate, "Invalid date (MM/DD/YYYY)")
	}

	fromIdx := fields[loanFieldFromAccount].SelectedIndex
	if fromIdx < 0 || fromIdx >= len(st.accountIDs) {
		d.SetErrorMsg("Pick a funding account (no eligible accounts found)")
		hasErr = true
	}

	// A payment writes a row in the funding account and, for its principal
	// line, in the loan account. A row cannot be dated before its account's
	// opening date, so a first payment before either could never post. The
	// loan account opens today unless the loan is new (see loanOpeningDate).
	// That date depends on the balance, so without a valid balance it is not
	// known and is not checked: the balance error is the one to show.
	openingDate := loanOpeningDate(fields, owed)
	if dateOK {
		if owed.IsPositive() && nextDate.Before(openingDate) {
			setErr(loanFieldNextPaymentDate, "Must be on or after "+formatLoanDate(openingDate)+", when the loan account opens")
		} else if funding := st.fundingAccount(fromIdx); funding != nil && nextDate.Before(funding.OpeningDate) {
			setErr(loanFieldNextPaymentDate, "Must be on or after "+formatLoanDate(funding.OpeningDate)+", when "+funding.Name+" opened")
		}
	}

	// Negative-amortization guard: the P&I payment must exceed the first
	// month's interest. Validated up front so the user sees a field error
	// rather than a failed save.
	if !hasErr {
		if _, _, _, sErr := loan.SplitPayment(owed, apr, pi); sErr != nil {
			setErr(loanFieldPayment, "Payment does not cover the first month's interest")
		}
	}

	// Escrow lines: each row with a category selected needs a positive amount.
	var escrow []scheduled.LoanEscrowLine
	for k := range loanMaxEscrowLines {
		catField := fields[loanEscrowCatIndex(k)]
		if catField.SelectedIndex <= 0 {
			continue // (None): an unused escrow row
		}
		catID := st.categoryIDs[catField.SelectedIndex]
		amtIdx := loanEscrowAmtIndex(k)
		amt, aErr := parseAmountInput(fields[amtIdx].Value)
		if aErr != nil || !amt.IsPositive() {
			setErr(amtIdx, "Enter a positive escrow amount")
			continue
		}
		escrow = append(escrow, scheduled.LoanEscrowLine{CategoryID: catID, Amount: amt})
	}

	// Asset section.
	trackAsset := fields[loanFieldTrackAsset].Checked
	assetName := strings.TrimSpace(fields[loanFieldAssetName].Value)
	var assetValue types.Money
	if trackAsset {
		if assetName == "" {
			setErr(loanFieldAssetName, "Asset name is required")
		}
		assetValue, err = parseAmountInput(fields[loanFieldAssetValue].Value)
		if err != nil {
			setErr(loanFieldAssetValue, "Invalid amount")
		}
	}

	if hasErr {
		return nil
	}

	// Resolve the funding account (for currency inheritance) and prefill-only
	// origination inputs.
	fromID := st.accountIDs[fromIdx]
	currency := "USD"
	if funding := st.fundingAccount(fromIdx); funding != nil {
		currency = funding.Currency
	}

	institution := strings.TrimSpace(fields[loanFieldInstitution].Value)
	payeeName := strings.TrimSpace(fields[loanFieldPayee].Value)
	autoPost := fields[loanFieldAutoPost].Checked

	// Resolve the interest category selection: the default row get-or-creates
	// Loan:Interest at save time; any other row uses the selected category.
	aprPositive := apr.IsPositive()
	interestField := fields[loanFieldInterestCategory]
	interestDefault := false
	interestPickedID := types.NilID
	if aprPositive {
		idx := interestField.SelectedIndex
		if idx >= 0 && idx < len(st.interestOptions) {
			if st.interestOptions[idx] == loanInterestDefaultDisplay {
				interestDefault = true
			} else {
				interestPickedID = st.interestIDs[idx]
			}
		} else {
			interestDefault = true
		}
	}

	// Principal category (independent of APR; the principal line always exists).
	principalDefault, principalPickedID := resolveLoanPrincipalSelection(st, fields[loanFieldPrincipalCategory])

	file := deps.file()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		accountSvc, categorySvc, payeeSvc, schedSvc, undoMgr :=
			deps.accounts(), deps.categories(), deps.payees(), deps.scheduled(), deps.undo()
		if accountSvc == nil || schedSvc == nil || undoMgr == nil {
			return errMsg{err: fmt.Errorf("services not available")}
		}

		// One transaction: the payee and the default categories that the loan
		// needs and that are not on file, then the loan account, the optional
		// asset account and the schedule (undo.PrepareCommand). A refused step
		// leaves nothing: before, the payee and the categories were created
		// first, and a refused loan left them. The undo of the loan keeps
		// them, as before: a later row can name them.
		create := undo.NewPrepareCommand(deps.database(), func(ctx context.Context, tx db.Queryer) (undo.Joinable, error) {
			var payeeID types.ID
			if payeeName != "" && payeeSvc != nil {
				py, _, pErr := payeeSvc.InTx(tx).GetOrCreate(ctx, payeeName)
				if pErr != nil {
					return nil, fmt.Errorf("failed to create payee: %w", pErr)
				}
				payeeID = py.ID
			}

			interestCatID, principalCatID, cErr := loanDefaultCategories(ctx, categorySvc, tx,
				interestPickedID, aprPositive && interestDefault, principalPickedID, principalDefault)
			if cErr != nil {
				return nil, cErr
			}

			// Loan account: liabilities are stored negative.
			loanAcct := account.NewAccount(name, account.TypeLoan, currency, owed.Neg(), openingDate)
			loanAcct.SetInterestRate(apr)
			if institution != "" {
				loanAcct.SetInstitution(institution)
			}

			// Month-one snapshot + schedule assembly (mirrors ComputeLoanSplits;
			// clamped final + zero-interest omission handled inside the shared
			// BuildLoanSchedule, which the CLI `loan add` also uses so both
			// create an identical loan-shaped schedule).
			schedule, _, bErr := scheduled.BuildLoanSchedule(fromID, nextDate, payeeID, autoPost, scheduled.LoanSnapshotInput{
				LoanAccountID:  loanAcct.ID,
				APR:            apr,
				Owed:           owed,
				PIPayment:      pi,
				InterestCatID:  interestCatID,
				PrincipalCatID: principalCatID,
				Escrow:         escrow,
			})
			if bErr != nil {
				return nil, fmt.Errorf("failed to build loan schedule: %w", bErr)
			}

			// The single-undo compound: loan account → optional asset account
			// → schedule. Its first run joins this transaction; its undo and
			// its redo each run in one of their own.
			steps := []undo.Step{undo.NewCreateAccountCommand(accountSvc, loanAcct)}
			if trackAsset {
				assetAcct := account.NewAccount(assetName, account.TypeAsset, currency, assetValue, openingDate)
				steps = append(steps, undo.NewCreateAccountCommand(accountSvc, assetAcct))
			}
			steps = append(steps, undo.NewCreateScheduledTransactionCommand(schedSvc, schedule))
			return undo.NewCompoundCommand(deps.database(), "Create loan", steps...), nil
		})
		if err := undoMgr.Execute(ctx, create); err != nil {
			return errMsg{err: fmt.Errorf("failed to create loan: %w", err)}
		}
		return loanWizardSavedMsg{fileOf: file}
	})
}

// submitEdit validates the Edit-as-loan form and, on success, applies
// the loan-account edits (name / institution / APR) and rewrites the schedule's
// month-one template snapshot (rebalanced, freshly tagged — this also (re)tags a
// loan-adoptable schedule, promoting it to strictly loan-shaped) as one atomic,
// single-undo operation. owed is the loan's live balance loaded when the wizard
// opened, so the rebuilt snapshot matches what the next post would compute.
func (s *loanSurface) submitEdit(deps loanDeps) tea.Cmd {
	d, st := s.dlg, s.state
	if d == nil || st == nil || st.existingSchedule == nil || st.loanAccount == nil {
		return nil
	}
	fields := d.Fields()
	if len(fields) < loanFieldFieldsCount {
		return nil
	}
	d.ClearErrors()
	hasErr := false
	setErr := func(idx int, msg string) {
		fields[idx].Error = msg
		hasErr = true
	}

	name := strings.TrimSpace(fields[loanFieldName].Value)
	if name == "" {
		setErr(loanFieldName, "Loan name is required")
	}

	apr, err := parseAmountInput(fields[loanFieldAPR].Value)
	if err != nil {
		setErr(loanFieldAPR, "Invalid APR")
	} else if apr.Float64() < 0 || apr.Float64() >= 100 {
		setErr(loanFieldAPR, "APR must be between 0 and 100")
	}

	pi, err := parseAmountInput(fields[loanFieldPayment].Value)
	if err != nil || !pi.IsPositive() {
		setErr(loanFieldPayment, "Enter the monthly P&I payment")
	}

	owed := st.owed
	if !owed.IsPositive() {
		d.SetErrorMsg("This loan appears to be paid off — nothing to edit.")
		hasErr = true
	}

	if !hasErr {
		if _, _, _, sErr := loan.SplitPayment(owed, apr, pi); sErr != nil {
			setErr(loanFieldPayment, "Payment does not cover the first month's interest")
		}
	}

	var escrow []scheduled.LoanEscrowLine
	for k := range loanMaxEscrowLines {
		catField := fields[loanEscrowCatIndex(k)]
		if catField.SelectedIndex <= 0 {
			continue
		}
		catID := st.categoryIDs[catField.SelectedIndex]
		amtIdx := loanEscrowAmtIndex(k)
		amt, aErr := parseAmountInput(fields[amtIdx].Value)
		if aErr != nil || !amt.IsPositive() {
			setErr(amtIdx, "Enter a positive escrow amount")
			continue
		}
		escrow = append(escrow, scheduled.LoanEscrowLine{CategoryID: catID, Amount: amt})
	}

	if hasErr {
		return nil
	}

	institution := strings.TrimSpace(fields[loanFieldInstitution].Value)
	autoPost := fields[loanFieldAutoPost].Checked

	aprPositive := apr.IsPositive()
	interestField := fields[loanFieldInterestCategory]
	interestDefault := false
	interestPickedID := types.NilID
	if aprPositive {
		idx := interestField.SelectedIndex
		if idx >= 0 && idx < len(st.interestOptions) {
			if st.interestOptions[idx] == loanInterestDefaultDisplay {
				interestDefault = true
			} else {
				interestPickedID = st.interestIDs[idx]
			}
		} else {
			interestDefault = true
		}
	}

	// Principal category (independent of APR; the principal line always exists).
	principalDefault, principalPickedID := resolveLoanPrincipalSelection(st, fields[loanFieldPrincipalCategory])

	// The save edits copies, made here on the Update goroutine. The wizard
	// opened on the row that the Scheduled view shows, and the save runs on a
	// goroutine of its own: an edit in place raced with the view, and a save
	// that failed left the view with values that were never saved (HIGH-37).
	schedule := st.existingSchedule.Clone()
	acct := *st.loanAccount
	loanAcct := &acct

	file := deps.file()
	return asWrite(file, func(ctx context.Context) tea.Msg {
		accountSvc, categorySvc, schedSvc, undoMgr :=
			deps.accounts(), deps.categories(), deps.scheduled(), deps.undo()
		if accountSvc == nil || schedSvc == nil || undoMgr == nil {
			return errMsg{err: fmt.Errorf("services not available")}
		}

		// One transaction: the default categories that the edit needs and
		// that are not on file, then the account edit and the template
		// rewrite (undo.PrepareCommand), so a refused edit leaves no new
		// category.
		edit := undo.NewPrepareCommand(deps.database(), func(ctx context.Context, tx db.Queryer) (undo.Joinable, error) {
			interestCatID, principalCatID, cErr := loanDefaultCategories(ctx, categorySvc, tx,
				interestPickedID, aprPositive && interestDefault, principalPickedID, principalDefault)
			if cErr != nil {
				return nil, cErr
			}

			parent, splits, _, bErr := scheduled.BuildLoanSnapshot(scheduled.LoanSnapshotInput{
				LoanAccountID:  loanAcct.ID,
				APR:            apr,
				Owed:           owed,
				PIPayment:      pi,
				InterestCatID:  interestCatID,
				PrincipalCatID: principalCatID,
				Escrow:         escrow,
			})
			if bErr != nil {
				return nil, fmt.Errorf("failed to rebuild loan schedule: %w", bErr)
			}

			// Apply loan-account edits.
			loanAcct.Name = name
			loanAcct.SetInterestRate(apr)
			loanAcct.SetInstitution(institution)

			// Rewrite the template snapshot with fresh tags; preserve cadence,
			// routing (account/next date), payee, memo, and duration.
			schedule.SetAmount(parent)
			schedule.ClearCategory()
			schedule.SetAutoPost(autoPost)
			schedule.Splits = scheduled.SplitCollection(splits)

			// One single-undo operation: account edit + template rewrite.
			return undo.NewCompoundCommand(deps.database(), "Edit loan",
				undo.NewEditAccountCommand(accountSvc, loanAcct),
				undo.NewEditScheduledTransactionCommand(schedSvc, schedule),
			), nil
		})
		if err := undoMgr.Execute(ctx, edit); err != nil {
			return errMsg{err: fmt.Errorf("failed to save loan edit: %w", err)}
		}
		return loanWizardSavedMsg{edited: true, fileOf: file}
	})
}

// loanOpeningDate applies the spec's opening-date rule: use the provided open
// date only for a new loan at origination — the open date is set and the
// current balance equals the original principal — otherwise today (a mid-life
// balance is a today snapshot with no history behind it).
func loanOpeningDate(fields []*dialog.Field, owed types.Money) types.Date {
	openField := fields[loanFieldOpenDate]
	if dialog.IsBlankDateInput(openField.Value) {
		return types.Today()
	}
	openDate, err := parseDateInput(openField.Value)
	if err != nil {
		return types.Today()
	}
	origStr := strings.TrimSpace(fields[loanFieldOrigPrincipal].Value)
	if origStr == "" {
		return types.Today()
	}
	orig, err := parseAmountInput(origStr)
	if err != nil || !orig.Equal(owed) {
		return types.Today()
	}
	return openDate
}

// formatLoanDate gives d in the wizard's MM/DD/YYYY form.
func formatLoanDate(d types.Date) string {
	return d.Time().Format("01/02/2006")
}

// afterLoanWizardSave toasts the save and reloads every view that the loan
// account and its schedule appear in.
func (a *App) afterLoanWizardSave(edited bool) tea.Cmd {
	if a.statusbar != nil {
		text := "Loan created."
		if edited {
			text = "Loan updated."
		}
		a.statusbar.SetToast(text, widget.NotificationInfo)
	}
	return tea.Batch(
		a.reloadAfterAccountWrite(),
		a.loadScheduledDueCount(),
		widget.ClearToastCmd(),
	)
}

// loanDefaultCategories gives the interest and the principal category of a
// loan. A category that the user picked is used as it is. A default (useInterest
// or usePrincipal) is found, or created when it is not on file, through
// categorySvc bound to tx, the transaction of the loan's write, so a refused
// write leaves no new category.
func loanDefaultCategories(ctx context.Context, categorySvc *category.Service, tx db.Queryer, interestID types.ID, useInterest bool, principalID types.ID, usePrincipal bool) (types.ID, types.ID, error) {
	if (useInterest || usePrincipal) && categorySvc == nil {
		return types.NilID, types.NilID, fmt.Errorf("category service not available")
	}
	if useInterest {
		cat, err := categorySvc.InTx(tx).GetOrCreateLoanInterestCategory(ctx)
		if err != nil {
			return types.NilID, types.NilID, fmt.Errorf("failed to resolve interest category: %w", err)
		}
		interestID = cat.ID
	}
	if usePrincipal {
		cat, err := categorySvc.InTx(tx).GetOrCreateLoanPrincipalCategory(ctx)
		if err != nil {
			return types.NilID, types.NilID, fmt.Errorf("failed to resolve principal category: %w", err)
		}
		principalID = cat.ID
	}
	return interestID, principalID, nil
}
