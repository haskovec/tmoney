package undo_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestSplitLineGuards_Property covers HIGH-08. A split's transfer line writes
// a counterpart in its target account, so every write of a counterpart is a
// write of a row of that account, and must follow that account's rules. And a
// transfer line is a transfer, so it follows the rules of a transfer.
//
// Each seed builds a ledger with a checking account, two bank targets and two
// investment targets (one bank and one investment target open ten days ago on
// some seeds), a whole bank-to-bank transfer, and split rows made by the
// steps. Before each step, target accounts close and open again, counterparts
// are reconciled, and a bank counterpart is now and then made void, as a void
// of the one row did before CRIT-10 refused it. Each step is one of:
//
//   - a create of a split, whose lines are categorized lines and transfer
//     lines with no category, a category, or a system category, dated up to
//     20 days ago; on some steps the new row is itself a transfer leg;
//   - a delete or a void of a split row;
//   - an edit of the lines of a split row, which keeps lines (with a new
//     amount or category, or as they are), removes lines and adds lines;
//   - a replacement of the splits of a transfer leg or of a counterpart.
//
// A model gives the first rule that the step breaks, in the order of
// transaction.Service, and the step must fail with that rule's error and
// write nothing. Else the split's transfer lines must each have one
// counterpart, in the target, for the line's amount negated (zero on a void
// counterpart), no row of another split may change, and undo and redo cycles
// must give the tables before and after the step exactly.
//
// On the old code a bank counterpart was written before its account's opening
// date, a delete, a void or an edit of a split wrote a counterpart in a closed
// account, an edit wrote the line's amount onto a void counterpart, a transfer
// line took a system category, a transfer leg took splits, and the undo of a
// delete or a void of a split gave a void counterpart the line's amount.
func TestSplitLineGuards_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(20)
	if testing.Short() {
		seeds = 8
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runSplitLineGuardsProperty(t, seed)
		})
	}
}

// guardsLedger is the fixture of one seed.
type guardsLedger struct {
	t       *testing.T
	rng     *rand.Rand
	env     *scheduledTestEnv
	invRepo *investment.Repository
	rows    *updateRulesLedger // for its row readers

	checking  types.ID
	targets   []types.ID // two bank targets, then two investment targets
	isInv     map[types.ID]bool
	groceries types.ID
	system    []types.ID // Transfer and Value Adjustment
	legs      []types.ID // the legs of a whole transfer

	// clock is the created_at of the next split line. Each line gets its own,
	// so the lines of a split read back in a known order.
	clock time.Time
}

