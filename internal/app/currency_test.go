package app

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// The tests in this file check HIGH-05: a transfer writes one amount on both
// sides, so every kind of transfer joins two accounts of one currency. They
// walk each write path with each pair of currencies, and each kind of link
// with each side of it, rather than sampling, so each property holds for the
// whole space. The cases of a test share one database; each case gets its own
// accounts.

var (
	curOpen = types.NewDate(2024, time.January, 1)
	curDate = types.NewDate(2024, time.June, 15)
)

// currencyEnv is the service graph and its database, with a counter that
// keeps the names of accounts and securities unique.
type currencyEnv struct {
	svc *Services
	db  *db.DB
	n   int
	// groceries is a plain expense category for the categorized split lines.
	groceries *category.Category
}

func newCurrencyEnv(t *testing.T) *currencyEnv {
	t.Helper()
	database := createTestDB(t)
	e := &currencyEnv{svc: NewServices(database), db: database}
	e.groceries = category.NewCategory("Groceries", category.TypeExpense)
	if err := e.svc.Category.Create(t.Context(), e.groceries); err != nil {
		t.Fatalf("setup: create category: %v", err)
	}
	return e
}

// account creates an open account of typ in currency. An investment account
// gets a deposit, so it has cash to send.
func (e *currencyEnv) account(t *testing.T, typ account.Type, currency string) *account.Account {
	t.Helper()
	e.n++
	opening := types.MustNewMoney("1000.00")
	if typ.IsInvestmentType() {
		opening = types.ZeroMoney
	}
	a := account.NewAccount(fmt.Sprintf("%s %d", typ, e.n), typ, currency, opening, curOpen)
	if err := e.svc.Account.Create(t.Context(), a); err != nil {
		t.Fatalf("setup: create account: %v", err)
	}
	if typ.IsInvestmentType() {
		if _, err := e.svc.Investment.Deposit(t.Context(), a.ID, curOpen, types.MustNewMoney("1000.00"), "funding"); err != nil {
			t.Fatalf("setup: deposit: %v", err)
		}
	}
	return a
}

// forceCurrency writes a new currency straight through the repository, past
// the service's currency-change check. It makes the state that a file saved
// before HIGH-05 can hold: a transfer between two currencies.
func (e *currencyEnv) forceCurrency(t *testing.T, a *account.Account, currency string) {
	t.Helper()
	a.Currency = currency
	if err := account.NewRepository(e.db).Update(t.Context(), a); err != nil {
		t.Fatalf("setup: force currency: %v", err)
	}
}

// boughtShares gives a an average-cost holding of 10 shares of a new
// security, and returns the security.
func (e *currencyEnv) boughtShares(t *testing.T, a *account.Account) *security.Security {
	t.Helper()
	e.n++
	sec := security.NewSecurity(fmt.Sprintf("FAB%d", e.n), fmt.Sprintf("Fabrikam %d", e.n), security.TypeStock)
	if err := e.svc.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("setup: create security: %v", err)
	}
	total := types.MustNewMoney("500.00")
	if _, err := e.svc.Investment.Buy(t.Context(), a.ID, sec.ID, curDate, types.MustNewQuantity("10"), &total, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("setup: buy: %v", err)
	}
	return sec
}

// lineSplits is a split set of -100 for the row parentID: a categorized line
// of -60 and a transfer line of -40 to target.
func (e *currencyEnv) lineSplits(parentID, target types.ID) []*transaction.Split {
	return []*transaction.Split{
		transaction.NewSplit(parentID, e.groceries.ID, types.MustNewMoney("-60.00")),
		{
			BaseModel:         types.NewBaseModel(),
			TransactionID:     parentID,
			Amount:            types.MustNewMoney("-40.00"),
			TransferAccountID: types.NullableID{ID: target, Valid: true},
		},
	}
}

// splitParent writes a -100 row in from whose splits have a transfer line of
// -40 to to, and returns the row and its splits.
func (e *currencyEnv) splitParent(t *testing.T, from, to *account.Account) (*transaction.Transaction, []*transaction.Split) {
	t.Helper()
	parent := transaction.NewTransaction(from.ID, curDate, types.MustNewMoney("-100.00"))
	splits := e.lineSplits(parent.ID, to.ID)
	if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, splits); err != nil {
		t.Fatalf("setup: create split transaction: %v", err)
	}
	return parent, splits
}

