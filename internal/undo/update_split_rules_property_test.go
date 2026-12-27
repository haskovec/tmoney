package undo_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestUpdate_SplitRules_Property covers HIGH-07. It gives random edits of the
// rows of a random ledger (plain rows, split parents with categorized lines
// and transfer lines to a bank account and to two investment accounts, and
// the lines' bank counterparts) to transaction.Service.Update, through an
// EditTransactionCommand on a Manager. Between the edits, target accounts
// close and open again, counterparts are reconciled and un-reconciled, and
// counterparts get dates of their own.
//
// An edit changes the amount, the date, the account, the category, the status
// or the transfer link, or more than one of them. A model of the rules gives
// the first rule that the edit breaks, and the edit must fail with that rule's
// error and write nothing. Else the row must be as the edit gives it, a date
// edit of a split parent must move each counterpart of its transfer lines to
// the new date, and no other row may change. Undo and redo cycles must then
// give the tables before and after the edit exactly: the undo gives each
// counterpart back its own date.
//
// On the old code an amount edit of a counterpart went onto the parent's line
// and left the parent's splits short of its amount, a split parent took a
// category or an amount that its lines did not add up to, it moved to another
// account away from its counterparts, a date edit of it moved no counterpart,
// and an edit set a row void or reconciled, or changed its transfer link.
func TestUpdate_SplitRules_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(30)
	if testing.Short() {
		seeds = 8
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runUpdateSplitRulesProperty(t, seed)
		})
	}
}

// updateRulesLedger is the fixture of one seed.
type updateRulesLedger struct {
	t         *testing.T
	rng       *rand.Rand
	env       *scheduledTestEnv
	invRepo   *investment.Repository
	checking  types.ID
	spare     types.ID // a second checking account, the target of a move
	savings   types.ID // a bank target of transfer lines
	brokerage types.ID // an investment target
	ira       types.ID // an investment target
	groceries types.ID
}

func runUpdateSplitRulesProperty(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6869676830370a))
	env := createScheduledTestEnv(t)
	l := &updateRulesLedger{t: t, rng: rng, env: env, invRepo: investment.NewRepository(env.database)}

	// Savings and Brokerage open ten days ago on some seeds, so a date edit
	// can move a counterpart to before its account's opening date.
	recent := types.Today().AddDays(-10)
	opening := func() types.Date {
		if rng.IntN(2) == 0 {
			return recent
		}
		return types.NewDate(2000, time.January, 1)
	}
	l.checking = l.account("Checking", account.TypeChecking, types.NewDate(2000, time.January, 1))
	l.spare = l.account("Spare", account.TypeChecking, types.NewDate(2000, time.January, 1))
	l.savings = l.account("Savings", account.TypeSavings, opening())
	l.brokerage = l.account("Brokerage", account.TypeInvestment, opening())
	l.ira = l.account("IRA", account.TypeInvestment, types.NewDate(2000, time.January, 1))
	l.groceries = createTestCategory(t, env.categoryRepo, "Groceries").ID

	for range 1 + rng.IntN(2) {
		row := transaction.NewTransaction(l.checking, types.Today().AddDays(-rng.IntN(4)), randomOutflow(rng))
		if rng.IntN(2) == 0 {
			row.SetCategory(l.groceries)
		}
		if err := env.txnSvc.Create(t.Context(), row); err != nil {
			t.Fatalf("seed a plain row: %v", err)
		}
	}
	for range 2 + rng.IntN(2) {
		parent := transaction.NewTransaction(l.checking, types.Today().AddDays(-rng.IntN(4)), types.ZeroMoney)
		var lines []*transaction.Split
		for range 1 + rng.IntN(3) {
			amount := randomOutflow(rng)
			switch rng.IntN(4) {
			case 0:
				lines = append(lines, transaction.NewSplit(parent.ID, l.groceries, amount))
			default:
				target := pick(rng, []types.ID{l.savings, l.brokerage, l.ira})
				lines = append(lines, transferLineSplit(parent.ID, target, amount))
			}
		}
		parent.Amount = linesTotal(lines)
		if err := env.txnSvc.CreateWithSplits(t.Context(), parent, lines); err != nil {
			t.Fatalf("seed a split: %v", err)
		}
	}

	for step := range 8 {
		l.perturb()
		id := l.pickRow()
		before, err := env.txnSvc.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("step %d: read row: %v", step, err)
		}
		after := l.randomEdit(before)
		want := l.wantRefusal(before, after)
		when := fmt.Sprintf("step %d: edit of %s %s to %s", step, l.kind(before), describeRow(before), describeRow(after))

		beforeTables := ledgerTables(t, env.database)
		beforeRows := l.rowsByID()
		mgr := undo.NewManager()
		err = mgr.Execute(t.Context(), undo.NewEditTransactionCommand(env.txnSvc, after))
		if want != "" {
			if got := refusalKind(err); got != want {
				t.Fatalf("%s: error = %v (%s), want the %s refusal", when, err, got, want)
			}
			assertLedgerTables(t, env.database, beforeTables, when+": a refused edit wrote")
			continue
		}
		if err != nil {
			t.Fatalf("%s: error = %v, want success", when, err)
		}
		l.checkEdit(when, before, after, beforeRows)

		afterTables := ledgerTables(t, env.database)
		for cycle := range 1 + rng.IntN(2) {
			if _, err := mgr.Undo(t.Context()); err != nil {
				t.Fatalf("%s, cycle %d: Undo() error = %v", when, cycle, err)
			}
			assertLedgerTables(t, env.database, beforeTables, fmt.Sprintf("%s, cycle %d: undo", when, cycle))
			if _, err := mgr.Redo(t.Context()); err != nil {
				t.Fatalf("%s, cycle %d: Redo() error = %v", when, cycle, err)
			}
			assertLedgerTables(t, env.database, afterTables, fmt.Sprintf("%s, cycle %d: redo", when, cycle))
		}
	}
}