func runSplitLineGuardsProperty(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6869676830380a))
	env := createScheduledTestEnv(t)
	l := &guardsLedger{
		t: t, rng: rng, env: env,
		invRepo: investment.NewRepository(env.database),
		isInv:   map[types.ID]bool{},
		clock:   time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC),
	}
	l.rows = &updateRulesLedger{t: t, rng: rng, env: env, invRepo: l.invRepo}

	recent := types.Today().AddDays(-10)
	opening := func() types.Date {
		if rng.IntN(2) == 0 {
			return recent
		}
		return types.NewDate(2000, time.January, 1)
	}
	l.checking = l.rows.account("Checking", account.TypeChecking, types.NewDate(2000, time.January, 1))
	vacation := l.rows.account("Vacation", account.TypeChecking, types.NewDate(2000, time.January, 1))
	l.targets = []types.ID{
		l.rows.account("Savings", account.TypeSavings, opening()),
		vacation,
		l.rows.account("Brokerage", account.TypeInvestment, opening()),
		l.rows.account("IRA", account.TypeInvestment, types.NewDate(2000, time.January, 1)),
	}
	l.isInv[l.targets[2]] = true
	l.isInv[l.targets[3]] = true
	l.groceries = createTestCategory(t, env.categoryRepo, "Groceries").ID
	for _, name := range []string{"Transfer", category.ValueAdjustmentCategoryName} {
		c := category.NewSystemCategory(name, category.TypeExpense)
		if err := env.categoryRepo.Create(t.Context(), c); err != nil {
			t.Fatalf("create system category %s: %v", name, err)
		}
		l.system = append(l.system, c.ID)
	}
	res, err := env.transferSvc.Create(t.Context(), transfer.Spec{
		FromAccountID: l.checking,
		ToAccountID:   vacation,
		Date:          types.Today().AddDays(-2),
		Amount:        types.MustNewMoney("40.00"),
	})
	if err != nil {
		t.Fatalf("create a whole transfer: %v", err)
	}
	l.legs = []types.ID{res.From.RowID, res.To.RowID}

	// Two splits dated 15 to 20 days ago, with lines to the targets that
	// opened in 2000, so that an edit can add a line to a target that opened
	// after the split's date.
	for range 2 {
		parent := transaction.NewTransaction(l.checking, types.Today().AddDays(-15-rng.IntN(6)), types.ZeroMoney)
		var lines []*transaction.Split
		for range 1 + rng.IntN(2) {
			lines = append(lines, l.newLine(parent.ID, []types.ID{l.targets[1], l.targets[3]}))
		}
		parent.Amount = linesTotal(lines)
		for _, s := range lines {
			if l.isSystem(s.CategoryID) {
				s.CategoryID = l.groceries
			}
		}
		if err := env.txnSvc.CreateWithSplits(t.Context(), parent, lines); err != nil {
			t.Fatalf("seed a split: %v", err)
		}
	}

	for step := range 16 {
		l.perturb()
		beforeTables := ledgerTables(t, env.database)
		beforeRows := l.rows.rowsByID()

		var (
			cmd   undo.Command
			want  string
			when  string
			check func()
		)
		switch n := rng.IntN(10); {
		case n < 3 || len(l.parents()) == 0:
			cmd, want, when, check = l.createStep(beforeRows)
		case n == 3:
			cmd, want, when, check = l.cascadeStep(beforeRows, false)
		case n == 4:
			cmd, want, when, check = l.cascadeStep(beforeRows, true)
		case n < 9:
			cmd, want, when, check = l.editStep(beforeRows)
		default:
			l.transferRowStep(step, beforeTables)
			continue
		}
		when = fmt.Sprintf("step %d: %s", step, when)

		mgr := undo.NewManager()
		err := mgr.Execute(t.Context(), cmd)
		if want != "" {
			if got := guardRefusal(err); got != want {
				t.Fatalf("%s: error = %v (%s), want the %s refusal", when, err, got, want)
			}
			assertLedgerTables(t, env.database, beforeTables, when+": a refused step wrote")
			continue
		}
		if err != nil {
			t.Fatalf("%s: error = %v, want success", when, err)
		}
		check()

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

// perturb closes each target account on about one step in five, reconciles
// about one live counterpart in six, and makes about one live bank
// counterpart in ten void, as a void of the one row did before CRIT-10. A void
// counterpart stays void: a void row holds zero.
func (l *guardsLedger) perturb() {
	t := l.t
	for _, id := range l.targets {
		acct, err := l.env.accountRepo.GetByID(l.t.Context(), id)
		if err != nil {
			t.Fatalf("read account: %v", err)
		}
		acct.Active = l.rng.IntN(5) != 0
		if err := l.env.accountRepo.Update(l.t.Context(), acct); err != nil {
			t.Fatalf("open or close account %s: %v", acct.Name, err)
		}
	}
	for _, id := range l.rows.ids(`SELECT CAST(c.id AS VARCHAR) FROM transactions c
		JOIN transaction_splits s ON s.transfer_id = c.transfer_id
		WHERE c.status <> 'void' ORDER BY c.id`) {
		switch n := l.rng.IntN(30); {
		case n < 3:
			if _, err := l.env.database.Conn().ExecContext(l.t.Context(),
				`UPDATE transactions SET status = 'void', amount = 0, memo = '**VOID**' WHERE id = CAST(? AS UUID)`,
				id.String()); err != nil {
				t.Fatalf("void a counterpart: %v", err)
			}
		case n < 8:
			setTransactionStatus(t, l.env.database, id, transaction.StatusReconciled)
		default:
			setTransactionStatus(t, l.env.database, id, transaction.StatusUncleared)
		}
	}
	for _, id := range l.rows.counterparts("investment_transactions") {
		status := investment.TransactionStatusPending
		if l.rng.IntN(6) == 0 {
			status = investment.TransactionStatusReconciled
		}
		if err := l.invRepo.UpdateStatus(l.t.Context(), id, status); err != nil {
			t.Fatalf("set investment counterpart status: %v", err)
		}
	}
}

// parents returns the split rows that a step can delete, void or edit.
func (l *guardsLedger) parents() []types.ID {
	return l.rows.ids(`SELECT DISTINCT CAST(s.transaction_id AS VARCHAR) FROM transaction_splits s
		JOIN transactions p ON p.id = s.transaction_id WHERE p.status <> 'void' ORDER BY 1`)
}

// line returns a new split line of parentID, with the next created_at.
func (l *guardsLedger) line(parentID types.ID, target types.NullableID, cat types.ID, amount types.Money) *transaction.Split {
	l.clock = l.clock.Add(time.Second)
	s := &transaction.Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parentID,
		CategoryID:        cat,
		Amount:            amount,
		TransferAccountID: target,
	}
	s.CreatedAt = types.NewTimestamp(l.clock)
	return s
}