// transferSchedule is a monthly -50 transfer schedule from from to to, due
// on curDate.
func transferSchedule(from, to *account.Account) *scheduled.Transaction {
	st := scheduled.NewTransactionWithAmount(from.ID, scheduled.FrequencyMonthly, curDate, types.MustNewMoney("-50.00"))
	st.SetTransfer(to.ID)
	return st
}

// lineSchedule is a monthly -100 schedule in from with a transfer line of -40
// to to.
func (e *currencyEnv) lineSchedule(from, to *account.Account) *scheduled.Transaction {
	st := scheduled.NewTransactionWithAmount(from.ID, scheduled.FrequencyMonthly, curDate, types.MustNewMoney("-100.00"))
	st.Splits = scheduled.SplitCollection{
		scheduled.NewCategorizedSplit(st.ID, e.groceries.ID, types.MustNewMoney("-60.00")),
		scheduled.NewTransferSplit(st.ID, to.ID, types.MustNewMoney("-40.00")),
	}
	return st
}

// tablesState renders every row of each table that a transfer write or an
// account edit can touch, so a test can tell whether a refused write wrote
// anything.
func tablesState(t *testing.T, database *db.DB) string {
	t.Helper()
	return renderTables(t, database, "*")
}

// tablesStateNoTimes is tablesState without the created_at and updated_at
// columns. An undo writes a row back with new times (an older behavior that
// HIGH-05 does not change), so an undo is compared on everything else.
func tablesStateNoTimes(t *testing.T, database *db.DB) string {
	t.Helper()
	return renderTables(t, database, "COLUMNS(lambda c: c NOT IN ('created_at', 'updated_at'))")
}

// tablesStateNoIDs is tablesStateNoTimes without the id column. The undo of a
// void, and of an edit that drops a transfer line, makes the line's
// counterpart again under a new row ID (an older behavior that HIGH-05 does
// not change; see MED-15), so such an undo is compared on everything else.
func tablesStateNoIDs(t *testing.T, database *db.DB) string {
	t.Helper()
	return renderTables(t, database, "COLUMNS(lambda c: c NOT IN ('id', 'created_at', 'updated_at'))")
}

func renderTables(t *testing.T, database *db.DB, columns string) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{
		"accounts", "transactions", "transaction_splits", "investment_transactions",
		"investment_lots", "investment_positions", "scheduled_transactions",
		"scheduled_split_items", "security_prices",
	} {
		var rows string
		q := fmt.Sprintf(`SELECT COALESCE(string_agg(CAST(x AS VARCHAR), ' | ' ORDER BY CAST(x AS VARCHAR)), '')
			FROM (SELECT %s FROM %s) x`, columns, table)
		if err := database.Conn().QueryRowContext(t.Context(), q).Scan(&rows); err != nil {
			t.Fatalf("read %s: %v", table, err)
		}
		fmt.Fprintf(&b, "%s: %s\n", table, rows)
	}
	return b.String()
}

// stateDiff lists the rows that are in only one of two tablesState results,
// so a failure shows what changed, not two whole dumps.
func stateDiff(before, after string) string {
	rowsOf := func(state string) map[string]bool {
		rows := make(map[string]bool)
		for line := range strings.SplitSeq(state, "\n") {
			table, list, _ := strings.Cut(line, ": ")
			for row := range strings.SplitSeq(list, " | ") {
				if row != "" {
					rows[table+": "+row] = true
				}
			}
		}
		return rows
	}
	b, a := rowsOf(before), rowsOf(after)
	var out strings.Builder
	for row := range b {
		if !a[row] {
			fmt.Fprintf(&out, "\n- %s", row)
		}
	}
	for row := range a {
		if !b[row] {
			fmt.Fprintf(&out, "\n+ %s", row)
		}
	}
	return out.String()
}

// currencyPairs is the space of (From, To) currencies. Codes that differ only
// in case are one currency: validation accepts "usd".
var currencyPairs = []struct{ from, to string }{
	{"USD", "USD"},
	{"EUR", "EUR"},
	{"usd", "USD"},
	{"USD", "EUR"},
	{"EUR", "JPY"},
	{"GBP", "usd"},
}

