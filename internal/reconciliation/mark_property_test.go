package reconciliation

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// markCase is one random ledger of TestReconcileMark_Property: the account
// that the session reconciles, another account, and the rows of both. The
// rows are plain rows, the legs of transfers between the two accounts (some
// void, and some with the other leg made void as an old file can have it),
// and the counterparts of split transfer lines whose parent is in the other
// account. status is the model of each row's status.
type markCase struct {
	svc     *Service
	acct    *account.Account
	other   *account.Account
	rows    map[types.ID]*transaction.Transaction
	order   []types.ID
	partner map[types.ID]types.ID // the other leg of a whole transfer
	status  map[types.ID]transaction.Status

	active       bool
	balance      types.Money
	acctClosed   bool
	outcomesSeen map[string]int
}

// markOutcome is what the model expects from one call.
type markOutcome struct {
	errKind    string // rowsOutcome kinds, and "no-session", "reconciled", "void-leg"
	errID      types.ID
	changed    []types.ID
	unchanged  int
	reconciled int
}

func newMarkCase(t *testing.T, rng *rand.Rand) *markCase {
	t.Helper()
	svc, txnSvc, acctRepo := createTestReconciliationService(t)
	c := &markCase{
		svc:          svc,
		acct:         createTestCheckingAccount(t, acctRepo, "Contoso Checking", "1000.00"),
		other:        createTestCheckingAccount(t, acctRepo, "Cedar Bank Checking", "500.00"),
		outcomesSeen: map[string]int{},
	}
	randomStatus := func() transaction.Status {
		return []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared, transaction.StatusReconciled}[rng.IntN(3)]
	}
	randomDate := func() types.Date {
		return rowsStatementDate.AddDays(rowsDayOffsets[rng.IntN(len(rowsDayOffsets))])
	}
	setStatus := func(id types.ID, s transaction.Status) {
		if err := svc.txnRepo.UpdateStatus(t.Context(), id, s); err != nil {
			t.Fatalf("set status: %v", err)
		}
	}

	// Plain rows of each status in both accounts.
	plain := &rowsCase{svc: svc, txnRepo: svc.txnRepo, rows: map[types.ID]*transaction.Transaction{}}
	plain.addRows(t, rng, c.acct, 3+rng.IntN(5))
	plain.addRows(t, rng, c.other, 1+rng.IntN(3))

	// Transfers between the two accounts, either way.
	for range 1 + rng.IntN(4) {
		from, to := c.acct, c.other
		if rng.IntN(2) == 0 {
			from, to = to, from
		}
		res, err := svc.transferSvc.Create(t.Context(), transfer.Spec{
			FromAccountID: from.ID, ToAccountID: to.ID, Date: randomDate(),
			Amount: randomRowAmount(rng).Abs(),
		})
		if err != nil {
			t.Fatalf("create transfer: %v", err)
		}
		switch rng.IntN(6) {
		case 0: // a void transfer: both legs void, at $0
			if _, err := svc.transferSvc.Void(t.Context(), res.TransferID); err != nil {
				t.Fatalf("void transfer: %v", err)
			}
		case 1: // an old file: the leg in the other account is void alone
			otherLeg := res.From.RowID
			if res.From.AccountID == c.acct.ID {
				otherLeg = res.To.RowID
			}
			setStatus(otherLeg, transaction.StatusVoid)
		default:
			setStatus(res.From.RowID, randomStatus())
			setStatus(res.To.RowID, randomStatus())
		}
	}

	// Split rows in the other account with a transfer line to the account:
	// each line's counterpart is a row of the account.
	if rng.IntN(3) > 0 {
		catRepo := category.NewRepository(svc.db)
		salary := category.NewCategory("Salary", category.TypeIncome)
		saving := category.NewCategory("Savings Contribution", category.TypeExpense)
		for _, cat := range []*category.Category{salary, saving} {
			if err := catRepo.Create(t.Context(), cat); err != nil {
				t.Fatalf("create category: %v", err)
			}
		}
		for range 1 + rng.IntN(2) {
			line := randomRowAmount(rng).Abs()
			parent := transaction.NewTransaction(c.other.ID, randomDate(), types.MustNewMoney("1000.00"))
			earnings := transaction.NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00").Add(line))
			xfer := transaction.NewSplit(parent.ID, saving.ID, line.Neg())
			xfer.TransferAccountID = types.NullableID{ID: c.acct.ID, Valid: true}
			if err := txnSvc.CreateWithSplits(t.Context(), parent, []*transaction.Split{earnings, xfer}); err != nil {
				t.Fatalf("create split row: %v", err)
			}
			setStatus(parent.ID, randomStatus())
		}
		// The counterparts get random statuses in reload's pass below.
	}

	c.reload(t)
	for _, id := range c.order {
		txn := c.rows[id]
		if txn.AccountID == c.acct.ID && txn.TransferID.Valid && c.partner[id] == (types.ID{}) {
			setStatus(id, randomStatus()) // a split line's counterpart
		}
	}
	c.reload(t)
	return c
}