// lineCategory returns the category of a new transfer line: none on half of
// the lines, a system category on one in eight, Groceries on the others.
func (l *guardsLedger) lineCategory() types.ID {
	switch n := l.rng.IntN(8); {
	case n < 4:
		return types.NilID
	case n == 4:
		return pick(l.rng, l.system)
	default:
		return l.groceries
	}
}

// newLine returns a random new line of parentID: a Groceries line on a
// quarter of the lines, else a transfer line to one of targets.
func (l *guardsLedger) newLine(parentID types.ID, targets []types.ID) *transaction.Split {
	if len(targets) == 0 || l.rng.IntN(4) == 0 {
		return l.line(parentID, types.NullableID{}, l.groceries, randomOutflow(l.rng))
	}
	target := types.NullableID{ID: pick(l.rng, targets), Valid: true}
	return l.line(parentID, target, l.lineCategory(), randomOutflow(l.rng))
}

func (l *guardsLedger) isSystem(id types.ID) bool {
	return slices.Contains(l.system, id)
}

// createStep makes a split of one to three lines, dated up to 20 days ago,
// and on one step in eight a transfer leg.
func (l *guardsLedger) createStep(beforeRows map[string]string) (undo.Command, string, string, func()) {
	parent := transaction.NewTransaction(l.checking, types.Today().AddDays(-l.rng.IntN(21)), types.ZeroMoney)
	var lines []*transaction.Split
	for range 1 + l.rng.IntN(3) {
		lines = append(lines, l.newLine(parent.ID, l.targets))
	}
	parent.Amount = linesTotal(lines)
	if l.rng.IntN(8) == 0 {
		parent.SetTransfer(types.NewID(), l.targets[1])
	}

	// The order of createWithSplits: the row's own checks, then the rules of
	// a transfer line before any write, then each line's target as it writes
	// the line's counterpart.
	want := ""
	switch {
	case parent.IsTransfer():
		want = "transfer-row"
	case slices.ContainsFunc(lines, func(s *transaction.Split) bool {
		return s.TransferAccountID.Valid && l.isSystem(s.CategoryID)
	}):
		want = "system-category"
	default:
		for _, s := range lines {
			if want = l.newCounterpartRefusal(s, parent.Date); want != "" {
				break
			}
		}
	}

	when := fmt.Sprintf("create of %s on %s", l.describeLines(lines), parent.Date)
	if parent.IsTransfer() {
		when += " as a transfer leg"
	}
	cmd := undo.NewCreateTransactionWithSplitsCommand(l.env.txnSvc, parent, lines)
	return cmd, want, when, func() {
		l.checkSplit(when, parent.ID)
		added := 1 + len(lines)
		for _, s := range lines {
			if s.TransferAccountID.Valid {
				added++
			}
		}
		l.checkRows(when, beforeRows, nil, nil, added)
	}
}