// TestTransferCurrency_EveryWritePath_Property checks that each write that
// makes a transfer between two accounts, through any service, succeeds when
// the accounts keep one currency, and otherwise is refused with
// *account.CurrencyMismatchError, which names the From side first, and writes
// nothing.
func TestTransferCurrency_EveryWritePath_Property(t *testing.T) {
	type write struct {
		name     string
		from, to account.Type
		// prepare writes what the write needs (no transfer between the two
		// accounts) and returns the write.
		prepare func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error
	}
	create := func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
		return func() error {
			_, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
				FromAccountID: from.ID, ToAccountID: to.ID, Date: curDate,
				Amount: types.MustNewMoney("25.00"), Memo: "move",
			})
			return err
		}
	}
	writes := []write{
		{"transfer bank to bank", account.TypeChecking, account.TypeSavings, create},
		{"transfer bank to investment", account.TypeChecking, account.TypeInvestment, create},
		{"transfer investment to bank", account.TypeInvestment, account.TypeChecking, create},
		{"transfer investment to investment", account.TypeInvestment, account.TypeHSAInvestment, create},
		{"replace a withdrawal with a transfer", account.TypeInvestment, account.TypeChecking,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				wd, err := e.svc.Investment.Withdrawal(t.Context(), from.ID, curDate, types.MustNewMoney("40.00"), "out")
				if err != nil {
					t.Fatalf("setup: withdrawal: %v", err)
				}
				return func() error {
					_, err := e.svc.Transfer.ReplaceWithTransfer(t.Context(), wd.ID, transfer.Spec{
						FromAccountID: from.ID, ToAccountID: to.ID, Date: curDate,
						Amount: types.MustNewMoney("40.00"),
					})
					return err
				}
			}},
		{"link two rows", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				out := transaction.NewTransaction(from.ID, curDate, types.MustNewMoney("-30.00"))
				in := transaction.NewTransaction(to.ID, curDate, types.MustNewMoney("30.00"))
				for _, row := range []*transaction.Transaction{out, in} {
					if err := e.svc.Transaction.Create(t.Context(), row); err != nil {
						t.Fatalf("setup: create row: %v", err)
					}
				}
				return func() error {
					_, err := e.svc.Transfer.LinkExisting(t.Context(), out.ID, in.ID)
					return err
				}
			}},
		{"split line to a bank account", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				return func() error {
					parent := transaction.NewTransaction(from.ID, curDate, types.MustNewMoney("-100.00"))
					return e.svc.Transaction.CreateWithSplits(t.Context(), parent, e.lineSplits(parent.ID, to.ID))
				}
			}},
		{"split line to an investment account", account.TypeChecking, account.TypeInvestment,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				return func() error {
					parent := transaction.NewTransaction(from.ID, curDate, types.MustNewMoney("-100.00"))
					return e.svc.Transaction.CreateWithSplits(t.Context(), parent, e.lineSplits(parent.ID, to.ID))
				}
			}},
		{"split line added by an edit", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				parent := transaction.NewTransaction(from.ID, curDate, types.MustNewMoney("-100.00"))
				plain := []*transaction.Split{
					transaction.NewSplit(parent.ID, e.groceries.ID, types.MustNewMoney("-60.00")),
					transaction.NewSplit(parent.ID, e.groceries.ID, types.MustNewMoney("-40.00")),
				}
				if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, plain); err != nil {
					t.Fatalf("setup: create split transaction: %v", err)
				}
				return func() error {
					return e.svc.Transaction.ReplaceSplits(t.Context(), parent.ID, e.lineSplits(parent.ID, to.ID))
				}
			}},
		{"share transfer", account.TypeInvestment, account.TypeInvestment,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				sec := e.boughtShares(t, from)
				return func() error {
					_, err := e.svc.Investment.TransferShares(t.Context(), from.ID, to.ID, sec.ID, curDate, types.MustNewQuantity("4"), "", nil)
					return err
				}
			}},
		{"share transfer edited to another account", account.TypeInvestment, account.TypeInvestment,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				// The first transfer goes to an account of from's currency; the
				// edit moves it to to.
				first := e.account(t, account.TypeInvestment, from.Currency)
				sec := e.boughtShares(t, from)
				res, err := e.svc.Investment.TransferShares(t.Context(), from.ID, first.ID, sec.ID, curDate, types.MustNewQuantity("4"), "", nil)
				if err != nil {
					t.Fatalf("setup: share transfer: %v", err)
				}
				return func() error {
					_, err := e.svc.InvestmentEdit.UpdateTransferShares(t.Context(), res.SourceTransaction.ID,
						from.ID, to.ID, curDate, sec.ID, types.MustNewQuantity("4"), "", nil)
					return err
				}
			}},
		{"scheduled transfer", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				return func() error { return e.svc.Scheduled.Create(t.Context(), transferSchedule(from, to)) }
			}},
		{"scheduled split line", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				return func() error { return e.svc.Scheduled.Create(t.Context(), e.lineSchedule(from, to)) }
			}},
		{"schedule edited into a transfer", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, from, to *account.Account) func() error {
				st := scheduled.NewTransactionWithAmount(from.ID, scheduled.FrequencyMonthly, curDate, types.MustNewMoney("-50.00"))
				if err := e.svc.Scheduled.Create(t.Context(), st); err != nil {
					t.Fatalf("setup: create schedule: %v", err)
				}
				return func() error {
					st.SetTransfer(to.ID)
					return e.svc.Scheduled.Update(t.Context(), st)
				}
			}},
	}

	e := newCurrencyEnv(t)
	for _, w := range writes {
		for _, pair := range currencyPairs {
			t.Run(w.name+"/"+pair.from+"-"+pair.to, func(t *testing.T) {
				from := e.account(t, w.from, pair.from)
				to := e.account(t, w.to, pair.to)
				run := w.prepare(t, e, from, to)
				before := tablesState(t, e.db)

				err := run()

				if strings.EqualFold(pair.from, pair.to) {
					if err != nil {
						t.Fatalf("error = %v, want nil: both accounts keep one currency", err)
					}
					return
				}
				mm, ok := errors.AsType[*account.CurrencyMismatchError](err)
				if !ok {
					t.Fatalf("error = %T (%v), want *account.CurrencyMismatchError", err, err)
				}
				if mm.FromCurrency != pair.from || mm.ToCurrency != pair.to {
					t.Errorf("error names %s -> %s, want %s -> %s", mm.FromCurrency, mm.ToCurrency, pair.from, pair.to)
				}
				if after := tablesState(t, e.db); after != before {
					t.Errorf("a refused write changed the tables:%s", stateDiff(before, after))
				}
			})
		}
	}
}