func (l *updateRulesLedger) account(name string, at account.Type, opening types.Date) types.ID {
	l.t.Helper()
	acct := account.NewAccount(name, at, "USD", types.ZeroMoney, opening)
	if err := l.env.accountRepo.Create(l.t.Context(), acct); err != nil {
		l.t.Fatalf("create account %s: %v", name, err)
	}
	return acct.ID
}

// perturb closes each target account on about one step in five, reconciles
// about one counterpart in six, and gives about one counterpart in four a
// date of its own, a day to three days after its parent's.
func (l *updateRulesLedger) perturb() {
	t := l.t
	for _, id := range []types.ID{l.savings, l.brokerage, l.ira} {
		acct, err := l.env.accountRepo.GetByID(l.t.Context(), id)
		if err != nil {
			t.Fatalf("read account: %v", err)
		}
		acct.Active = l.rng.IntN(5) != 0
		if err := l.env.accountRepo.Update(l.t.Context(), acct); err != nil {
			t.Fatalf("open or close account %s: %v", acct.Name, err)
		}
	}
	conn := l.env.database.Conn()
	for _, id := range l.counterparts("transactions") {
		status := transaction.StatusUncleared
		if l.rng.IntN(6) == 0 {
			status = transaction.StatusReconciled
		}
		setTransactionStatus(t, l.env.database, id, status)
		if l.rng.IntN(4) == 0 {
			l.ownDate(conn, "transactions", id)
		}
	}
	for _, id := range l.counterparts("investment_transactions") {
		status := investment.TransactionStatusPending
		if l.rng.IntN(6) == 0 {
			status = investment.TransactionStatusReconciled
		}
		if err := l.invRepo.UpdateStatus(l.t.Context(), id, status); err != nil {
			t.Fatalf("set investment counterpart status: %v", err)
		}
		if l.rng.IntN(4) == 0 {
			l.ownDate(conn, "investment_transactions", id)
		}
	}
}

// ownDate moves the counterpart id in table to a day to three days after the
// date of its parent.
func (l *updateRulesLedger) ownDate(conn db.Queryer, table string, id types.ID) {
	l.t.Helper()
	if _, err := conn.ExecContext(l.t.Context(), `UPDATE `+table+` SET date = (
			SELECT p.date + CAST(? AS INTEGER) FROM transaction_splits s JOIN transactions p ON p.id = s.transaction_id
			WHERE s.transfer_id = `+table+`.transfer_id)
		WHERE id = CAST(? AS UUID)`, 1+l.rng.IntN(3), id.String()); err != nil {
		l.t.Fatalf("give a counterpart a date of its own: %v", err)
	}
}