// newCounterpartRefusal is the refusal of a new counterpart of line on date:
// its target is closed, or opens after date.
func (l *guardsLedger) newCounterpartRefusal(line *transaction.Split, date types.Date) string {
	if !line.TransferAccountID.Valid {
		return ""
	}
	switch target := line.TransferAccountID.ID; {
	case l.rows.closed(target):
		return "closed"
	case date.Before(l.rows.opening(target)):
		return "before-opening"
	}
	return ""
}

// cascadeStep deletes or voids a split row, and so removes the counterpart of
// each of its transfer lines.
func (l *guardsLedger) cascadeStep(beforeRows map[string]string, void bool) (undo.Command, string, string, func()) {
	parentID := pick(l.rng, l.parents())
	splits := l.splits(parentID)
	want := ""
	for _, s := range splits {
		if want = l.counterpartWriteRefusal(s, false, false); want != "" {
			break
		}
	}

	gone := map[string]bool{}
	changed := map[string]bool{}
	for _, s := range splits {
		gone[s.ID.String()] = true
		if s.TransferAccountID.Valid {
			gone[l.counterpartID(s.TransferID.ID).String()] = true
		}
	}
	verb, cmd := "delete", undo.Command(undo.NewDeleteTransactionCommand(l.env.txnSvc, parentID))
	gone[parentID.String()] = true
	if void {
		verb, cmd = "void", undo.NewVoidTransactionCommand(l.env.txnSvc, parentID)
		delete(gone, parentID.String())
		changed[parentID.String()] = true
	}
	when := fmt.Sprintf("%s of %s", verb, l.describeLines(splits))
	return cmd, want, when, func() {
		if void {
			row, err := l.env.txnSvc.GetByID(l.t.Context(), parentID)
			if err != nil {
				l.t.Fatalf("%s: read the parent: %v", when, err)
			}
			if !row.IsVoid() || !row.Amount.IsZero() {
				l.t.Fatalf("%s: the parent is %s %s, want void with zero", when, row.Status, row.Amount)
			}
		}
		l.checkRows(when, beforeRows, gone, changed, 0)
	}
}

// counterpartWriteRefusal is the refusal of a write of the counterpart of the
// transfer line s: a delete, else a mirror of a new amount (amountChanged) or
// of a new category only. A void bank counterpart refuses a mirror, a
// reconciled counterpart refuses any write, and so does one in a closed
// account. A mirror of a category only does not touch an investment
// counterpart.
func (l *guardsLedger) counterpartWriteRefusal(s *transaction.Split, mirror, amountChanged bool) string {
	if !s.TransferAccountID.Valid {
		return ""
	}
	cp := l.rows.counterpart(s.TransferID.ID)
	if l.isInv[s.TransferAccountID.ID] && mirror && !amountChanged {
		return ""
	}
	switch {
	case mirror && l.counterpartVoid(s.TransferID.ID):
		return "void"
	case cp.reconciled:
		return "reconciled"
	case l.rows.closed(cp.accountID):
		return "closed"
	}
	return ""
}