// TestCurrencyChange_Property checks that a change of an account's currency
// is refused with *account.CurrencyChangeError, and writes nothing, while a
// transfer or a schedule of one joins the account to an account in another
// currency. It walks each kind of link, and changes each side of it: the
// error names the other side. A change of case only is not a change, and a
// change to the currency that the partner already keeps is allowed (it is how
// a transfer saved between two currencies is made right).
func TestCurrencyChange_Property(t *testing.T) {
	type link struct {
		name string
		a, b account.Type
		// join links a and b, which keep one currency; nil links nothing.
		join func(t *testing.T, e *currencyEnv, a, b *account.Account)
	}
	transferOf := func(t *testing.T, e *currencyEnv, a, b *account.Account) *transfer.Result {
		res, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
			FromAccountID: a.ID, ToAccountID: b.ID, Date: curDate, Amount: types.MustNewMoney("25.00"),
		})
		if err != nil {
			t.Fatalf("setup: transfer: %v", err)
		}
		return res
	}
	join := func(t *testing.T, e *currencyEnv, a, b *account.Account) { transferOf(t, e, a, b) }
	links := []link{
		{"no link", account.TypeChecking, account.TypeSavings, nil},
		{"bank transfer", account.TypeChecking, account.TypeSavings, join},
		{"void bank transfer", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, a, b *account.Account) {
				if _, err := e.svc.Transfer.Void(t.Context(), transferOf(t, e, a, b).TransferID); err != nil {
					t.Fatalf("setup: void: %v", err)
				}
			}},
		{"bank to investment transfer", account.TypeChecking, account.TypeInvestment, join},
		{"investment to investment transfer", account.TypeInvestment, account.TypeInvestment, join},
		{"split line to a bank account", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, a, b *account.Account) { e.splitParent(t, a, b) }},
		{"split line to an investment account", account.TypeChecking, account.TypeInvestment,
			func(t *testing.T, e *currencyEnv, a, b *account.Account) { e.splitParent(t, a, b) }},
		{"share transfer", account.TypeInvestment, account.TypeInvestment,
			func(t *testing.T, e *currencyEnv, a, b *account.Account) {
				sec := e.boughtShares(t, a)
				if _, err := e.svc.Investment.TransferShares(t.Context(), a.ID, b.ID, sec.ID, curDate, types.MustNewQuantity("4"), "", nil); err != nil {
					t.Fatalf("setup: share transfer: %v", err)
				}
			}},
		{"scheduled transfer", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, a, b *account.Account) {
				if err := e.svc.Scheduled.Create(t.Context(), transferSchedule(a, b)); err != nil {
					t.Fatalf("setup: schedule: %v", err)
				}
			}},
		{"scheduled split line", account.TypeChecking, account.TypeSavings,
			func(t *testing.T, e *currencyEnv, a, b *account.Account) {
				if err := e.svc.Scheduled.Create(t.Context(), e.lineSchedule(a, b)); err != nil {
					t.Fatalf("setup: schedule: %v", err)
				}
			}},
	}

	e := newCurrencyEnv(t)
	for _, l := range links {
		for _, side := range []string{"a", "b"} {
			t.Run(l.name+"/change "+side, func(t *testing.T) {
				a := e.account(t, l.a, "USD")
				b := e.account(t, l.b, "USD")
				if l.join != nil {
					l.join(t, e, a, b)
				}
				changed, partner := a, b
				if side == "b" {
					changed, partner = b, a
				}
				update := func(currency string) error {
					edited := *changed
					edited.Currency = currency
					return e.svc.Account.Update(t.Context(), &edited)
				}

				before := tablesState(t, e.db)
				err := update("EUR")
				if l.join == nil {
					if err != nil {
						t.Fatalf("Update to EUR error = %v, want nil: the account has no transfer", err)
					}
					return
				}
				ce, ok := errors.AsType[*account.CurrencyChangeError](err)
				if !ok {
					t.Fatalf("Update to EUR error = %T (%v), want *account.CurrencyChangeError", err, err)
				}
				if ce.Account != changed.Name || ce.Partner != partner.Name || ce.PartnerCurrency != "USD" || ce.To != "EUR" {
					t.Errorf("error = %+v, want %s to EUR refused for partner %s (USD)", ce, changed.Name, partner.Name)
				}
				if after := tablesState(t, e.db); after != before {
					t.Errorf("a refused Update changed the tables:%s", stateDiff(before, after))
				}

				if err := update("usd"); err != nil {
					t.Errorf("Update to usd error = %v, want nil: a change of case is not a change", err)
				}

				// A partner that already keeps EUR (a file saved before
				// HIGH-05) makes the change to EUR the right one.
				e.forceCurrency(t, partner, "EUR")
				if err := update("EUR"); err != nil {
					t.Errorf("Update to EUR with a EUR partner error = %v, want nil", err)
				}
			})
		}
	}
}

