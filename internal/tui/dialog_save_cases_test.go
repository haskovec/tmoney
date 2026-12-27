package tui

import (
	"fmt"
	"slices"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// fieldOf returns the field with label of the dialog d.
func fieldOf(t *testing.T, d *dialog.Dialog, label string) *dialog.Field {
	t.Helper()
	f := d.FieldByLabel(label)
	if f == nil {
		t.Fatalf("the dialog has no field %q", label)
	}
	return f
}

// openLoaded opens the dialog that loadedDialogs calls name.
func openLoaded(name string) func(t *testing.T, f *raceFixture) {
	return func(t *testing.T, f *raceFixture) {
		t.Helper()
		for _, d := range loadedDialogs() {
			if d.name == name {
				load := d.open(t, f.app)
				closeMenu(f.app)
				f.app.Update(reply(t, load))
				return
			}
		}
		t.Fatalf("no dialog %q", name)
	}
}

// saveCategories returns two expense categories of the file, made once.
func saveCategories(t *testing.T, a *App) [2]*category.Category {
	t.Helper()
	var out [2]*category.Category
	for i, name := range []string{"Fictional Power", "Fictional Water"} {
		cat, err := a.services.Category.GetByName(t.Context(), name, nil)
		if err != nil {
			cat = category.NewCategory(name, category.TypeExpense)
			if err := a.services.Category.Create(t.Context(), cat); err != nil {
				t.Fatal(err)
			}
		}
		out[i] = cat
	}
	return out
}

// newSaveSchedule is a monthly schedule of the first account for today.
func newSaveSchedule(f *raceFixture, amount string) *scheduled.Transaction {
	return scheduled.NewTransactionWithAmount(f.checking[0].ID, scheduled.FrequencyMonthly,
		types.Today(), types.MustNewMoney(amount))
}

// scheduleWithLines is a schedule of two lines. With paycheck, the lines have
// the tags of a paycheck.
func scheduleWithLines(t *testing.T, f *raceFixture, paycheck bool) *scheduled.Transaction {
	t.Helper()
	cats := saveCategories(t, f.app)
	st := newSaveSchedule(f, "60.00")
	st.Splits = scheduled.SplitCollection{
		scheduled.NewCategorizedSplit(st.ID, cats[0].ID, types.MustNewMoney("100.00")),
		scheduled.NewCategorizedSplit(st.ID, cats[1].ID, types.MustNewMoney("-40.00")),
	}
	if paycheck {
		for i, section := range []PaycheckSection{PaycheckEarnings, PaycheckTax} {
			st.Splits[i].PaycheckSection = types.NullableString{String: section.tagString(), Valid: true}
		}
	}
	return st
}

// openOnSchedule stores st, puts the cursor of the Scheduled view on it, and
// presses the key of the dialog that loadedDialogs calls name.
func openOnSchedule(t *testing.T, f *raceFixture, st *scheduled.Transaction, name string) {
	t.Helper()
	a := f.app
	if err := a.services.Scheduled.Create(t.Context(), st); err != nil {
		t.Fatal(err)
	}
	runCmd(t, a, a.loadScheduledViewData(), 1)
	row := slices.IndexFunc(a.scheduled.data.allTxns, func(s *scheduled.Transaction) bool { return s.ID == st.ID })
	if row < 0 {
		t.Fatal("the Scheduled view does not show the schedule")
	}
	a.scheduled.table.SetCursor(row)
	openLoaded(name)(t, f)
}

// fillLines gives the open split editor two lines of amounts.
func fillLines(t *testing.T, f *raceFixture, amounts [2]string) {
	t.Helper()
	sd := f.app.split.editor
	if sd == nil {
		t.Fatal("the split editor is not open")
	}
	cats := saveCategories(t, f.app)
	for len(sd.rows) < 2 {
		sd.addRow()
	}
	for i := range amounts {
		sd.rows[i].categoryIndex = slices.Index(sd.categoryIDs, cats[i].ID)
		sd.rows[i].amountField.Value = amounts[i]
	}
}

// setSecondLegStatus sets the status of the second account's side of each
// transfer.
func setSecondLegStatus(t *testing.T, f *raceFixture, status string) {
	t.Helper()
	if _, err := f.app.db.Conn().ExecContext(t.Context(), "UPDATE transactions SET status = ? WHERE account_id = ? AND transfer_id IS NOT NULL",
		status, f.checking[1].ID.String()); err != nil {
		t.Fatal(err)
	}
}

// openLoanForm opens the loan wizard and fills in a new loan.
func openLoanForm(t *testing.T, f *raceFixture) {
	t.Helper()
	openLoaded("loan wizard")(t, f)
	a := f.app
	fields := a.loan.dlg.Fields()
	accounts, err := a.services.Account.List(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	fields[loanFieldName].Value = fmt.Sprintf("Fictional Loan %d", len(accounts))
	fields[loanFieldCurrentBalance].Value = "12000"
	fields[loanFieldAPR].Value = "6"
	fields[loanFieldPayment].Value = "500"
	fields[loanFieldNextPaymentDate].Value = formatLoanDate(types.Today().AddDays(20))
	a.loan.refreshDerived()
}

// savedDialogs is each dialog that stays open until the reply of its save. A
// dialog that adopts saveOpenDialog gets a case here. For the move of an
// account to the other ledger see TestDialogSave_LedgerMove.
func savedDialogs() []savedDialog {
	txnMemo := func(a *App) *dialog.Field { return a.txn.dlg.FieldByLabel("Memo") }
	schedMemo := func(a *App) *dialog.Field { return a.sched.dlg.FieldByLabel("Memo") }
	lineMemo := func(a *App) *dialog.Field { return &a.split.editor.rows[0].memoField }
	previewMemo := func(a *App) *dialog.Field { return a.schedPreviewDialog.HeaderDialog().FieldByLabel("Memo") }
	// closing gives a case whose save fails while the account acct is closed.
	closing := func(d savedDialog, acct func(f *raceFixture) *account.Account) savedDialog {
		d.shows = "closed"
		d.refuse = func(t *testing.T, f *raceFixture) { t.Helper(); closeInFile(t, f.app.db, acct(f)) }
		d.accept = func(t *testing.T, f *raceFixture) {
			t.Helper()
			if err := account.NewRepository(f.app.db).Update(t.Context(), acct(f)); err != nil {
				t.Fatal(err)
			}
		}
		return d
	}
	second := func(f *raceFixture) *account.Account { return f.checking[1] }
	loanInstitution := func(a *App) *dialog.Field { return a.loan.dlg.FieldByLabel("Institution") }
	acctInstitution := func(a *App) *dialog.Field { return a.acct.dlg.FieldByLabel("Institution") }

	return []savedDialog{
		{
			name: "new transaction", want: "transaction", view: ViewRegister, text: txnMemo, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				openLoaded("new transaction")(t, f)
				fieldOf(t, f.app.txn.dlg, "Amount").Value = "-5.00"
			},
		},
		{
			name: "edit transaction", want: "transaction", view: ViewRegister, text: txnMemo,
			open: openLoaded("edit transaction"),
		},
		{
			name: "new transaction with splits", want: "split", view: ViewRegister, text: lineMemo, adds: 3,
			open: func(t *testing.T, f *raceFixture) {
				saveCategories(t, f.app)
				openLoaded("new transaction")(t, f)
				fieldOf(t, f.app.txn.dlg, "Amount").Value = "-5.00"
				fieldOf(t, f.app.txn.dlg, "Split transaction").Checked = true
				focusSave(t, f.app)
				pressKey(f.app, enterKey())
				fillLines(t, f, [2]string{"-3.00", "-2.00"})
			},
		},
		{
			name: "edit transaction to splits", want: "split", view: ViewRegister, text: lineMemo, adds: 2,
			open: func(t *testing.T, f *raceFixture) {
				saveCategories(t, f.app)
				openLoaded("edit transaction")(t, f)
				fieldOf(t, f.app.txn.dlg, "Amount").Value = "-5.00"
				fieldOf(t, f.app.txn.dlg, "Split transaction").Checked = true
				focusSave(t, f.app)
				pressKey(f.app, enterKey())
				fillLines(t, f, [2]string{"-3.00", "-2.00"})
			},
		},
		closing(savedDialog{
			name: "new transfer", want: "transfer", view: ViewRegister, adds: 2,
			open: func(t *testing.T, f *raceFixture) {
				openLoaded("transfer")(t, f)
				s := &f.app.transfer
				fieldOf(t, s.dlg, "From").SelectIndex(slices.Index(s.accountIDs, f.checking[0].ID))
				fieldOf(t, s.dlg, "To").SelectIndex(slices.Index(s.accountIDs, f.invest.ID))
				fieldOf(t, s.dlg, "Amount").Value = "25.00"
			},
		}, func(f *raceFixture) *account.Account { return f.invest }),
		{
			name: "edit transfer", want: "transfer", view: ViewRegister, shows: "reconciled",
			refuse: func(t *testing.T, f *raceFixture) { t.Helper(); setSecondLegStatus(t, f, "reconciled") },
			accept: func(t *testing.T, f *raceFixture) { t.Helper(); setSecondLegStatus(t, f, "uncleared") },
			open: func(t *testing.T, f *raceFixture) {
				a := f.app
				res, err := a.services.Transfer.Create(t.Context(), transfer.Spec{
					FromAccountID: f.checking[0].ID, ToAccountID: f.checking[1].ID,
					Date: types.Today(), Amount: types.MustNewMoney("30.00"),
				})
				if err != nil {
					t.Fatal(err)
				}
				leg, _ := res.LegForAccount(f.checking[0].ID)
				a.pendingRegisterSelectID = leg.RowID
				runCmd(t, a, a.loadRegisterData(f.checking[0].ID), 1)
				a.focusRegisterTable(a.register.table)
				a.Update(reply(t, pressKey(a, enterKey())))
			},
		},
		refusedWhen(savedDialog{
			name: "edit payee", want: "payee", view: ViewRegister, open: openEditPayee,
		}, "is a system", setSQL(
			"UPDATE categories SET system_category = true WHERE name = 'Fictional Garden'",
			"UPDATE categories SET system_category = false WHERE name = 'Fictional Garden'")),
		{
			name: "new account", want: "account", view: ViewRegister, text: acctInstitution, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				openLoaded("new account")(t, f)
				accounts, err := f.app.services.Account.List(t.Context(), false)
				if err != nil {
					t.Fatal(err)
				}
				fieldOf(t, f.app.acct.dlg, "Name").Value = fmt.Sprintf("Fictional Savings %d", len(accounts))
			},
		},
		{
			name: "edit account", want: "account", view: ViewRegister, text: acctInstitution,
			open: openLoaded("edit account"),
		},
		{
			name: "new schedule", want: "scheduled", view: ViewScheduled, text: schedMemo, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				openLoaded("new schedule")(t, f)
				fieldOf(t, f.app.sched.dlg, "Account").SelectIndex(slices.Index(f.app.sched.accountIDs, f.checking[0].ID))
				fieldOf(t, f.app.sched.dlg, "Amount").Value = "-5.00"
			},
		},
		{
			name: "edit schedule", want: "scheduled", view: ViewScheduled, text: schedMemo,
			open: openLoaded("edit schedule"),
		},
		{
			name: "new schedule with lines", want: "split", view: ViewScheduled, text: lineMemo, adds: 3,
			open: func(t *testing.T, f *raceFixture) {
				saveCategories(t, f.app)
				openLoaded("new schedule")(t, f)
				fieldOf(t, f.app.sched.dlg, "Account").SelectIndex(slices.Index(f.app.sched.accountIDs, f.checking[0].ID))
				fieldOf(t, f.app.sched.dlg, "Amount").Value = "-5.00"
				fieldOf(t, f.app.sched.dlg, "Split transaction").Checked = true
				focusSave(t, f.app)
				pressKey(f.app, enterKey())
				fillLines(t, f, [2]string{"-3.00", "-2.00"})
			},
		},
		{
			name: "paycheck to one line", want: "scheduled", view: ViewScheduled, text: schedMemo, adds: -2, confirms: true,
			open: func(t *testing.T, f *raceFixture) {
				openOnSchedule(t, f, scheduleWithLines(t, f, true), "edit schedule")
				fieldOf(t, f.app.sched.dlg, "Split transaction").Checked = false
			},
		},
		{
			name: "paycheck lines without their tags", want: "split", view: ViewScheduled, text: lineMemo, adds: 1, confirms: true,
			open: func(t *testing.T, f *raceFixture) {
				openOnSchedule(t, f, scheduleWithLines(t, f, true), "edit schedule")
				focusSave(t, f.app)
				pressKey(f.app, enterKey())
				sd := f.app.split.editor
				if sd == nil {
					t.Fatal("the split editor is not open")
				}
				sd.rows[1].amountField.Value = "-30.00"
				sd.addRow()
				sd.rows[2].categoryIndex = sd.rows[1].categoryIndex
				sd.rows[2].amountField.Value = "-10.00"
			},
		},
		{
			name: "new scheduled transfer", want: "scheduled", view: ViewScheduled, text: schedMemo, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				openLoaded("new scheduled transfer")(t, f)
				s := &f.app.sched
				fieldOf(t, s.dlg, "From").SelectIndex(slices.Index(s.accountIDs, f.checking[0].ID))
				fieldOf(t, s.dlg, "To").SelectIndex(slices.Index(s.accountIDs, f.checking[1].ID))
				fieldOf(t, s.dlg, "Amount").Value = "25.00"
			},
		},
		{
			name: "edit scheduled transfer", want: "scheduled", view: ViewScheduled, text: schedMemo,
			open: func(t *testing.T, f *raceFixture) {
				st := newSaveSchedule(f, "-25.00")
				st.SetTransfer(f.checking[1].ID)
				openOnSchedule(t, f, st, "edit schedule")
			},
		},
		{
			name: "schedule preview", want: "schedulePreview", view: ViewScheduled, text: previewMemo, adds: 1,
			open: func(t *testing.T, f *raceFixture) {
				openOnSchedule(t, f, newSaveSchedule(f, "-15.00"), "schedule preview")
			},
		},
		{
			name: "schedule preview with lines", want: "schedulePreview", view: ViewScheduled, text: previewMemo, adds: 3,
			open: func(t *testing.T, f *raceFixture) {
				openOnSchedule(t, f, scheduleWithLines(t, f, false), "schedule preview")
			},
		},
		closing(savedDialog{
			name: "schedule preview of a transfer", want: "schedulePreview", view: ViewScheduled, adds: 2,
			open: func(t *testing.T, f *raceFixture) {
				st := newSaveSchedule(f, "-25.00")
				st.SetTransfer(f.checking[1].ID)
				openOnSchedule(t, f, st, "schedule preview")
			},
		}, second),
		{
			name: "paycheck wizard", want: "paycheckWizard", view: ViewRegister, adds: 3,
			text: func(a *App) *dialog.Field { return a.paycheck.wizard.Memo() },
			open: func(t *testing.T, f *raceFixture) {
				cats := saveCategories(t, f.app)
				openLoaded("paycheck wizard")(t, f)
				w := f.app.paycheck.wizard
				w.NextPayday().Value = formatLoanDate(types.Today().AddDays(5))
				w.DepositAccount().SelectIndex(slices.Index(w.accountIDs, f.checking[0].ID))
				for i, amount := range []string{"1000", "-100"} {
					line := w.AddRow(PaycheckPostTax)
					line.SetCategoryIndex(slices.Index(w.categoryIDs, cats[i].ID))
					line.AmountField().Value = amount
				}
			},
		},
		{
			name: "new loan", want: "loanWizard", view: ViewRegister, text: loanInstitution, adds: 4,
			open: openLoanForm,
		},
		{
			name: "edit loan", want: "loanWizard", view: ViewScheduled, text: loanInstitution,
			open: func(t *testing.T, f *raceFixture) {
				a := f.app
				openLoanForm(t, f)
				name := a.loan.dlg.Fields()[loanFieldName].Value
				focusSave(t, a)
				_, reload := a.Update(goodReply(t, pressKey(a, enterKey())))
				if reload == nil {
					t.Fatal("the loan was not made")
				}
				acct, err := a.services.Account.GetByName(t.Context(), name)
				if err != nil {
					t.Fatal(err)
				}
				runCmd(t, a, a.loadScheduledViewData(), 1)
				row := slices.IndexFunc(a.scheduled.data.allTxns, func(st *scheduled.Transaction) bool {
					return slices.ContainsFunc(st.Splits, func(sp *scheduled.Split) bool { return sp.TransferAccountID.ID == acct.ID })
				})
				if row < 0 {
					t.Fatal("the Scheduled view does not show the loan")
				}
				a.scheduled.table.SetCursor(row)
				openLoaded("edit schedule")(t, f)
				d := a.sched.dlg
				d.SetFocusIndex(len(d.Fields()) + 2) // Edit as loan
				a.Update(reply(t, pressKey(a, enterKey())))
			},
		},
	}
}