// editStep edits the lines of a split row: it keeps some lines (with a new
// amount or category, or as they are), removes the others and adds new ones.
// A kept transfer line keeps its transfer_id and its target. A new transfer
// line goes only to a target that no removed line goes to, so that it does
// not take the place of a removed line: then the model knows which lines
// ReplaceSplits keeps, removes and adds.
func (l *guardsLedger) editStep(beforeRows map[string]string) (undo.Command, string, string, func()) {
	t := l.t
	parentID := pick(l.rng, l.parents())
	before, err := l.env.txnSvc.GetByID(l.t.Context(), parentID)
	if err != nil {
		t.Fatalf("read the parent: %v", err)
	}
	old := l.splits(parentID)

	var (
		lines   []*transaction.Split
		removed []*transaction.Split
		changed []*transaction.Split // kept transfer lines whose amount or category changed
		amounts = map[*transaction.Split]bool{}
		cats    = map[*transaction.Split]bool{}
	)
	blocked := map[types.ID]bool{}
	for _, s := range old {
		if l.rng.IntN(3) == 0 {
			removed = append(removed, s)
			if s.TransferAccountID.Valid {
				blocked[s.TransferAccountID.ID] = true
			}
			continue
		}
		kept := l.line(parentID, s.TransferAccountID, s.CategoryID, s.Amount)
		kept.TransferID = s.TransferID
		if l.rng.IntN(3) == 0 {
			kept.Amount = randomOutflow(l.rng)
		}
		if s.TransferAccountID.Valid && l.rng.IntN(3) == 0 {
			kept.CategoryID = pick(l.rng, []types.ID{types.NilID, l.groceries, pick(l.rng, l.system)})
		}
		amountChanged := !kept.Amount.Equal(s.Amount)
		categoryChanged := kept.CategoryID != s.CategoryID
		if s.TransferAccountID.Valid && (amountChanged || categoryChanged) {
			changed = append(changed, kept)
			amounts[kept], cats[kept] = amountChanged, categoryChanged
		}
		lines = append(lines, kept)
	}
	var free []types.ID
	for _, id := range l.targets {
		if !blocked[id] {
			free = append(free, id)
		}
	}
	var added []*transaction.Split
	for range l.rng.IntN(3) {
		s := l.newLine(parentID, free)
		lines = append(lines, s)
		if s.TransferAccountID.Valid {
			added = append(added, s)
		}
	}
	if len(lines) == 0 {
		lines = append(lines, l.line(parentID, types.NullableID{}, l.groceries, randomOutflow(l.rng)))
	}
	after := *before
	after.Amount = linesTotal(lines)

	// The order of replaceSplits: each removed counterpart, each changed one,
	// each added line's target, then the rules of a transfer line, then, as
	// it writes, each added counterpart's opening date.
	want := ""
	for _, s := range removed {
		if want == "" {
			want = l.counterpartWriteRefusal(s, false, false)
		}
	}
	for _, s := range changed {
		if want == "" {
			want = l.counterpartWriteRefusal(s, true, amounts[s])
		}
	}
	for _, s := range added {
		if want == "" && l.rows.closed(s.TransferAccountID.ID) {
			want = "closed"
		}
	}
	if want == "" {
		for _, s := range added {
			if l.isSystem(s.CategoryID) {
				want = "system-category"
			}
		}
		for _, s := range changed {
			if cats[s] && l.isSystem(s.CategoryID) {
				want = "system-category"
			}
		}
	}
	for _, s := range added {
		if want == "" && before.Date.Before(l.rows.opening(s.TransferAccountID.ID)) {
			want = "before-opening"
		}
	}

	when := fmt.Sprintf("edit of %s on %s to %s (removed %d, changed %d, added %d)",
		l.describeLines(old), before.Date, l.describeLines(lines), len(removed), len(changed), len(added))
	// An edit writes every line again under its new row ID, so each old line
	// is gone and each new line is added, with the counterpart of each added
	// transfer line. The counterpart of a removed line is gone, and that of a
	// changed line changes.
	gone := map[string]bool{}
	for _, s := range old {
		gone[s.ID.String()] = true
	}
	for _, s := range removed {
		if s.TransferAccountID.Valid {
			gone[l.counterpartID(s.TransferID.ID).String()] = true
		}
	}
	mayChange := map[string]bool{parentID.String(): true}
	for _, s := range changed {
		mayChange[l.counterpartID(s.TransferID.ID).String()] = true
	}
	cmd := undo.NewEditTransactionWithSplitsCommand(l.env.txnSvc, &after, lines)
	return cmd, want, when, func() {
		l.checkSplit(when, parentID)
		l.checkRows(when, beforeRows, gone, mayChange, len(lines)+len(added))
	}
}

