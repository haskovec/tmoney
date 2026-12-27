package undo_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestAutoPostCommand_UndoRedo_Property auto-posts random schedules of every
// shape the engine posts, then undoes and redoes the auto-post through a
// Manager a random number of times. After each undo, the ledger and the
// schedules must be as they were before the auto-post; after each redo, as the
// auto-post left them, each row under its own row ID. A last undo shows that
// the redos do not leave the stack stuck.
//
// The shapes: a plain row whose payee has a default category (which the
// auto-post does not give the row), a categorized row, a split with a
// categorized line and a transfer line to a bank or an investment account, and
// transfers bank↔bank, bank→investment and investment↔investment.
func TestAutoPostCommand_UndoRedo_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(10)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runAutoPostUndoRedo(t, seed)
		})
	}
}

// autoPostFixture holds the accounts, category and payee that random schedules
// use.
type autoPostFixture struct {
	checking, savings, brokerage, ira types.ID
	groceries                         types.ID
	market                            types.ID // a payee whose default category is groceries
}

func newAutoPostFixture(t *testing.T, env *scheduledTestEnv) autoPostFixture {
	t.Helper()
	groceries := createTestCategory(t, env.categoryRepo, "Groceries")
	market := payee.NewPayee("Corner Market")
	market.DefaultCategoryID = types.NullableID{ID: groceries.ID, Valid: true}
	if err := env.payeeRepo.Create(t.Context(), market); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	return autoPostFixture{
		checking:  createTestAccountOfType(t, env.accountRepo, "Checking", account.TypeChecking).ID,
		savings:   createTestAccountOfType(t, env.accountRepo, "Savings", account.TypeSavings).ID,
		brokerage: createTestAccountOfType(t, env.accountRepo, "Brokerage", account.TypeInvestment).ID,
		ira:       createTestAccountOfType(t, env.accountRepo, "IRA", account.TypeInvestment).ID,
		groceries: groceries.ID,
		market:    market.ID,
	}
}

// randomOutflow returns an amount from -0.01 to -500.00.
func randomOutflow(rng *rand.Rand) types.Money {
	cents := 1 + rng.IntN(50000)
	return types.MustNewMoney(fmt.Sprintf("-%d.%02d", cents/100, cents%100))
}

// randomAutoPostSchedule returns an auto-post schedule of a random shape that
// is due today or was due up to 60 days ago, so it posts one or more
// occurrences.
func randomAutoPostSchedule(rng *rand.Rand, f autoPostFixture) *scheduled.Transaction {
	freq := scheduled.FrequencyWeekly
	if rng.IntN(2) == 0 {
		freq = scheduled.FrequencyMonthly
	}
	start := types.Today().AddDays(-rng.IntN(61))
	amount := randomOutflow(rng)

	var st *scheduled.Transaction
	switch rng.IntN(7) {
	case 0:
		st = scheduled.NewTransactionWithAmount(f.checking, freq, start, amount)
		st.SetPayee(f.market)
	case 1:
		st = scheduled.NewTransactionWithAmount(f.checking, freq, start, amount)
		st.SetCategory(f.groceries)
		st.SetMemo("weekly shop")
	case 2:
		line := randomOutflow(rng)
		st = scheduled.NewTransactionWithAmount(f.checking, freq, start, amount.Add(line))
		st.Splits = scheduled.SplitCollection{
			scheduled.NewCategorizedSplit(st.ID, f.groceries, amount),
			scheduled.NewTransferSplit(st.ID, f.savings, line),
		}
	case 3:
		line := randomOutflow(rng)
		st = scheduled.NewTransactionWithAmount(f.checking, freq, start, amount.Add(line))
		st.Splits = scheduled.SplitCollection{
			scheduled.NewCategorizedSplit(st.ID, f.groceries, amount),
			scheduled.NewTransferSplit(st.ID, f.brokerage, line),
		}
	case 4:
		st = scheduled.NewTransactionWithAmount(f.checking, freq, start, amount)
		st.SetTransfer(f.savings)
	case 5:
		st = scheduled.NewTransactionWithAmount(f.checking, freq, start, amount)
		st.SetTransfer(f.brokerage)
	default:
		st = scheduled.NewTransactionWithAmount(f.brokerage, freq, start, amount)
		st.SetTransfer(f.ira)
	}
	st.SetAutoPost(true)
	st.SetPostLeadDays(0)
	return st
}