// TestChangeAccountType_RefusesCurrencyChange checks the other door that
// writes an account's currency: the edit that moves an investment account to
// the register. A currency change that would leave a transfer between two
// currencies is refused, and nothing moves.
func TestChangeAccountType_RefusesCurrencyChange(t *testing.T) {
	e := newCurrencyEnv(t)
	inv := e.account(t, account.TypeInvestment, "USD")
	bank := e.account(t, account.TypeChecking, "USD")
	if _, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: inv.ID, ToAccountID: bank.ID, Date: curDate, Amount: types.MustNewMoney("25.00"),
	}); err != nil {
		t.Fatalf("setup: transfer: %v", err)
	}
	plan, err := e.svc.Transfer.PlanAccountTypeChange(t.Context(), inv.ID, account.TypeSavings)
	if err != nil {
		t.Fatalf("PlanAccountTypeChange: %v", err)
	}
	edited := *inv
	edited.Type = account.TypeSavings
	edited.Currency = "EUR"
	before := tablesState(t, e.db)

	err = e.svc.Transfer.ChangeAccountType(t.Context(), plan, &edited)

	if _, ok := errors.AsType[*account.CurrencyChangeError](err); !ok {
		t.Fatalf("ChangeAccountType error = %T (%v), want *account.CurrencyChangeError", err, err)
	}
	if after := tablesState(t, e.db); after != before {
		t.Errorf("a refused ChangeAccountType changed the tables:%s", stateDiff(before, after))
	}

	edited.Currency = "USD"
	if err := e.svc.Transfer.ChangeAccountType(t.Context(), plan, &edited); err != nil {
		t.Errorf("ChangeAccountType with no currency change error = %v, want nil", err)
	}
}