// The move of an account to the other ledger asks first. No returns to the
// dialog with its input. After Yes, a move that fails (the account got a row
// after the plan) does the same, and the next Save plans the move again.
func TestDialogSave_LedgerMove(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	hsa := account.NewAccount("Fictional HSA", account.TypeHSAInvestment, "USD", types.MustNewMoney("10.00"), types.MustParseDate("2020-01-01"))
	if err := a.services.Account.Create(t.Context(), hsa); err != nil {
		t.Fatal(err)
	}
	move := func() {
		t.Helper()
		if _, err := a.services.Transfer.Create(t.Context(), transfer.Spec{
			FromAccountID: f.checking[0].ID, ToAccountID: hsa.ID,
			Date: types.Today(), Amount: types.MustNewMoney("5.00"),
		}); err != nil {
			t.Fatal(err)
		}
	}
	move()
	runCmd(t, a, a.loadSidebarData(), 1)
	a.sidebar.SelectAccount(hsa.ID)
	openLoaded("edit account")(t, f)
	fieldOf(t, a.acct.dlg, "Type").SelectIndex(accountTypeToIndex(account.TypeHSA))
	fieldOf(t, a.acct.dlg, "Notes").Value = "Fictional note"
	d := savedDialog{want: "account", confirms: true}

	focusSave(t, a)
	input := inputState(t, a)
	pressKey(a, enterKey())
	if got := frontName(a); got != "confirm" {
		t.Fatalf("the modal in front is %q, want confirm", got)
	}
	pressKey(a, enterKey()) // No has the focus
	if got := frontName(a); got != "account" {
		t.Fatalf("after No the modal in front is %q, want account", got)
	}
	if got := inputState(t, a); got != input {
		t.Errorf("No changed the input:\n got %s\nwant %s", got, input)
	}

	save := pressSave(t, a, d)
	move()
	a.Update(failedReply(t, save))
	if got := frontName(a); got != "account" {
		t.Fatalf("after the failure the modal in front is %q, want account", got)
	}
	if got := inputState(t, a); got != input {
		t.Errorf("the failure changed the input:\n got %s\nwant %s", got, input)
	}
	if a.acct.dlg.ErrorMsg() == "" {
		t.Error("the dialog does not show the error")
	}

	save = pressSave(t, a, d)
	if cmd := pressKey(a, enterKey()); cmd != nil {
		t.Error("a second Enter started a second move")
	}
	a.Update(goodReply(t, save))
	if got := frontName(a); got != "" {
		t.Errorf("the %s dialog is open after the move", got)
	}
	got, err := a.services.Account.GetByID(t.Context(), hsa.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != account.TypeHSA || got.Notes.String != "Fictional note" {
		t.Errorf("the account has the type %s and the notes %q", got.Type, got.Notes.String)
	}
}

// The edit of an account changes a copy. The sidebar shows the account while
// the save runs, and a save that fails leaves it as it was.
func TestDialogSave_AccountEditWorksOnACopy(t *testing.T) {
	f := newOpeningFixture(t, ViewRegister)
	a := f.app
	openLoaded("edit account")(t, f)
	shown := a.acct.data.account
	before := *shown
	fieldOf(t, a.acct.dlg, "Name").Value = "Birch Fictional"
	fieldOf(t, a.acct.dlg, "Institution").Value = tooLong
	save := pressSave(t, a, savedDialog{want: "account"})
	msg := runCmdWhileReading(save, func() { _ = shown.Name })
	if _, ok := savedReply(msg).(errMsg); !ok {
		t.Fatalf("the save gave %T, want an errMsg", savedReply(msg))
	}
	if *shown != before {
		t.Errorf("the failed save changed the account of the dialog to %+v", *shown)
	}
}