func runAutoPostUndoRedo(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6175746f706f7374))
	env := createScheduledTestEnv(t)
	f := newAutoPostFixture(t, env)

	for range 1 + rng.IntN(4) {
		if err := env.scheduledSvc.Create(t.Context(), randomAutoPostSchedule(rng, f)); err != nil {
			t.Fatalf("Create() schedule: %v", err)
		}
	}

	before := autoPostState(t, env.database)
	summary, err := env.scheduledSvc.AutoPost(t.Context())
	if err != nil {
		t.Fatalf("AutoPost() error = %v", err)
	}
	if summary.PostedCount == 0 || summary.SkippedCount != 0 {
		t.Fatalf("AutoPost() posted %d and skipped %d, want every schedule posted", summary.PostedCount, summary.SkippedCount)
	}
	after := autoPostState(t, env.database)

	mgr := undo.NewManager()
	mgr.Push(undo.NewAutoPostCommand(env.database, env.txnSvc, env.transferSvc, env.scheduledSvc, summary))

	for cycle := range 1 + rng.IntN(3) {
		if _, err := mgr.Undo(t.Context()); err != nil {
			t.Fatalf("cycle %d: Undo() error = %v", cycle, err)
		}
		assertAutoPostState(t, env.database, before, fmt.Sprintf("cycle %d, after undo", cycle))

		if _, err := mgr.Redo(t.Context()); err != nil {
			t.Fatalf("cycle %d: Redo() error = %v", cycle, err)
		}
		assertAutoPostState(t, env.database, after, fmt.Sprintf("cycle %d, after redo", cycle))
	}

	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("last Undo() error = %v", err)
	}
	assertAutoPostState(t, env.database, before, "after the last undo")
}

// TestAutoPostCommand_UndoFailureWritesNothing: the undo of the second schedule
// deletes its row, and the undo of the first is then refused (its row is
// reconciled). The whole undo rolls back, so the second row and both schedule
// advances stay, and the command stays on the undo stack for a retry.
func TestAutoPostCommand_UndoFailureWritesNothing(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	acct := createTestAccount(t, env.accountRepo, "Checking")
	for _, amount := range []string{"-10.00", "-20.00"} {
		st := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney(amount))
		st.SetAutoPost(true)
		if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
			t.Fatalf("Create() schedule: %v", err)
		}
	}
	before := autoPostState(t, env.database)
	summary, err := env.scheduledSvc.AutoPost(t.Context())
	if err != nil || len(summary.Results) != 2 {
		t.Fatalf("AutoPost() = %d results, error %v; want 2 results", len(summary.Results), err)
	}

	// Undo goes last to first, so the first schedule's row is the last one it
	// deletes.
	first := summary.Results[0].Transactions[0].ID
	setTransactionStatus(t, env.database, first, transaction.StatusReconciled)
	after := autoPostState(t, env.database)

	mgr := undo.NewManager()
	mgr.Push(undo.NewAutoPostCommand(env.database, env.txnSvc, env.transferSvc, env.scheduledSvc, summary))
	if _, err := mgr.Undo(t.Context()); err == nil {
		t.Fatal("Undo() with a reconciled posted row = nil, want an error")
	}
	assertAutoPostState(t, env.database, after, "after the refused undo")
	if !mgr.CanUndo() || mgr.CanRedo() {
		t.Fatalf("CanUndo() = %v, CanRedo() = %v after a failed undo; want true, false", mgr.CanUndo(), mgr.CanRedo())
	}

	setTransactionStatus(t, env.database, first, transaction.StatusUncleared)
	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() retry error = %v", err)
	}
	assertAutoPostState(t, env.database, before, "after the retried undo")
}