// TestLegacyCrossCurrencyTransfer_Property checks a transfer between two
// currencies that a file saved before HIGH-05 can hold, in the four shapes.
// An edit is refused (it writes one amount on both legs again) and writes
// nothing. A delete is allowed, so the user can remove it, and its undo
// writes it back as it was: a refused undo stays on top of the undo stack and
// stops every undo under it.
func TestLegacyCrossCurrencyTransfer_Property(t *testing.T) {
	shapes := []struct{ from, to account.Type }{
		{account.TypeChecking, account.TypeSavings},
		{account.TypeChecking, account.TypeInvestment},
		{account.TypeInvestment, account.TypeChecking},
		{account.TypeInvestment, account.TypeInvestment},
	}
	e := newCurrencyEnv(t)
	for _, sh := range shapes {
		t.Run(string(sh.from)+"-"+string(sh.to), func(t *testing.T) {
			from := e.account(t, sh.from, "USD")
			to := e.account(t, sh.to, "USD")
			res, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
				FromAccountID: from.ID, ToAccountID: to.ID, Date: curDate, Amount: types.MustNewMoney("25.00"),
			})
			if err != nil {
				t.Fatalf("setup: transfer: %v", err)
			}
			e.forceCurrency(t, to, "EUR")
			saved := tablesState(t, e.db)
			savedNoTimes := tablesStateNoTimes(t, e.db)

			_, err = e.svc.Transfer.Update(t.Context(), res.TransferID, transfer.Edit{Date: curDate, Amount: types.MustNewMoney("30.00")})
			if _, ok := errors.AsType[*account.CurrencyMismatchError](err); !ok {
				t.Fatalf("Update error = %T (%v), want *account.CurrencyMismatchError", err, err)
			}
			if after := tablesState(t, e.db); after != saved {
				t.Errorf("a refused Update changed the tables:%s", stateDiff(saved, after))
			}

			m := undo.NewManager()
			if err := m.Execute(t.Context(), undo.NewDeleteTransferCommand(e.svc.Transfer, res.TransferID)); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if _, err := m.Undo(t.Context()); err != nil {
				t.Fatalf("undo of the delete: %v", err)
			}
			if after := tablesStateNoTimes(t, e.db); after != savedNoTimes {
				t.Errorf("the undo did not write the transfer back as it was:%s", stateDiff(savedNoTimes, after))
			}
		})
	}
}

// TestLegacyCrossCurrencySplitLine_Property checks a split's transfer line
// between two currencies that a file saved before HIGH-05 can hold, with a
// bank and an investment target. An edit of the parent's other line keeps the
// old line, so it is allowed. Each command that removes the line (a delete, a
// void, an edit that drops the line) runs, and its undo writes the line back
// as it was: the undo puts the line back as an added line, and a refused undo
// stays on top of the undo stack and stops every undo under it. The redo then
// runs again.
func TestLegacyCrossCurrencySplitLine_Property(t *testing.T) {
	commands := []struct {
		name string
		// newCounterpartID marks the undos that make the counterpart again
		// under a new row ID (tablesStateNoIDs).
		newCounterpartID bool
		make             func(e *currencyEnv, parent *transaction.Transaction) undo.Command
	}{
		{"delete", false, func(e *currencyEnv, parent *transaction.Transaction) undo.Command {
			return undo.NewDeleteTransactionCommand(e.svc.Transaction, parent.ID)
		}},
		{"void", true, func(e *currencyEnv, parent *transaction.Transaction) undo.Command {
			return undo.NewVoidTransactionCommand(e.svc.Transaction, parent.ID)
		}},
		{"edit that drops the line", true, func(e *currencyEnv, parent *transaction.Transaction) undo.Command {
			after := *parent
			return undo.NewEditTransactionWithSplitsCommand(e.svc.Transaction, &after, []*transaction.Split{
				transaction.NewSplit(parent.ID, e.groceries.ID, types.MustNewMoney("-100.00")),
			})
		}},
	}
	e := newCurrencyEnv(t)
	for _, targetType := range []account.Type{account.TypeSavings, account.TypeInvestment} {
		for _, cmd := range commands {
			t.Run(string(targetType)+"/"+cmd.name, func(t *testing.T) {
				from := e.account(t, account.TypeChecking, "USD")
				to := e.account(t, targetType, "USD")
				parent, _ := e.splitParent(t, from, to)
				e.forceCurrency(t, to, "EUR")

				// Re-send the set with a new memo on the categorized line; the
				// transfer line keeps its transfer_id, so it is retained.
				stored, err := e.svc.Transaction.GetSplits(t.Context(), parent.ID)
				if err != nil {
					t.Fatalf("GetSplits: %v", err)
				}
				for _, sp := range stored {
					if !sp.TransferAccountID.Valid {
						sp.SetMemo("weekly shop")
					}
				}
				if err := e.svc.Transaction.ReplaceSplits(t.Context(), parent.ID, stored); err != nil {
					t.Fatalf("ReplaceSplits with the old line kept: %v", err)
				}
				state := tablesStateNoTimes
				if cmd.newCounterpartID {
					state = tablesStateNoIDs
				}
				saved := state(t, e.db)

				m := undo.NewManager()
				if err := m.Execute(t.Context(), cmd.make(e, parent)); err != nil {
					t.Fatalf("%s: %v", cmd.name, err)
				}
				if _, err := m.Undo(t.Context()); err != nil {
					t.Fatalf("undo of the %s: %v", cmd.name, err)
				}
				if after := state(t, e.db); after != saved {
					t.Errorf("the undo did not write the row back as it was:%s", stateDiff(saved, after))
				}
				if _, err := m.Redo(t.Context()); err != nil {
					t.Errorf("redo of the %s: %v", cmd.name, err)
				}
			})
		}
	}
}