// counterparts returns the counterparts of the split lines in table.
func (l *updateRulesLedger) counterparts(table string) []types.ID {
	return l.ids(`SELECT CAST(c.id AS VARCHAR) FROM ` + table + ` c
		JOIN transaction_splits s ON s.transfer_id = c.transfer_id
		ORDER BY c.id`)
}

// pickRow returns the row to edit: a split parent on half of the steps, a
// bank counterpart on a quarter of them, and a plain row on the others, when
// the ledger has one. No row is void. A counterpart can be reconciled, so the
// refusal of a reconciled row is tested too.
func (l *updateRulesLedger) pickRow() types.ID {
	parents := l.ids(`SELECT DISTINCT CAST(transaction_id AS VARCHAR) FROM transaction_splits ORDER BY 1`)
	counterparts := l.counterparts("transactions")
	plain := l.ids(`SELECT CAST(id AS VARCHAR) FROM transactions t
		WHERE transfer_id IS NULL AND NOT EXISTS (SELECT 1 FROM transaction_splits s WHERE s.transaction_id = t.id)
		ORDER BY id`)
	for {
		switch n := l.rng.IntN(4); {
		case n < 2 && len(parents) > 0:
			return pick(l.rng, parents)
		case n == 2 && len(counterparts) > 0:
			return pick(l.rng, counterparts)
		case n == 3 && len(plain) > 0:
			return pick(l.rng, plain)
		}
	}
}

func (l *updateRulesLedger) ids(query string, args ...any) []types.ID {
	t := l.t
	rows, err := l.env.database.Conn().QueryContext(l.t.Context(), query, args...)
	if err != nil {
		t.Fatalf("query: %v", err)
	}
	defer rows.Close()
	var ids []types.ID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, types.MustParseID(id))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows: %v", err)
	}
	return ids
}

// randomEdit returns before with a random set of fields changed.
func (l *updateRulesLedger) randomEdit(before *transaction.Transaction) *transaction.Transaction {
	rng := l.rng
	after := *before
	for {
		if rng.IntN(4) == 0 {
			after.Amount = randomOutflow(rng)
		}
		if rng.IntN(2) == 0 {
			after.Date = before.Date.AddDays(rng.IntN(21) - 15)
		}
		if rng.IntN(6) == 0 {
			after.AccountID = l.spare
		}
		switch rng.IntN(6) {
		case 0:
			after.SetCategory(l.groceries)
		case 1:
			after.ClearCategory()
		}
		switch rng.IntN(16) {
		case 0:
			after.Status = transaction.StatusVoid
		case 1:
			after.Status = transaction.StatusReconciled
		case 2:
			after.Status = transaction.StatusCleared
		case 3:
			after.Status = transaction.StatusUncleared
		}
		switch rng.IntN(12) {
		case 0:
			after.SetTransfer(types.NewID(), l.spare)
		case 1:
			after.TransferID = types.NullableID{}
			after.TransferAccountID = types.NullableID{}
		}
		if rng.IntN(4) == 0 {
			after.SetMemo(fmt.Sprintf("memo %d", rng.IntN(1000)))
		}
		if describeRow(&after) != describeRow(before) || after.Memo != before.Memo {
			return &after
		}
	}
}

// counterpartState is a counterpart of a split line as the model reads it.
type counterpartState struct {
	date       types.Date
	reconciled bool
	accountID  types.ID
}