// TestAutoPostCommand_RedoFailureWritesNothing: the redo writes the first
// schedule's row back, and the second schedule's row is then refused (its
// account was closed after the undo). The whole redo rolls back, and the
// command stays on the redo stack for a retry.
func TestAutoPostCommand_RedoFailureWritesNothing(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	checking := createTestAccount(t, env.accountRepo, "Checking")
	savings := createTestAccountOfType(t, env.accountRepo, "Savings", account.TypeSavings)
	accounts := map[types.ID]*account.Account{checking.ID: checking, savings.ID: savings}
	for _, acct := range []*account.Account{checking, savings} {
		st := scheduled.NewTransactionWithAmount(acct.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-30.00"))
		st.SetAutoPost(true)
		if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
			t.Fatalf("Create() schedule: %v", err)
		}
	}
	before := autoPostState(t, env.database)
	summary, err := env.scheduledSvc.AutoPost(t.Context())
	if err != nil || len(summary.Results) != 2 {
		t.Fatalf("AutoPost() = %d results, error %v; want 2 results", len(summary.Results), err)
	}
	after := autoPostState(t, env.database)

	mgr := undo.NewManager()
	mgr.Push(undo.NewAutoPostCommand(env.database, env.txnSvc, env.transferSvc, env.scheduledSvc, summary))
	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}

	// Redo goes first to last, so the second schedule's row is the last one it
	// writes.
	last := accounts[summary.Results[1].BeforeSchedule.AccountID]
	last.Close(types.Today())
	if err := env.accountRepo.Update(t.Context(), last); err != nil {
		t.Fatalf("close account: %v", err)
	}
	if _, err := mgr.Redo(t.Context()); err == nil {
		t.Fatal("Redo() into a closed account = nil, want an error")
	}
	assertAutoPostState(t, env.database, before, "after the refused redo")
	if mgr.CanUndo() || !mgr.CanRedo() {
		t.Fatalf("CanUndo() = %v, CanRedo() = %v after a failed redo; want false, true", mgr.CanUndo(), mgr.CanRedo())
	}

	last.Reopen()
	if err := env.accountRepo.Update(t.Context(), last); err != nil {
		t.Fatalf("reopen account: %v", err)
	}
	if _, err := mgr.Redo(t.Context()); err != nil {
		t.Fatalf("Redo() retry error = %v", err)
	}
	assertAutoPostState(t, env.database, after, "after the retried redo")
}

// TestAutoPostCommand_RedoWritesStoredAmounts: a variable-amount schedule posts
// the average of the payee's recent rows. A row added between the undo and the
// redo changes that average, but the redo writes the row that the auto-post
// wrote, not a new estimate (specs/loan-wizard.md, "Undo/redo determinism").
func TestAutoPostCommand_RedoWritesStoredAmounts(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	acct := createTestAccount(t, env.accountRepo, "Checking")
	utility := payee.NewPayee("Power Company")
	if err := env.payeeRepo.Create(t.Context(), utility); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	addPayeeRow := func(daysAgo int, amount string) {
		t.Helper()
		txn := transaction.NewTransaction(acct.ID, types.Today().AddDays(-daysAgo), types.MustNewMoney(amount))
		txn.SetPayee(utility.ID)
		if err := env.txnSvc.Create(t.Context(), txn); err != nil {
			t.Fatalf("create payee row: %v", err)
		}
	}
	addPayeeRow(20, "-100.00")
	addPayeeRow(10, "-200.00")

	st := scheduled.NewTransaction(acct.ID, scheduled.FrequencyMonthly, types.Today())
	st.SetPayee(utility.ID)
	st.SetAmountEstimateCount(2)
	st.SetAutoPost(true)
	if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
		t.Fatalf("Create() schedule: %v", err)
	}
	summary, err := env.scheduledSvc.AutoPost(t.Context())
	if err != nil || summary.PostedCount != 1 {
		t.Fatalf("AutoPost() posted %d, error %v; want 1", summary.PostedCount, err)
	}
	posted := summary.Results[0].Transactions[0]
	if want := types.MustNewMoney("-150.00"); !posted.Amount.Equal(want) {
		t.Fatalf("posted amount = %s, want the estimate %s", posted.Amount, want)
	}

	mgr := undo.NewManager()
	mgr.Push(undo.NewAutoPostCommand(env.database, env.txnSvc, env.transferSvc, env.scheduledSvc, summary))
	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("Undo() error = %v", err)
	}
	addPayeeRow(1, "-600.00")
	if _, err := mgr.Redo(t.Context()); err != nil {
		t.Fatalf("Redo() error = %v", err)
	}

	got, err := env.txnSvc.GetByID(t.Context(), posted.ID)
	if err != nil {
		t.Fatalf("GetByID() after redo: %v", err)
	}
	if !got.Amount.Equal(posted.Amount) {
		t.Errorf("amount after redo = %s, want the posted %s", got.Amount, posted.Amount)
	}
}