// TestLegacyCrossCurrencySchedule_Property checks a schedule between two
// currencies that a file saved before HIGH-05 can hold, as a transfer and as
// a split line. Each command that changes it (a delete, a skip, an edit that
// moves it to an account of its own currency) runs, and its undo writes the
// schedule back as it was; a refused undo stays on top of the undo stack.
func TestLegacyCrossCurrencySchedule_Property(t *testing.T) {
	commands := []struct {
		name string
		make func(e *currencyEnv, st *scheduled.Transaction, fixed *account.Account) undo.Command
	}{
		{"delete", func(e *currencyEnv, st *scheduled.Transaction, _ *account.Account) undo.Command {
			return undo.NewDeleteScheduledTransactionCommand(e.svc.Scheduled, st.ID)
		}},
		{"skip", func(e *currencyEnv, st *scheduled.Transaction, _ *account.Account) undo.Command {
			return undo.NewSkipScheduledTransactionCommand(e.svc.Scheduled, st.ID)
		}},
		{"edit to a USD account", func(e *currencyEnv, st *scheduled.Transaction, fixed *account.Account) undo.Command {
			after := *st
			after.Splits = st.Splits.Clone()
			if after.IsTransfer() {
				after.SetTransfer(fixed.ID)
			}
			for _, sp := range after.Splits {
				if sp.IsTransfer() {
					sp.TransferAccountID = types.NullableID{ID: fixed.ID, Valid: true}
				}
			}
			return undo.NewEditScheduledTransactionCommand(e.svc.Scheduled, &after)
		}},
	}
	e := newCurrencyEnv(t)
	for _, shape := range []string{"transfer", "split line"} {
		for _, cmd := range commands {
			t.Run(shape+"/"+cmd.name, func(t *testing.T) {
				from := e.account(t, account.TypeChecking, "USD")
				to := e.account(t, account.TypeSavings, "USD")
				fixed := e.account(t, account.TypeSavings, "USD")
				st := transferSchedule(from, to)
				if shape == "split line" {
					st = e.lineSchedule(from, to)
				}
				if err := e.svc.Scheduled.Create(t.Context(), st); err != nil {
					t.Fatalf("setup: schedule: %v", err)
				}
				e.forceCurrency(t, to, "EUR")
				stored, err := e.svc.Scheduled.GetByID(t.Context(), st.ID)
				if err != nil {
					t.Fatalf("GetByID: %v", err)
				}
				saved := tablesStateNoTimes(t, e.db)

				m := undo.NewManager()
				if err := m.Execute(t.Context(), cmd.make(e, stored, fixed)); err != nil {
					t.Fatalf("%s: %v", cmd.name, err)
				}
				if _, err := m.Undo(t.Context()); err != nil {
					t.Fatalf("undo of the %s: %v", cmd.name, err)
				}
				if after := tablesStateNoTimes(t, e.db); after != saved {
					t.Errorf("the undo did not write the schedule back as it was:%s", stateDiff(saved, after))
				}
			})
		}
	}
}