// reload reads every row on file into the model.
func (c *markCase) reload(t *testing.T) {
	t.Helper()
	rows, err := c.svc.q().QueryContext(t.Context(), `SELECT CAST(id AS VARCHAR) FROM transactions ORDER BY date, created_at, id`)
	if err != nil {
		t.Fatalf("list rows: %v", err)
	}
	var ids []types.ID
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, types.MustParseID(s))
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	c.rows = make(map[types.ID]*transaction.Transaction, len(ids))
	c.status = make(map[types.ID]transaction.Status, len(ids))
	c.partner = make(map[types.ID]types.ID)
	c.order = ids
	byTransfer := make(map[types.ID][]types.ID)
	for _, id := range ids {
		txn, err := c.svc.txnRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("read row: %v", err)
		}
		c.rows[id] = txn
		c.status[id] = txn.Status
		if txn.TransferID.Valid {
			byTransfer[txn.TransferID.ID] = append(byTransfer[txn.TransferID.ID], id)
		}
	}
	for _, legs := range byTransfer {
		if len(legs) == 2 {
			c.partner[legs[0]], c.partner[legs[1]] = legs[1], legs[0]
		}
	}
}

func (c *markCase) isCandidate(id types.ID) bool {
	txn := c.rows[id]
	s := c.status[id]
	return txn.AccountID == c.acct.ID &&
		(s == transaction.StatusUncleared || s == transaction.StatusCleared) &&
		!txn.Date.After(rowsStatementDate)
}

// modelProgress gives the Progress of the session from the model.
func (c *markCase) modelProgress() Progress {
	total := c.acct.OpeningBalance
	n := 0
	for _, id := range c.order {
		txn := c.rows[id]
		if txn.AccountID != c.acct.ID {
			continue
		}
		if c.status[id] == transaction.StatusReconciled ||
			(c.isCandidate(id) && c.status[id] == transaction.StatusCleared) {
			total = total.Add(txn.Amount)
		}
		if c.isCandidate(id) && c.status[id] == transaction.StatusCleared {
			n++
		}
	}
	return Progress{ClearedCount: n, ClearedTotal: total, Difference: c.balance.Sub(total)}
}