// autoPostState returns the rows of every table that an auto-post writes, as
// text, row IDs included. The timestamps are left out: a re-created transfer
// leg or transfer-line counterpart is a new insert, and each schedule write
// sets updated_at.
func autoPostState(t *testing.T, database *db.DB) string {
	t.Helper()
	stamps := []string{"created_at", "updated_at"}
	var b strings.Builder
	for _, table := range []string{
		"transactions",
		"transaction_splits",
		"investment_transactions",
		"scheduled_transactions",
		"scheduled_split_items",
	} {
		fmt.Fprintf(&b, "%s:\n", table)
		for _, row := range tableRows(t, database, table, stamps) {
			fmt.Fprintf(&b, "  %s\n", row)
		}
	}
	return b.String()
}

func assertAutoPostState(t *testing.T, database *db.DB, want, when string) {
	t.Helper()
	if got := autoPostState(t, database); got != want {
		t.Fatalf("%s: the tables are not as expected\ngot:\n%s\nwant:\n%s", when, got, want)
	}
}

// tableRows returns each row of table as "column=value" pairs, without the
// columns in skip, sorted.
func tableRows(t *testing.T, database *db.DB, table string, skip []string) []string {
	t.Helper()
	rows, err := database.Conn().QueryContext(t.Context(), "SELECT * FROM "+table)
	if err != nil {
		t.Fatalf("query %s: %v", table, err)
	}
	defer rows.Close()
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
			if !slices.Contains(skip, col) {
				fields = append(fields, fmt.Sprintf("%s=%v", col, vals[i]))
			}
		}
		out = append(out, strings.Join(fields, " "))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("rows of %s: %v", table, err)
	}
	slices.Sort(out)
	return out
}

func setTransactionStatus(t *testing.T, database *db.DB, id types.ID, status transaction.Status) {
	t.Helper()
	if _, err := database.Conn().ExecContext(t.Context(),
		`UPDATE transactions SET status = ? WHERE id = CAST(? AS UUID)`, string(status), id.String(),
	); err != nil {
		t.Fatalf("set status of %s: %v", id, err)
	}
}