// transferRowStep gives splits to a leg of the whole transfer or to a bank
// counterpart. ReplaceSplits must refuse it: the row's own state first (void,
// reconciled, a closed account), then the link.
func (l *guardsLedger) transferRowStep(step int, beforeTables string) {
	t := l.t
	candidates := slices.Clone(l.legs)
	candidates = append(candidates, l.rows.counterparts("transactions")...)
	id := pick(l.rng, candidates)
	row, err := l.env.txnSvc.GetByID(l.t.Context(), id)
	if err != nil {
		t.Fatalf("read the row: %v", err)
	}
	split := l.line(id, types.NullableID{}, l.groceries, row.Amount)
	if row.Amount.IsZero() {
		split.Amount = types.MustNewMoney("-1.00")
	}

	want := "transfer-row"
	if slices.Contains(l.rows.counterparts("transactions"), id) {
		want = "counterpart"
	}
	switch {
	case row.IsVoid():
		want = "void"
	case row.IsReconciled():
		want = "reconciled"
	case l.rows.closed(row.AccountID):
		want = "closed"
	}
	when := fmt.Sprintf("step %d: splits for %s row %s", step, want, describeRow(row))
	err = l.env.txnSvc.ReplaceSplits(l.t.Context(), id, []*transaction.Split{split})
	if got := guardRefusal(err); got != want {
		t.Fatalf("%s: error = %v (%s), want the %s refusal", when, err, got, want)
	}
	assertLedgerTables(t, l.env.database, beforeTables, when+": a refused step wrote")
}

// splits returns the lines of parentID in the order that the service reads
// them.
func (l *guardsLedger) splits(parentID types.ID) []*transaction.Split {
	splits, err := l.env.txnSvc.GetSplits(l.t.Context(), parentID)
	if err != nil {
		l.t.Fatalf("read splits: %v", err)
	}
	return splits
}

func (l *guardsLedger) counterpartID(transferID types.ID) types.ID {
	ids := l.rows.ids(`SELECT CAST(id AS VARCHAR) FROM transactions WHERE transfer_id = CAST(? AS UUID)
		UNION ALL SELECT CAST(id AS VARCHAR) FROM investment_transactions WHERE transfer_id = CAST(? AS UUID)`,
		transferID.String(), transferID.String())
	if len(ids) != 1 {
		l.t.Fatalf("the line %s has %d counterparts, want 1", transferID, len(ids))
	}
	return ids[0]
}

func (l *guardsLedger) counterpartVoid(transferID types.ID) bool {
	return len(l.rows.ids(`SELECT CAST(id AS VARCHAR) FROM transactions
		WHERE transfer_id = CAST(? AS UUID) AND status = 'void'`, transferID.String())) > 0
}