// modelMark gives the outcome of MarkCleared (target cleared) or
// UnmarkCleared (target uncleared) on ids.
func (c *markCase) modelMark(ids []types.ID, target transaction.Status) markOutcome {
	if !c.active {
		return markOutcome{errKind: "no-session"}
	}
	if c.acctClosed {
		return markOutcome{errKind: "closed"}
	}
	var out markOutcome
	var open []types.ID
	seen := map[types.ID]bool{}
	for _, id := range ids {
		txn, ok := c.rows[id]
		switch {
		case !ok:
			return markOutcome{errKind: "not-found", errID: id}
		case txn.AccountID != c.acct.ID:
			return markOutcome{errKind: "other-account", errID: id}
		case c.status[id] == transaction.StatusReconciled:
			if target == transaction.StatusUncleared {
				return markOutcome{errKind: "reconciled", errID: id}
			}
			if !seen[id] {
				seen[id] = true
				out.reconciled++
			}
			continue
		case c.status[id] == transaction.StatusVoid:
			return markOutcome{errKind: "void", errID: id}
		case txn.Date.After(rowsStatementDate):
			return markOutcome{errKind: "after-statement", errID: id}
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		open = append(open, id)
	}
	for _, id := range open {
		if c.status[id] == target {
			out.unchanged++
			continue
		}
		if p, ok := c.partner[id]; ok && c.status[p] == transaction.StatusVoid {
			return markOutcome{errKind: "void-leg", errID: p}
		}
		out.changed = append(out.changed, id)
	}
	return out
}

// modelFinish gives the outcome of FinishCleared: the rows that it
// reconciles, or its refusal.
func (c *markCase) modelFinish(force bool) markOutcome {
	if !c.active {
		return markOutcome{errKind: "no-session"}
	}
	if c.acctClosed {
		return markOutcome{errKind: "closed"}
	}
	if !c.modelProgress().Difference.IsZero() && !force {
		return markOutcome{errKind: "difference"}
	}
	var out markOutcome
	for _, id := range c.order {
		if c.isCandidate(id) && c.status[id] == transaction.StatusCleared {
			out.changed = append(out.changed, id)
		}
	}
	return out
}

// randomIDs gives the rows of a mark or an unmark. In clean mode they are the
// candidates of the account, and for a mark (withReconciled) its reconciled
// rows too; otherwise any row of either account, and a row that is not on
// file, can be in the list. Either way a row can be in the list twice.
func (c *markCase) randomIDs(rng *rand.Rand, clean, withReconciled bool) []types.ID {
	var ids []types.ID
	for _, id := range c.order {
		allowed := c.isCandidate(id) ||
			(withReconciled && c.rows[id].AccountID == c.acct.ID && c.status[id] == transaction.StatusReconciled)
		if (clean && !allowed) || rng.IntN(3) > 0 {
			continue
		}
		ids = append(ids, id)
		if rng.IntN(8) == 0 {
			ids = append(ids, id)
		}
	}
	if !clean && rng.IntN(3) == 0 {
		ids = append(ids, types.NewID())
	}
	rng.Shuffle(len(ids), func(i, j int) { ids[i], ids[j] = ids[j], ids[i] })
	return ids
}

// checkMarkErr fails unless err is the refusal that want names.
func checkMarkErr(t *testing.T, call string, err error, want markOutcome) {
	t.Helper()
	switch want.errKind {
	case "no-session":
		if _, ok := errors.AsType[*NoActiveError](err); !ok {
			t.Fatalf("%s: error = %T %v, want NoActiveError", call, err, err)
		}
	case "reconciled":
		e, ok := errors.AsType[*transaction.IsReconciledError](err)
		if !ok || e.ID != want.errID.String() {
			t.Fatalf("%s: error = %T %v, want IsReconciledError for %s", call, err, err, want.errID)
		}
	case "void-leg":
		e, ok := errors.AsType[*transfer.VoidLegError](err)
		if !ok || e.RowID != want.errID {
			t.Fatalf("%s: error = %T %v, want VoidLegError naming %s", call, err, err, want.errID)
		}
	default:
		checkErr(t, call, err, rowsOutcome{errKind: want.errKind, errID: want.errID})
	}
}

// checkFile compares every row's status, and the session, with the model.
func (c *markCase) checkFile(t *testing.T, step string) {
	t.Helper()
	for _, id := range c.order {
		txn, err := c.svc.txnRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("%s: read row %s: %v", step, id, err)
		}
		if txn.Status != c.status[id] {
			t.Fatalf("%s: row %s is %s, want %s", step, id, txn.Status, c.status[id])
		}
	}
	session, err := c.svc.GetActiveSession(t.Context(), c.acct.ID)
	if err != nil {
		t.Fatalf("%s: read session: %v", step, err)
	}
	if (session != nil) != c.active {
		t.Fatalf("%s: active session %v, want %v", step, session != nil, c.active)
	}

	status, err := c.svc.GetReconciliationStatus(t.Context(), c.acct.ID)
	if err != nil {
		t.Fatalf("%s: GetReconciliationStatus: %v", step, err)
	}
	if c.active {
		checkProgress(t, step+": status", status.Progress, c.modelProgress())
		n := 0
		for _, id := range c.order {
			if c.isCandidate(id) {
				n++
			}
		}
		if status.CandidateCount != n {
			t.Fatalf("%s: CandidateCount %d, want %d", step, status.CandidateCount, n)
		}
	}
}

func checkProgress(t *testing.T, step string, got, want Progress) {
	t.Helper()
	if got.ClearedCount != want.ClearedCount || !got.ClearedTotal.Equal(want.ClearedTotal) || !got.Difference.Equal(want.Difference) {
		t.Fatalf("%s: progress %+v, want %+v", step, got, want)
	}
}