// wantRefusal returns the refusal that the edit of before to after must get,
// the first rule that it breaks in the order of transaction.Service.Update,
// or "" when it must succeed.
func (l *updateRulesLedger) wantRefusal(before, after *transaction.Transaction) string {
	moved := after.AccountID != before.AccountID
	switch {
	case after.Status != transaction.StatusVoid && after.Date.Before(l.opening(after.AccountID)):
		return "before-opening"
	case before.IsReconciled():
		return "reconciled"
	case after.Status != transaction.StatusCleared && after.Status != transaction.StatusUncleared:
		return "status"
	case after.TransferID != before.TransferID || after.TransferAccountID != before.TransferAccountID:
		return "link"
	case before.IsTransfer() && !after.Amount.Equal(before.Amount):
		return "counterpart-amount"
	case before.IsTransfer() && moved:
		return "counterpart-account"
	case l.closed(before.AccountID):
		return "closed"
	}
	splits, err := l.env.txnSvc.GetSplits(l.t.Context(), before.ID)
	if err != nil {
		l.t.Fatalf("read splits: %v", err)
	}
	if len(splits) == 0 {
		return ""
	}
	hasTransferLine := false
	for _, s := range splits {
		hasTransferLine = hasTransferLine || s.TransferAccountID.Valid
	}
	switch {
	case moved && hasTransferLine:
		return "split-account"
	case after.HasCategory() && after.CategoryID != before.CategoryID:
		return "has-splits"
	case !after.Amount.Equal(before.Amount):
		return "unbalanced"
	case after.Date.Equal(before.Date):
		return ""
	}
	for _, s := range splits {
		if !s.TransferAccountID.Valid {
			continue
		}
		cp := l.counterpart(s.TransferID.ID)
		switch {
		case cp.date.Equal(after.Date):
		case cp.reconciled:
			return "reconciled"
		case l.closed(cp.accountID):
			return "closed"
		case after.Date.Before(l.opening(cp.accountID)):
			return "before-opening"
		}
	}
	return ""
}

func (l *updateRulesLedger) counterpart(transferID types.ID) counterpartState {
	t := l.t
	var (
		date   time.Time
		status string
		acct   string
	)
	err := l.env.database.Conn().QueryRowContext(l.t.Context(), `
		SELECT date, status, CAST(account_id AS VARCHAR) FROM transactions WHERE transfer_id = CAST(? AS UUID)
		UNION ALL
		SELECT date, status, CAST(account_id AS VARCHAR) FROM investment_transactions WHERE transfer_id = CAST(? AS UUID)`,
		transferID.String(), transferID.String()).Scan(&date, &status, &acct)
	if err != nil {
		t.Fatalf("read the counterpart of %s: %v", transferID, err)
	}
	return counterpartState{
		date:       types.NewDate(date.Year(), date.Month(), date.Day()),
		reconciled: status == "reconciled",
		accountID:  types.MustParseID(acct),
	}
}

func (l *updateRulesLedger) opening(id types.ID) types.Date {
	acct, err := l.env.accountRepo.GetByID(l.t.Context(), id)
	if err != nil {
		l.t.Fatalf("read account: %v", err)
	}
	return acct.OpeningDate
}

func (l *updateRulesLedger) closed(id types.ID) bool {
	acct, err := l.env.accountRepo.GetByID(l.t.Context(), id)
	if err != nil {
		l.t.Fatalf("read account: %v", err)
	}
	return acct.IsClosed()
}

// kind names the row for a failure message.
func (l *updateRulesLedger) kind(row *transaction.Transaction) string {
	if row.IsTransfer() {
		return "counterpart"
	}
	splits, err := l.env.txnSvc.GetSplits(l.t.Context(), row.ID)
	if err != nil {
		l.t.Fatalf("read splits: %v", err)
	}
	if len(splits) > 0 {
		return fmt.Sprintf("split of %d lines", len(splits))
	}
	return "plain row"
}

// refusalKind names the refusal that err is, in the words of wantRefusal.
func refusalKind(err error) string {
	var (
		beforeOpening *account.DateBeforeOpeningError
		reconciled    *transaction.IsReconciledError
		status        *transaction.EditStatusError
		link          *transaction.TransferLinkChangeError
		change        *transaction.CounterpartChangeError
		closed        *account.AccountClosedError
		moved         *transaction.SplitAccountChangeError
		hasSplits     *transaction.HasSplitsError
		validation    *types.ServiceValidationError
	)
	switch {
	case err == nil:
		return "no"
	case errors.As(err, &beforeOpening):
		return "before-opening"
	case errors.As(err, &reconciled):
		return "reconciled"
	case errors.As(err, &status):
		return "status"
	case errors.As(err, &link):
		return "link"
	case errors.As(err, &change):
		return "counterpart-" + change.Field
	case errors.As(err, &closed):
		return "closed"
	case errors.As(err, &moved):
		return "split-account"
	case errors.As(err, &hasSplits):
		return "has-splits"
	case errors.As(err, &validation):
		return "unbalanced"
	default:
		return "another"
	}
}