// checkSplit checks that each transfer line of parentID has one counterpart,
// in its target and for the line's amount negated (zero when it is void), and
// that a bank counterpart carries the line's category.
func (l *guardsLedger) checkSplit(when string, parentID types.ID) {
	t := l.t
	for _, s := range l.splits(parentID) {
		if !s.TransferAccountID.Valid {
			continue
		}
		cpID := l.counterpartID(s.TransferID.ID)
		cp := l.rows.counterpart(s.TransferID.ID)
		if cp.accountID != s.TransferAccountID.ID {
			t.Fatalf("%s: the counterpart of a line to %s is in %s", when, s.TransferAccountID.ID, cp.accountID)
		}
		if l.isInv[s.TransferAccountID.ID] {
			row, err := l.invRepo.GetByID(l.t.Context(), cpID)
			if err != nil {
				t.Fatalf("%s: read the investment counterpart: %v", when, err)
			}
			if !row.TotalAmount.Equal(s.Amount.Neg()) {
				t.Fatalf("%s: the investment counterpart holds %s, want %s", when, row.TotalAmount, s.Amount.Neg())
			}
			continue
		}
		row, err := l.env.txnSvc.GetByID(l.t.Context(), cpID)
		if err != nil {
			t.Fatalf("%s: read the bank counterpart: %v", when, err)
		}
		want := s.Amount.Neg()
		if row.IsVoid() {
			want = types.ZeroMoney
		}
		if !row.Amount.Equal(want) {
			t.Fatalf("%s: the bank counterpart (%s) holds %s, want %s", when, row.Status, row.Amount, want)
		}
		if !row.IsVoid() && row.CategoryID != s.NullableCategoryID() {
			t.Fatalf("%s: the bank counterpart has category %v, want the line's %v", when, row.CategoryID, s.NullableCategoryID())
		}
	}
}

// checkRows checks the rows after a step against beforeRows, the rows before
// it: each row in gone is gone, each row in changed can have changed, every
// other row is as it was, and the step added added rows.
func (l *guardsLedger) checkRows(when string, beforeRows map[string]string, gone, changed map[string]bool, added int) {
	t := l.t
	afterRows := l.rows.rowsByID()
	kept := 0
	for _, id := range slices.Sorted(maps.Keys(beforeRows)) {
		now, ok := afterRows[id]
		switch {
		case gone[id] && ok:
			t.Fatalf("%s: a row that the step removes is still there: %s", when, now)
		case gone[id]:
			continue
		case !ok:
			t.Fatalf("%s: a row that the step must keep is gone: %s", when, beforeRows[id])
		case !changed[id] && now != beforeRows[id]:
			t.Fatalf("%s: a row that the step must not touch changed:\nwas %s\nnow %s", when, beforeRows[id], now)
		}
		kept++
	}
	if len(afterRows) != kept+added {
		t.Fatalf("%s: %d rows after the step, want %d kept and %d added", when, len(afterRows), kept, added)
	}
}

// describeLines names each line for a failure message.
func (l *guardsLedger) describeLines(lines []*transaction.Split) string {
	var out []string
	for _, s := range lines {
		switch {
		case !s.TransferAccountID.Valid:
			out = append(out, "categorized "+s.Amount.String())
		default:
			cat := "no category"
			switch {
			case l.isSystem(s.CategoryID):
				cat = "a system category"
			case !s.CategoryID.IsNil():
				cat = "a category"
			}
			out = append(out, fmt.Sprintf("line %s to %s with %s", s.Amount, s.TransferAccountID.ID, cat))
		}
	}
	return fmt.Sprintf("%v", out)
}

// guardRefusal names the refusal that err is, in the words of the model.
func guardRefusal(err error) string {
	var (
		beforeOpening *account.DateBeforeOpeningError
		reconciled    *transaction.IsReconciledError
		void          *transaction.IsVoidError
		closed        *account.AccountClosedError
		system        *transaction.SystemCategoryTransferError
		leg           *transaction.IsTransferError
		counterpart   *transaction.SplitLineCounterpartError
	)
	switch {
	case err == nil:
		return "no"
	case errors.As(err, &beforeOpening):
		return "before-opening"
	case errors.As(err, &reconciled):
		return "reconciled"
	case errors.As(err, &void):
		return "void"
	case errors.As(err, &closed):
		return "closed"
	case errors.As(err, &system):
		return "system-category"
	case errors.As(err, &leg):
		return "transfer-row"
	case errors.As(err, &counterpart):
		return "counterpart"
	default:
		return "another"
	}
}