// TestReconcileMark_Property runs random sequences of start, mark, unmark and
// finish (HIGH-43) on random ledgers in two accounts: plain rows of each
// status dated before, on and after the statement date, the legs of
// transfers between the accounts (void ones, and ones whose other leg is void
// alone, as an old file can have them), and the counterparts of split
// transfer lines whose parent is in the other account. Sometimes the
// reconciled account, or the other account, is closed. A model gives each
// outcome. A refusal writes nothing. A mark sets exactly the rows that it
// names cleared and an unmark sets them uncleared, each once, and change no
// other row, also not the other leg of a transfer; each reports the counts
// and the session's progress. A finish reconciles exactly the cleared rows
// that the session offers and completes the session. After each step every
// status on file and the reported progress match the model.
func TestReconcileMark_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(40) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 0x43a1))
			c := newMarkCase(t, rng)
			defer func() {
				for k, n := range c.outcomesSeen {
					seen[k] += n
				}
			}()

			start := func(step string) {
				balance := c.modelProgress().ClearedTotal
				if rng.IntN(3) == 0 {
					balance = balance.Add(randomRowAmount(rng))
				}
				_, err := c.svc.StartReconciliation(t.Context(), c.acct.ID, rowsStatementDate, balance)
				if c.acctClosed {
					checkMarkErr(t, step, err, markOutcome{errKind: "closed"})
					c.outcomesSeen["start:closed"]++
					return
				}
				if err != nil {
					t.Fatalf("%s: StartReconciliation: %v", step, err)
				}
				c.active, c.balance = true, balance
			}
			start("start")
			if rng.IntN(6) == 0 {
				c.acct.Close(rowsStatementDate)
				if err := c.svc.accountRepo.Update(t.Context(), c.acct); err != nil {
					t.Fatal(err)
				}
				c.acctClosed = true
			}
			if rng.IntN(4) == 0 {
				c.other.Close(rowsStatementDate)
				if err := c.svc.accountRepo.Update(t.Context(), c.other); err != nil {
					t.Fatal(err)
				}
			}
			c.checkFile(t, "setup")

			for step := range 6 + rng.IntN(6) {
				name := fmt.Sprintf("step %d", step)
				switch op := rng.IntN(10); {
				case op < 7: // mark (0-3), unmark (4-6)
					target := transaction.StatusCleared
					verb := "mark"
					if op >= 4 {
						target, verb = transaction.StatusUncleared, "unmark"
					}
					ids := c.randomIDs(rng, rng.IntN(3) > 0, verb == "mark")
					want := c.modelMark(ids, target)
					var res *MarkResult
					var err error
					if verb == "mark" {
						res, err = c.svc.MarkCleared(t.Context(), c.acct.ID, ids)
					} else {
						res, err = c.svc.UnmarkCleared(t.Context(), c.acct.ID, ids)
					}
					name += " " + verb
					if want.errKind != "" {
						checkMarkErr(t, name, err, want)
						c.outcomesSeen[verb+":"+want.errKind]++
						break
					}
					if err != nil {
						t.Fatalf("%s: error = %v, want success", name, err)
					}
					for _, id := range want.changed {
						c.status[id] = target
					}
					if res.Changed != len(want.changed) || res.Unchanged != want.unchanged || res.Reconciled != want.reconciled {
						t.Fatalf("%s: result %+v, want changed %d unchanged %d reconciled %d",
							name, res, len(want.changed), want.unchanged, want.reconciled)
					}
					checkProgress(t, name, res.Progress, c.modelProgress())
					if len(want.changed) > 0 {
						c.outcomesSeen[verb+":changed"]++
					} else {
						c.outcomesSeen[verb+":no-change"]++
					}
				case op < 9: // finish
					force := rng.IntN(3) == 0
					if !force && c.active && rng.IntN(2) == 0 {
						start(name + " restart") // a balance that matches
					}
					want := c.modelFinish(force)
					_, n, err := c.svc.FinishCleared(t.Context(), c.acct.ID, force)
					name += " finish"
					if want.errKind != "" {
						checkMarkErr(t, name, err, want)
						c.outcomesSeen["finish:"+want.errKind]++
						break
					}
					if err != nil {
						t.Fatalf("%s: error = %v, want success", name, err)
					}
					if n != len(want.changed) {
						t.Fatalf("%s: reconciled %d rows, want %d", name, n, len(want.changed))
					}
					for _, id := range want.changed {
						c.status[id] = transaction.StatusReconciled
					}
					c.active = false
					c.outcomesSeen["finish:ok"]++
				default:
					start(name + " start")
				}
				c.checkFile(t, name)
			}
		})
	}

	t.Logf("outcomes: %v", seen)
	// Each outcome must come up, so that each rule is tested.
	for _, kind := range []string{
		"mark:changed", "mark:no-change", "unmark:changed", "unmark:no-change",
		"mark:no-session", "mark:closed", "mark:not-found", "mark:other-account", "mark:void",
		"mark:after-statement", "mark:void-leg", "unmark:reconciled",
		"finish:ok", "finish:difference", "finish:no-session", "finish:closed",
	} {
		if seen[kind] == 0 {
			t.Errorf("outcome %s never came up", kind)
		}
	}
}