// checkEdit checks a successful edit of before to after: the row is as after
// gives it, a date edit moved the counterpart of each transfer line of the
// row to the new date and changed nothing else of it, and no other row
// changed.
func (l *updateRulesLedger) checkEdit(when string, before, after *transaction.Transaction, beforeRows map[string]string) {
	t := l.t
	got, err := l.env.txnSvc.GetByID(l.t.Context(), after.ID)
	if err != nil {
		t.Fatalf("%s: read row: %v", when, err)
	}
	if describeRow(got) != describeRow(after) || got.Memo != after.Memo {
		t.Fatalf("%s: row = %s, want %s", when, describeRow(got), describeRow(after))
	}

	moved := map[string]bool{after.ID.String(): true}
	if !after.Date.Equal(before.Date) {
		splits, err := l.env.txnSvc.GetSplits(l.t.Context(), after.ID)
		if err != nil {
			t.Fatalf("%s: read splits: %v", when, err)
		}
		for _, s := range splits {
			if !s.TransferAccountID.Valid {
				continue
			}
			if cp := l.counterpart(s.TransferID.ID); !cp.date.Equal(after.Date) {
				t.Fatalf("%s: the counterpart of the line to %s is on %s, want the new date %s",
					when, s.TransferAccountID.ID, cp.date, after.Date)
			}
			for _, id := range l.ids(`SELECT CAST(id AS VARCHAR) FROM transactions WHERE transfer_id = CAST(? AS UUID)
				UNION ALL SELECT CAST(id AS VARCHAR) FROM investment_transactions WHERE transfer_id = CAST(? AS UUID)`,
				s.TransferID.ID.String(), s.TransferID.ID.String()) {
				moved[id.String()] = true
			}
		}
	}

	afterRows := l.rowsByID()
	for _, id := range slices.Sorted(maps.Keys(beforeRows)) {
		was, now := beforeRows[id], afterRows[id]
		switch {
		case id == after.ID.String():
		case moved[id]:
			if withoutDate(was) != withoutDate(now) {
				t.Fatalf("%s: a moved counterpart changed more than its date:\nwas %s\nnow %s", when, was, now)
			}
		case was != now:
			t.Fatalf("%s: another row changed:\nwas %s\nnow %s", when, was, now)
		}
	}
	if len(afterRows) != len(beforeRows) {
		t.Fatalf("%s: %d rows before the edit, %d after it", when, len(beforeRows), len(afterRows))
	}
}

// rowsByID returns every row of the ledger tables, keyed by table and ID,
// without created_at and updated_at.
func (l *updateRulesLedger) rowsByID() map[string]string {
	t := l.t
	out := map[string]string{}
	for _, table := range []string{"transactions", "transaction_splits", "investment_transactions"} {
		rows, err := l.env.database.Conn().QueryContext(l.t.Context(), "SELECT CAST(id AS VARCHAR) AS row_key, * FROM "+table)
		if err != nil {
			t.Fatalf("query %s: %v", table, err)
		}
		cols, err := rows.Columns()
		if err != nil {
			t.Fatalf("columns of %s: %v", table, err)
		}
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
			for i, col := range cols[1:] {
				if col != "created_at" && col != "updated_at" {
					fields = append(fields, fmt.Sprintf("%s=%v", col, vals[i+1]))
				}
			}
			out[fmt.Sprint(vals[0])] = table + ": " + strings.Join(fields, " ")
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("rows of %s: %v", table, err)
		}
		rows.Close()
	}
	return out
}

// withoutDate returns row without its date field.
func withoutDate(row string) string {
	fields := strings.Fields(row)
	kept := fields[:0]
	for _, f := range fields {
		if !strings.HasPrefix(f, "date=") {
			kept = append(kept, f)
		}
	}
	return strings.Join(kept, " ")
}

// describeRow gives the fields of a row that an edit can change.
func describeRow(row *transaction.Transaction) string {
	return fmt.Sprintf("{account %s, date %s, amount %s, category %v, status %s, link %v/%v}",
		row.AccountID, row.Date, row.Amount, row.CategoryID, row.Status, row.TransferID, row.TransferAccountID)
}