// TestAutoPostCommand_RedoKeepsRowsForLaterCommands: a command above the
// auto-post on the stack can name a row that the auto-post wrote. A cleared
// toggle names one leg of a transfer, and an edit of a split's transfer line in
// the target register names the line's counterpart. After two undos and two
// redos, that command must find its row again. The redo of the auto-post used
// to write the leg and the counterpart under new row IDs, so the second redo
// failed and stayed stuck on the redo stack.
func TestAutoPostCommand_RedoKeepsRowsForLaterCommands(t *testing.T) {
	t.Parallel()
	t.Run("transfer leg status", func(t *testing.T) {
		env := createScheduledTestEnv(t)
		checking := createTestAccount(t, env.accountRepo, "Checking")
		savings := createTestAccountOfType(t, env.accountRepo, "Savings", account.TypeSavings)
		st := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-75.00"))
		st.SetTransfer(savings.ID)
		mgr, summary := autoPostOne(t, env, st)
		leg := summary.Results[0].Transactions[0].ID

		if err := mgr.Execute(t.Context(), undo.NewSetTransferLegStatusCommand(env.transferSvc, leg, transaction.StatusCleared)); err != nil {
			t.Fatalf("clear the leg: %v", err)
		}
		undoTwiceRedoTwice(t, mgr)

		got, err := env.txnSvc.GetByID(t.Context(), leg)
		if err != nil {
			t.Fatalf("GetByID(leg) after the redos: %v", err)
		}
		if got.Status != transaction.StatusCleared {
			t.Errorf("leg status after the redos = %s, want %s", got.Status, transaction.StatusCleared)
		}
	})

	t.Run("transfer line counterpart edit", func(t *testing.T) {
		env := createScheduledTestEnv(t)
		checking := createTestAccount(t, env.accountRepo, "Checking")
		savings := createTestAccountOfType(t, env.accountRepo, "Savings", account.TypeSavings)
		groceries := createTestCategory(t, env.categoryRepo, "Groceries")
		st := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-150.00"))
		st.Splits = scheduled.SplitCollection{
			scheduled.NewCategorizedSplit(st.ID, groceries.ID, types.MustNewMoney("-50.00")),
			scheduled.NewTransferSplit(st.ID, savings.ID, types.MustNewMoney("-100.00")),
		}
		mgr, _ := autoPostOne(t, env, st)
		rows, err := env.txnSvc.ListByAccount(t.Context(), savings.ID)
		if err != nil || len(rows) != 1 {
			t.Fatalf("savings rows = %d, error %v; want the one counterpart", len(rows), err)
		}
		edited := *rows[0]
		edited.SetMemo("rent share")

		if err := mgr.Execute(t.Context(), undo.NewEditTransactionCommand(env.txnSvc, &edited)); err != nil {
			t.Fatalf("edit the counterpart: %v", err)
		}
		undoTwiceRedoTwice(t, mgr)

		got, err := env.txnSvc.GetByID(t.Context(), edited.ID)
		if err != nil {
			t.Fatalf("GetByID(counterpart) after the redos: %v", err)
		}
		if got.Memo.String != "rent share" {
			t.Errorf("counterpart memo after the redos = %q, want %q", got.Memo.String, "rent share")
		}
	})
}

// autoPostOne creates st as an auto-post schedule, auto-posts it, and returns a
// Manager with the auto-post on its undo stack.
func autoPostOne(t *testing.T, env *scheduledTestEnv, st *scheduled.Transaction) (*undo.Manager, *scheduled.AutoPostSummary) {
	t.Helper()
	st.SetAutoPost(true)
	if err := env.scheduledSvc.Create(t.Context(), st); err != nil {
		t.Fatalf("Create() schedule: %v", err)
	}
	summary, err := env.scheduledSvc.AutoPost(t.Context())
	if err != nil || summary.PostedCount != 1 {
		t.Fatalf("AutoPost() posted %d, error %v; want 1", summary.PostedCount, err)
	}
	mgr := undo.NewManager()
	mgr.Push(undo.NewAutoPostCommand(env.database, env.txnSvc, env.transferSvc, env.scheduledSvc, summary))
	return mgr, summary
}

// undoTwiceRedoTwice undoes the last command and the auto-post under it, then
// redoes both.
func undoTwiceRedoTwice(t *testing.T, mgr *undo.Manager) {
	t.Helper()
	for i := range 2 {
		if _, err := mgr.Undo(t.Context()); err != nil {
			t.Fatalf("Undo() %d: %v", i+1, err)
		}
	}
	for i := range 2 {
		if _, err := mgr.Redo(t.Context()); err != nil {
			t.Fatalf("Redo() %d: %v", i+1, err)
		}
	}
}
