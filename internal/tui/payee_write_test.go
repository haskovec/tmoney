package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// payeeWriteEnv is a file for the tests of the saves that create a payee by
// name: Checking opens on 2020-01-01 and holds one plain row and one monthly
// schedule; Salary and Groceries are categories; Northwind Traders is a payee.
// The App has every service, the undo manager and the handle.
type payeeWriteEnv struct {
	a         *App
	database  *db.DB
	svc       *app.Services
	checking  *account.Account
	row       *transaction.Transaction
	sched     *scheduled.Transaction
	salary    *category.Category
	groceries *category.Category
}

func newPayeeWriteEnv(t *testing.T) *payeeWriteEnv {
	t.Helper()
	database := dbtest.New(t)
	svc := app.NewServices(database)
	e := &payeeWriteEnv{database: database, svc: svc}
	e.checking = account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("5000"),
		types.NewDate(2020, time.January, 1))
	if err := svc.Account.Create(t.Context(), e.checking); err != nil {
		t.Fatalf("create account: %v", err)
	}
	e.salary = category.NewCategory("Salary", category.TypeIncome)
	e.groceries = category.NewCategory("Groceries", category.TypeExpense)
	for _, c := range []*category.Category{e.salary, e.groceries} {
		if err := svc.Category.Create(t.Context(), c); err != nil {
			t.Fatalf("create category: %v", err)
		}
	}
	if _, _, err := svc.Payee.GetOrCreate(t.Context(), "Northwind Traders"); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	e.row = transaction.NewTransaction(e.checking.ID, types.NewDate(2024, time.March, 1), types.MustNewMoney("-40"))
	if err := svc.Transaction.Create(t.Context(), e.row); err != nil {
		t.Fatalf("create row: %v", err)
	}
	e.sched = scheduled.NewTransactionWithAmount(e.checking.ID, scheduled.FrequencyMonthly,
		types.NewDate(2024, time.June, 1), types.MustNewMoney("-80"))
	if err := svc.Scheduled.Create(t.Context(), e.sched); err != nil {
		t.Fatalf("create schedule: %v", err)
	}
	e.a = &App{
		currentView: ViewRegister,
		width:       120,
		height:      40,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		styles:      widget.NewStyles(),
		services:    *svc,
		undoManager: undo.NewManager(),
		db:          database,
	}
	open := *e.checking
	e.a.sidebar.SetAccounts([]*account.Account{&open})
	e.a.sidebar.SelectAccount(open.ID)
	return e
}

// closeInFile closes the account in the file only. The sidebar and the
// dialogs keep it as they read it, open, as when another window closes it
// while a dialog is open. So the dialog's own checks pass, and the service
// refuses the save, after the payee used to be created.
func closeInFile(t *testing.T, database *db.DB, acct *account.Account) {
	t.Helper()
	closed := *acct
	closed.Close(types.NewDate(2024, time.December, 31))
	if err := account.NewRepository(database).Update(t.Context(), &closed); err != nil {
		t.Fatalf("close %s: %v", acct.Name, err)
	}
}

// payeeWriteRows returns each row of the tables that a save can write, without
// the timestamps, so a refused save can be compared with the file before it.
func payeeWriteRows(t *testing.T, database *db.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{"payees", "categories", "accounts", "transactions",
		"transaction_splits", "scheduled_transactions", "scheduled_split_items"} {
		rows, err := database.Conn().QueryContext(t.Context(), "SELECT * FROM "+table)
		if err != nil {
			t.Fatalf("query %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatalf("columns of %s: %v", table, err)
		}
		var out []string
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				t.Fatalf("scan %s: %v", table, err)
			}
			var fields []string
			for i, col := range cols {
				if col != "created_at" && col != "updated_at" {
					fields = append(fields, fmt.Sprintf("%s=%v", col, vals[i]))
				}
			}
			out = append(out, strings.Join(fields, " "))
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows of %s: %v", table, err)
		}
		rows.Close()
		slices.Sort(out)
		fmt.Fprintf(&b, "%s:\n  %s\n", table, strings.Join(out, "\n  "))
	}
	return b.String()
}