// TestLegacyCrossCurrencyAccountEdit checks the undo of a currency change that
// makes a transfer saved between two currencies right. In a file saved before
// HIGH-05, a USD account can have a transfer with a EUR account. A change of
// the USD side to EUR is allowed; its undo writes back USD, and a refused undo
// stays on top of the undo stack. The redo makes it right again.
func TestLegacyCrossCurrencyAccountEdit(t *testing.T) {
	e := newCurrencyEnv(t)
	usd := e.account(t, account.TypeChecking, "USD")
	eur := e.account(t, account.TypeSavings, "USD")
	if _, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: usd.ID, ToAccountID: eur.ID, Date: curDate, Amount: types.MustNewMoney("25.00"),
	}); err != nil {
		t.Fatalf("setup: transfer: %v", err)
	}
	e.forceCurrency(t, eur, "EUR")

	after := *usd
	after.Currency = "EUR"
	m := undo.NewManager()
	if err := m.Execute(t.Context(), undo.NewEditAccountCommand(e.svc.Account, &after)); err != nil {
		t.Fatalf("change to EUR: %v", err)
	}
	if _, err := m.Undo(t.Context()); err != nil {
		t.Fatalf("undo of the change: %v", err)
	}
	got, err := e.svc.Account.GetByID(t.Context(), usd.ID)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if got.Currency != "USD" {
		t.Errorf("currency after the undo = %s, want USD", got.Currency)
	}
	if _, err := m.Redo(t.Context()); err != nil {
		t.Errorf("redo of the change: %v", err)
	}
}

// TestAutoPost_SkipsCrossCurrencySchedule checks that a schedule between two
// currencies that a file saved before HIGH-05 can hold is skipped with a
// reason, and does not stop the batch: each post of it is refused, and a
// refusal that is not a skip aborted every other schedule's post too. The
// schedule is not advanced, and Update refuses it.
func TestAutoPost_SkipsCrossCurrencySchedule(t *testing.T) {
	for _, shape := range []string{"transfer", "split line"} {
		t.Run(shape, func(t *testing.T) {
			e := newCurrencyEnv(t)
			from := e.account(t, account.TypeChecking, "USD")
			to := e.account(t, account.TypeSavings, "USD")
			other := e.account(t, account.TypeSavings, "USD")

			legacy := transferSchedule(from, to)
			if shape == "split line" {
				legacy = e.lineSchedule(from, to)
			}
			good := transferSchedule(from, other)
			for _, st := range []*scheduled.Transaction{legacy, good} {
				st.SetOccurrences(1)
				st.SetAutoPost(true)
				st.SetPostLeadDays(0)
				if err := e.svc.Scheduled.Create(t.Context(), st); err != nil {
					t.Fatalf("setup: schedule: %v", err)
				}
			}
			e.forceCurrency(t, to, "EUR")

			summary, err := e.svc.Scheduled.AutoPost(t.Context())
			if err != nil {
				t.Fatalf("AutoPost error = %v, want nil: the cross-currency schedule is a skip", err)
			}
			var skipped, posted bool
			for _, r := range summary.Results {
				switch r.ScheduledTransactionID {
				case legacy.ID:
					skipped = r.Skipped && r.SkipReason == "transfer between accounts in different currencies"
				case good.ID:
					posted = !r.Skipped && len(r.TransferIDs) == 1
				}
			}
			if !skipped {
				t.Errorf("the cross-currency schedule was not skipped with its reason: %+v", summary.Results)
			}
			if !posted {
				t.Errorf("the other schedule did not post: %+v", summary.Results)
			}
			rows, err := e.svc.Transaction.ListByAccount(t.Context(), to.ID)
			if err != nil {
				t.Fatalf("ListByAccount: %v", err)
			}
			if len(rows) != 0 {
				t.Errorf("the EUR account holds %d rows, want 0", len(rows))
			}
			after, err := e.svc.Scheduled.GetByID(t.Context(), legacy.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			if after.NextDate.String() != legacy.NextDate.String() {
				t.Errorf("the skipped schedule moved from %s to %s", legacy.NextDate, after.NextDate)
			}

			if _, ok := errors.AsType[*account.CurrencyMismatchError](e.svc.Scheduled.Update(t.Context(), after)); !ok {
				t.Error("Update of the cross-currency schedule was not refused with *account.CurrencyMismatchError")
			}
		})
	}
}