// assertPayeeWrite checks the message of a save. A refused save must return an
// errMsg and leave every table as before. A save that went through must leave
// the payee on file once, named by a row or a schedule.
func assertPayeeWrite(t *testing.T, database *db.DB, msg tea.Msg, refused bool, before, payeeName string) {
	t.Helper()
	if refused {
		if _, ok := msg.(errMsg); !ok {
			t.Fatalf("save msg = %T (%v), want errMsg", msg, msg)
		}
		if after := payeeWriteRows(t, database); after != before {
			t.Fatalf("a refused save changed the file:\nbefore:\n%s\nafter:\n%s", before, after)
		}
		return
	}
	if e, ok := msg.(errMsg); ok {
		t.Fatalf("save failed: %v", e.err)
	}
	var n int
	if err := database.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM payees WHERE name = ?`, payeeName).Scan(&n); err != nil {
		t.Fatalf("count payees: %v", err)
	}
	if n != 1 {
		t.Fatalf("payees named %q: got %d, want 1", payeeName, n)
	}
	q := `SELECT (SELECT count(*) FROM transactions t JOIN payees p ON p.id = t.payee_id WHERE p.name = ?)
	           + (SELECT count(*) FROM scheduled_transactions s JOIN payees p ON p.id = s.payee_id WHERE p.name = ?)`
	if err := database.Conn().QueryRowContext(t.Context(), q, payeeName, payeeName).Scan(&n); err != nil {
		t.Fatalf("count rows that name the payee: %v", err)
	}
	if n == 0 {
		t.Fatalf("no row or schedule names the payee %q", payeeName)
	}
}

// payeeWriteTxnDialog is a New or Edit Transaction dialog for the plain row,
// with the payee and the split box as given.
func (e *payeeWriteEnv) payeeWriteTxnDialog(payeeName string, split bool, edit bool) {
	d := dialog.NewDialog("Transaction")
	d.AddDateField("Date", "03/15/2024")
	d.AddTextField("Payee", payeeName, "", 0)
	d.AddComboField("Category", []string{"(None)", "Groceries"}, 1)
	d.AddTextField("Amount", "-12.00", "", 12)
	d.AddTextField("Memo", "", "", 0)
	d.AddRadioField("Status", []string{"Pending", "Cleared"}, 0)
	d.AddCheckboxField("Split transaction", split)
	d.SetVisible(true)
	data := &transactionDialogData{
		categories: []*category.Category{e.salary, e.groceries},
		accounts:   []*account.Account{e.checking},
		payeeMap:   map[string]*payee.Payee{},
	}
	if edit {
		existing := *e.row
		data.mode = transactionDialogModeEdit
		data.existing = &existing
	}
	e.a.txn = txnSurface{dlg: d, data: data,
		categoryIDs: []types.ID{types.NilID, e.groceries.ID}}
}

// TestNewPayee_RefusedSaveLeavesNoPayee drives each TUI save that takes a payee
// by name (the transaction dialog, new and edit; the split editor, new and
// edit; the schedule dialog, single-line new and edit, and multi-line new; the
// paycheck wizard) with a payee that is not on file. A save that the service
// refuses (the account was closed after the dialog opened) must leave the file
// as it was: before, the payee was created first, in a transaction of its
// own, and stayed. A save that goes through creates the payee once and gives
// it to what it writes.
func TestNewPayee_RefusedSaveLeavesNoPayee(t *testing.T) {
	type surface struct {
		name string
		// save opens the surface on e, fills it with payeeName, and returns
		// the command of its save. A save that is to be refused finds
		// Checking closed in the file, unless ownRefusal: then save makes the
		// refusal itself.
		save       func(t *testing.T, e *payeeWriteEnv, payeeName string, refused bool) tea.Cmd
		ownRefusal bool
	}
	surfaces := []surface{
		{name: "transaction new", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			e.payeeWriteTxnDialog(payeeName, false, false)
			_, cmd := e.a.submitTransactionDialog()
			return cmd
		}},
		{name: "transaction edit", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			e.payeeWriteTxnDialog(payeeName, false, true)
			_, cmd := e.a.submitTransactionDialog()
			return cmd
		}},
		{name: "split new", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			e.payeeWriteTxnDialog(payeeName, true, false)
			return e.payeeWriteSplitSave(t)
		}},
		{name: "split edit", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			e.payeeWriteTxnDialog(payeeName, true, true)
			return e.payeeWriteSplitSave(t)
		}},
		{name: "schedule new", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			e.payeeWriteSchedDialog(t, payeeName, false, false)
			_, cmd := e.a.submitScheduledDialog()
			return cmd
		}},
		{name: "schedule edit", ownRefusal: true, save: func(t *testing.T, e *payeeWriteEnv, payeeName string, refused bool) tea.Cmd {
			e.payeeWriteSchedDialog(t, payeeName, false, true)
			if refused {
				// scheduled.Service.Update lets a schedule stay on its own
				// closed account, but it refuses a fixed amount of $0, which
				// can never post (checkPostable).
				e.a.sched.dlg.Fields()[3].Value = "0.00"
			}
			_, cmd := e.a.submitScheduledDialog()
			return cmd
		}},
		{name: "multi-line schedule new", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			e.payeeWriteSchedDialog(t, payeeName, true, false)
			if _, cmd := e.a.submitScheduledDialog(); cmd != nil || e.a.split.editor == nil {
				t.Fatal("the Split box did not open the split editor")
			}
			sd := e.a.split.editor
			sd.rows[0].categoryIndex = slices.Index(sd.categoryIDs, e.salary.ID)
			sd.rows[0].amountField.Value = "1000.00"
			sd.addRow()
			sd.rows[1].categoryIndex = slices.Index(sd.categoryIDs, e.groceries.ID)
			sd.rows[1].amountField.Value = "-100.00"
			_, cmd := e.a.submitScheduledSplitDialog()
			return cmd
		}},
		{name: "paycheck new", save: func(t *testing.T, e *payeeWriteEnv, payeeName string, _ bool) tea.Cmd {
			options, ids := buildCategoryOptions([]*category.Category{e.salary, e.groceries})
			e.a.paycheck.wizard = NewPaycheckWizard(options, ids, []*account.Account{e.checking})
			w := e.a.paycheck.wizard
			w.Employer().Value = payeeName
			w.NextPayday().Value = "05/15/2024"
			w.DepositAccount().SelectedIndex = indexOf(w.DepositAccount().Options, "Checking")
			gross := w.AddRow(PaycheckPreTax)
			gross.SetCategoryIndex(slices.Index(ids, e.salary.ID))
			gross.AmountField().Value = "1000"
			cost := w.AddRow(PaycheckPostTax)
			cost.SetCategoryIndex(slices.Index(ids, e.groceries.ID))
			cost.AmountField().Value = "-100"
			_, cmd := e.a.paycheckWizardAction(dialog.DialogActionSubmit)
			if cmd == nil {
				t.Fatalf("the paycheck wizard did not save: %q", w.errorMsg)
			}
			return cmd
		}},
	}
	for _, s := range surfaces {
		for _, refused := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/refused=%v", s.name, refused), func(t *testing.T) {
				e := newPayeeWriteEnv(t)
				if refused && !s.ownRefusal {
					closeInFile(t, e.database, e.checking)
				}
				before := payeeWriteRows(t, e.database)
				const payeeName = "Tailspin Toys"
				cmd := s.save(t, e, payeeName, refused)
				if cmd == nil {
					t.Fatal("the save returned no command")
				}
				assertPayeeWrite(t, e.database, savedReply(cmd()), refused, before, payeeName)
			})
		}
	}
}

// payeeWriteSplitSave opens the split editor from the transaction dialog,
// gives it two lines that add up to the row, and returns its save.
func (e *payeeWriteEnv) payeeWriteSplitSave(t *testing.T) tea.Cmd {
	t.Helper()
	if _, cmd := e.a.submitTransactionDialog(); cmd != nil || e.a.split.editor == nil {
		t.Fatal("the Split box did not open the split editor")
	}
	sd := e.a.split.editor
	sd.rows[0].categoryIndex = slices.Index(sd.categoryIDs, e.groceries.ID)
	sd.rows[0].amountField.Value = "-7.00"
	sd.addRow()
	sd.rows[1].categoryIndex = slices.Index(sd.categoryIDs, e.groceries.ID)
	sd.rows[1].amountField.Value = "-5.00"
	_, cmd := e.a.splitDialogAction(dialog.DialogActionSubmit)
	return cmd
}

// payeeWriteSchedDialog is a New or Edit Scheduled Transaction dialog on
// Checking, with the Split box as given.
func (e *payeeWriteEnv) payeeWriteSchedDialog(t *testing.T, payeeName string, split, edit bool) {
	t.Helper()
	options, ids := buildCategoryOptions([]*category.Category{e.salary, e.groceries})
	amount := "-50.00"
	if split {
		amount = "900.00"
	}
	d := buildSchedDialogWithSplitToggle(t, amount, "03/01/2024", split, "Checking", options)
	d.Fields()[1].Value = payeeName
	data := &scheduledDialogData{mode: scheduledDialogModeNew, accounts: []*account.Account{e.checking}}
	if edit {
		data.mode = scheduledDialogModeEdit
		data.scheduled = e.sched.Clone()
	}
	e.a.sched = schedSurface{dlg: d, data: data,
		accountIDs: []types.ID{e.checking.ID}, categoryIDs: ids, categoryOptions: options}
}

// TestNewSplitTransaction_Saves: a new transaction with the Split box saves
// with its lines. The editor builds its lines before the row exists, and the
// create path gave them no transaction ID, so CreateWithSplits refused every
// new split transaction ("transaction_id: is required"); only an edit
// stamped the lines.
func TestNewSplitTransaction_Saves(t *testing.T) {
	e := newPayeeWriteEnv(t)
	e.payeeWriteTxnDialog("", true, false)
	msg := savedReply(e.payeeWriteSplitSave(t)())
	saved, ok := msg.(splitDialogSavedMsg)
	if !ok {
		t.Fatalf("save msg = %T (%v), want splitDialogSavedMsg", msg, msg)
	}
	splits, err := e.svc.Transaction.GetSplits(t.Context(), saved.savedID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	if len(splits) != 2 {
		t.Fatalf("lines of the new split transaction: got %d, want 2", len(splits))
	}
	for _, sp := range splits {
		if sp.TransactionID != saved.savedID {
			t.Errorf("line %s names row %s, want %s", sp.ID, sp.TransactionID, saved.savedID)
		}
	}
}

// TestNewPayee_LoanWizardRefusedSaveLeavesNoNames: the loan wizard creates the
// payee and the default Loan:Interest and Loan:Principal categories that a
// loan needs, and the edit creates a default category that it needs. A save
// that is then refused (the funding account was closed after the wizard
// opened; an edit gives the loan account the name of another account) must
// leave the file as it was: before, the payee and the categories were created
// first, each in a transaction of its own, and stayed.
func TestNewPayee_LoanWizardRefusedSaveLeavesNoNames(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("create/refused=%v", refused), func(t *testing.T) {
			env := newLoanWizardEnv(t)
			env.set(loanFieldName, "Mortgage")
			env.set(loanFieldCurrentBalance, "380000")
			env.set(loanFieldAPR, "6.5")
			env.set(loanFieldPayment, "2401.86")
			env.set(loanFieldNextPaymentDate, loanFirstPayment(1))
			env.selectOption(t, loanFieldFromAccount, "Checking")
			env.set(loanFieldPayee, "Fabrikam Mortgage")
			if refused {
				closeInFile(t, env.database, env.funding)
			}
			before := payeeWriteRows(t, env.database)
			msg := env.submit(t)
			assertPayeeWrite(t, env.database, msg, refused, before, "Fabrikam Mortgage")
			if !refused {
				for _, name := range []string{category.LoanInterestChildName, category.LoanPrincipalChildName} {
					var n int
					if err := env.database.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM categories WHERE name = ?`, name).Scan(&n); err != nil || n != 1 {
						t.Errorf("category %q: got %d (%v), want 1", name, n, err)
					}
				}
			}
		})
		t.Run(fmt.Sprintf("edit/refused=%v", refused), func(t *testing.T) {
			env := newLoanWizardEnv(t)
			loanAcct := env.seedLoanAccount(t, "Mortgage", "380000", "6.5")
			own := category.NewCategory("Bank Interest", category.TypeExpense)
			if err := env.categorySvc.Create(t.Context(), own); err != nil {
				t.Fatalf("create category: %v", err)
			}
			st := env.seedLoanShapedSchedule(t, loanAcct, "380000", "6.5", "2401.86", own.ID, types.NewDate(2026, time.August, 1))
			accounts, _ := env.accountSvc.List(t.Context(), true)
			cats, _ := env.categorySvc.List(t.Context())
			owed, _ := env.accountSvc.BalanceAsOf(t.Context(), loanAcct.ID, st.NextDate)
			env.app.loan = newLoanSurface(buildEditLoanWizard(accounts, cats, st, owed.Neg()))
			// The default interest category is not on file: the save makes it.
			env.selectOption(t, loanFieldInterestCategory, loanInterestDefaultDisplay)
			if refused {
				env.set(loanFieldName, "Checking")
			}
			before := payeeWriteRows(t, env.database)
			msg := env.submit(t)
			if refused {
				if _, ok := msg.(errMsg); !ok {
					t.Fatalf("save msg = %T (%v), want errMsg", msg, msg)
				}
				if after := payeeWriteRows(t, env.database); after != before {
					t.Fatalf("a refused edit changed the file:\nbefore:\n%s\nafter:\n%s", before, after)
				}
				return
			}
			if _, ok := msg.(loanWizardSavedMsg); !ok {
				t.Fatalf("save msg = %T (%v), want loanWizardSavedMsg", msg, msg)
			}
			var n int
			if err := env.database.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM categories WHERE name = ?`, category.LoanInterestChildName).Scan(&n); err != nil || n != 1 {
				t.Fatalf("category %q after the edit: got %d (%v), want 1", category.LoanInterestChildName, n, err)
			}
		})
	}
}

// TestNewPayee_SchedulePreviewRefusedPostLeavesNoPayee: the post preview
// creates a payee that the user typed and that is not on file. A post that is
// then refused (the funding account was closed after the preview opened) must
// leave the file as it was.
func TestNewPayee_SchedulePreviewRefusedPostLeavesNoPayee(t *testing.T) {
	for _, refused := range []bool{false, true} {
		t.Run(fmt.Sprintf("refused=%v", refused), func(t *testing.T) {
			env := newLoanPreviewEnv(t, "250000.00", "6.5", "1580.17", types.NewDate(2024, time.July, 1))
			env.openPreview(t)
			header := env.app.schedPreviewDialog.HeaderDialog()
			header.Fields()[previewFieldPayee].Value = "Contoso Servicing"
			if refused {
				closeInFile(t, env.database, env.funding)
			}
			before := payeeWriteRows(t, env.database)
			_, cmd := env.app.submitSchedulePreviewDialog()
			if cmd == nil {
				t.Fatal("the post returned no command")
			}
			assertPayeeWrite(t, env.database, savedReply(cmd()), refused, before, "Contoso Servicing")
		})
	}
}

// TestWithNewPayee_NilGuards: withNewPayee with a nil command, or with a nil
// setter and a payee name to set, gives a save whose Execute returns an error
// and writes nothing; it used to panic in the undo manager or in the
// transaction. The undo manager does not keep the refused save.
func TestWithNewPayee_NilGuards(t *testing.T) {
	for _, tc := range []struct {
		name, payee, want string
		set               bool
		cmd               bool
	}{
		{"nil command, no payee", "", "nil command", true, false},
		{"nil command, a payee", "Tailspin Toys", "nil command", true, false},
		{"nil setter", "Tailspin Toys", "nil payee setter", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newPayeeWriteEnv(t)
			before := payeeWriteRows(t, e.database)
			txn := transaction.NewTransaction(e.checking.ID, types.NewDate(2024, time.March, 2), types.MustNewMoney("-3"))
			var cmd undo.Joinable
			if tc.cmd {
				cmd = undo.NewCreateTransactionCommand(e.svc.Transaction, txn)
			}
			var set func(types.ID)
			if tc.set {
				set = txn.SetPayee
			}
			err := e.a.undoManager.Execute(t.Context(), withNewPayee(e.database, e.svc.Payee, tc.payee, set, cmd))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Execute() = %v, want an error with %q", err, tc.want)
			}
			if after := payeeWriteRows(t, e.database); after != before {
				t.Fatalf("a refused save changed the file:\n%s", after)
			}
			if e.a.undoManager.CanUndo() {
				t.Fatal("the refused save is on the undo stack")
			}
		})
	}
}

// TestWithNewPayee_TooLongNameRefusesTheSave: a payee name that is too long
// refuses the save, with the reason, and leaves the file as it was.
func TestWithNewPayee_TooLongNameRefusesTheSave(t *testing.T) {
	e := newPayeeWriteEnv(t)
	before := payeeWriteRows(t, e.database)
	txn := transaction.NewTransaction(e.checking.ID, types.NewDate(2024, time.March, 2), types.MustNewMoney("-3"))
	name := strings.Repeat("x", payee.MaxNameLength+1)
	err := e.a.undoManager.Execute(t.Context(), withNewPayee(e.database, e.svc.Payee, name, txn.SetPayee,
		undo.NewCreateTransactionCommand(e.svc.Transaction, txn)))
	if err == nil || !strings.Contains(err.Error(), "name: must be at most 255 characters") {
		t.Fatalf("Execute() = %v, want the length refusal", err)
	}
	if after := payeeWriteRows(t, e.database); after != before {
		t.Fatalf("a refused save changed the file:\n%s", after)
	}
	if e.a.undoManager.CanUndo() {
		t.Fatal("the refused save is on the undo stack")
	}
}
