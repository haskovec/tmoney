package reconciliation

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// rowsStatementDate is the statement date of every session in
// TestReconcileRows_Property. Each row is dated on one of rowsDayOffsets
// days from it, so rows before, on and after the statement date are all
// frequent.
var rowsStatementDate = types.NewDate(2024, 3, 31)

var rowsDayOffsets = []int{-20, -1, 0, 1, 10}

var rowsStatuses = []transaction.Status{
	transaction.StatusUncleared,
	transaction.StatusCleared,
	transaction.StatusReconciled,
	transaction.StatusVoid,
}

// rowsCase is one random ledger of TestReconcileRows_Property: the account
// that the session reconciles, another account, and the rows of both as
// written.
type rowsCase struct {
	svc      *Service
	txnRepo  *transaction.Repository
	acctRepo *account.Repository
	acct     *account.Account
	other    *account.Account
	rows     map[types.ID]*transaction.Transaction
	order    []types.ID
}

// rowsOutcome is what the model expects from one call: the kind of the
// error and the row that it names, or the total and the rows that a finish
// marks reconciled.
type rowsOutcome struct {
	errKind string // "", "not-found", "other-account", "void", "after-statement", "closed", "difference"
	errID   types.ID
	total   types.Money
	marked  []types.ID
}

func randomRowAmount(rng *rand.Rand) types.Money {
	cents := int64(1 + rng.IntN(50_000))
	if rng.IntN(3) > 0 {
		cents = -cents
	}
	return types.NewMoneyFromDecimal(alpacadecimal.New(cents, -2))
}

// addRows writes n rows in acct with random dates, amounts and statuses. A
// void row has a zero amount, as a void leaves it.
func (c *rowsCase) addRows(t *testing.T, rng *rand.Rand, acct *account.Account, n int) {
	t.Helper()
	for range n {
		date := rowsStatementDate.AddDays(rowsDayOffsets[rng.IntN(len(rowsDayOffsets))])
		status := rowsStatuses[rng.IntN(len(rowsStatuses))]
		amount := randomRowAmount(rng)
		if status == transaction.StatusVoid {
			amount = types.ZeroMoney
		}
		txn := transaction.NewTransaction(acct.ID, date, amount)
		txn.SetStatus(status)
		if err := c.txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("create row: %v", err)
		}
		c.rows[txn.ID] = txn
		c.order = append(c.order, txn.ID)
	}
}

func newRowsCase(t *testing.T, rng *rand.Rand) *rowsCase {
	t.Helper()
	svc, _, acctRepo := createTestReconciliationService(t)
	c := &rowsCase{
		svc:      svc,
		txnRepo:  svc.txnRepo,
		acctRepo: acctRepo,
		acct:     createTestCheckingAccount(t, acctRepo, "Contoso Checking", "1000.00"),
		other:    createTestCheckingAccount(t, acctRepo, "Cedar Bank Checking", "500.00"),
		rows:     make(map[types.ID]*transaction.Transaction),
	}
	c.addRows(t, rng, c.acct, 3+rng.IntN(5))
	c.addRows(t, rng, c.other, 1+rng.IntN(4))
	return c
}

// isCandidate reports whether a row is one that the session offers:
// a row of the account, not reconciled or void, dated on or before the
// statement date.
func (c *rowsCase) isCandidate(txn *transaction.Transaction) bool {
	return txn.AccountID == c.acct.ID &&
		(txn.Status == transaction.StatusUncleared || txn.Status == transaction.StatusCleared) &&
		!txn.Date.After(rowsStatementDate)
}

// randomChecked gives the rows that the user checks. In clean mode they are
// candidates and reconciled rows of the account only, so a finish can
// succeed; otherwise any row of either account, and a row that is not on
// file, can be in the list. Either way a row can be in the list twice.
func (c *rowsCase) randomChecked(rng *rand.Rand, clean bool) []types.ID {
	var checked []types.ID
	for _, id := range c.order {
		txn := c.rows[id]
		switch {
		case clean && (c.isCandidate(txn) || (txn.AccountID == c.acct.ID && txn.IsReconciled())):
			if rng.IntN(3) > 0 {
				checked = append(checked, id)
			}
		case !clean && txn.AccountID == c.acct.ID:
			if rng.IntN(2) == 0 {
				checked = append(checked, id)
			}
		case !clean:
			if rng.IntN(5) == 0 {
				checked = append(checked, id)
			}
		}
	}
	if !clean && rng.IntN(8) == 0 {
		checked = append(checked, types.NewID())
	}
	if len(checked) > 0 && rng.IntN(4) == 0 {
		checked = append(checked, checked[rng.IntN(len(checked))])
	}
	rng.Shuffle(len(checked), func(i, j int) { checked[i], checked[j] = checked[j], checked[i] })
	return checked
}

// modelRows applies the row rules to the checked list in order. It gives the
// first refusal, else the rows that a finish marks (each once) and their sum.
func (c *rowsCase) modelRows(checked []types.ID) (rowsOutcome, types.Money) {
	sum := types.ZeroMoney
	var marked []types.ID
	seen := make(map[types.ID]bool)
	for _, id := range checked {
		txn, ok := c.rows[id]
		switch {
		case !ok:
			return rowsOutcome{errKind: "not-found", errID: id}, sum
		case txn.AccountID != c.acct.ID:
			return rowsOutcome{errKind: "other-account", errID: id}, sum
		case txn.IsReconciled():
			continue
		case txn.IsVoid():
			return rowsOutcome{errKind: "void", errID: id}, sum
		case txn.Date.After(rowsStatementDate):
			return rowsOutcome{errKind: "after-statement", errID: id}, sum
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		sum = sum.Add(txn.Amount)
		marked = append(marked, id)
	}
	return rowsOutcome{marked: marked}, sum
}

// reconciledSum is the sum of the rows of the account that are reconciled
// before the finish.
func (c *rowsCase) reconciledSum() types.Money {
	sum := types.ZeroMoney
	for _, txn := range c.rows {
		if txn.AccountID == c.acct.ID && txn.IsReconciled() {
			sum = sum.Add(txn.Amount)
		}
	}
	return sum
}

func (c *rowsCase) modelTotal(checked []types.ID) rowsOutcome {
	out, sum := c.modelRows(checked)
	if out.errKind != "" {
		return out
	}
	out.total = c.acct.OpeningBalance.Add(c.reconciledSum()).Add(sum)
	return out
}

func (c *rowsCase) modelFinish(checked []types.ID, closed, force bool, balance types.Money) rowsOutcome {
	if closed {
		return rowsOutcome{errKind: "closed"}
	}
	out := c.modelTotal(checked)
	if out.errKind != "" {
		return out
	}
	if !balance.Sub(out.total).IsZero() && !force {
		return rowsOutcome{errKind: "difference"}
	}
	return out
}

// checkErr fails unless err is the refusal that want names.
func checkErr(t *testing.T, call string, err error, want rowsOutcome) {
	t.Helper()
	if want.errKind == "" {
		if err != nil {
			t.Fatalf("%s: error = %v, want success", call, err)
		}
		return
	}
	if err == nil {
		t.Fatalf("%s: success, want %s refusal (row %s)", call, want.errKind, want.errID)
	}
	var gotID string
	switch want.errKind {
	case "not-found":
		e, ok := errors.AsType[*dberrors.NotFoundError](err)
		if !ok {
			t.Fatalf("%s: error = %T %v, want NotFoundError", call, err, err)
		}
		gotID = e.ID
	case "other-account":
		e, ok := errors.AsType[*RowInOtherAccountError](err)
		if !ok {
			t.Fatalf("%s: error = %T %v, want RowInOtherAccountError", call, err, err)
		}
		gotID = e.TxnID
	case "void":
		e, ok := errors.AsType[*transaction.IsVoidError](err)
		if !ok {
			t.Fatalf("%s: error = %T %v, want IsVoidError", call, err, err)
		}
		gotID = e.ID
	case "after-statement":
		e, ok := errors.AsType[*RowAfterStatementError](err)
		if !ok {
			t.Fatalf("%s: error = %T %v, want RowAfterStatementError", call, err, err)
		}
		gotID = e.TxnID
	case "closed":
		if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
			t.Fatalf("%s: error = %T %v, want AccountClosedError", call, err, err)
		}
		return
	case "difference":
		if _, ok := errors.AsType[*DifferenceError](err); !ok {
			t.Fatalf("%s: error = %T %v, want DifferenceError", call, err, err)
		}
		return
	}
	if gotID != want.errID.String() {
		t.Fatalf("%s: refusal names row %s, want %s", call, gotID, want.errID)
	}
}

// statuses reads the status of every row on file.
func (c *rowsCase) statuses(t *testing.T) map[types.ID]transaction.Status {
	t.Helper()
	out := make(map[types.ID]transaction.Status, len(c.order))
	for _, id := range c.order {
		txn, err := c.txnRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("read row %s: %v", id, err)
		}
		out[id] = txn.Status
	}
	return out
}

// TestReconcileRows_Property builds random ledgers in two accounts (rows of
// each status, dated before, on and after the statement date), starts a
// session on one account, sometimes closes that account, and gives a random
// checked list (rows of both accounts, a row not on file, a row twice) to
// CalculateClearedTotal and FinishReconciliation. A model gives the outcome:
// a row of another account, a void row, a row after the statement date or a
// row not on file is refused (the first such row in the list), and a finish
// on a closed account is refused. A refusal writes nothing. A success counts
// each checked row once, marks exactly the checked rows that were not
// reconciled, completes the session and changes no other row.
func TestReconcileRows_Property(t *testing.T) {
	for seed := range uint64(48) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 0x5eed))
			c := newRowsCase(t, rng)
			checked := c.randomChecked(rng, rng.IntN(2) == 0)
			closed := rng.IntN(4) == 0
			force := rng.IntN(3) == 0

			balance := types.MustNewMoney("1000.00")
			if want := c.modelTotal(checked); want.errKind == "" {
				balance = want.total
			}
			if rng.IntN(3) == 0 {
				balance = balance.Add(randomRowAmount(rng))
			}

			session, err := c.svc.StartReconciliation(t.Context(), c.acct.ID, rowsStatementDate, balance)
			if err != nil {
				t.Fatalf("StartReconciliation: %v", err)
			}
			if closed {
				c.acct.Close(rowsStatementDate)
				if err := c.acctRepo.Update(t.Context(), c.acct); err != nil {
					t.Fatalf("close account: %v", err)
				}
			}

			// The total is a read: a closed account still gives one.
			wantTotal := c.modelTotal(checked)
			total, err := c.svc.CalculateClearedTotal(t.Context(), c.acct.ID, checked)
			checkErr(t, "CalculateClearedTotal", err, wantTotal)
			if wantTotal.errKind == "" && !total.Equal(wantTotal.total) {
				t.Fatalf("CalculateClearedTotal = %s, want %s", total, wantTotal.total)
			}

			before := c.statuses(t)
			want := c.modelFinish(checked, closed, force, balance)
			err = c.svc.FinishReconciliation(t.Context(), c.acct.ID, checked, force)
			checkErr(t, "FinishReconciliation", err, want)

			after := c.statuses(t)
			marked := make(map[types.ID]bool, len(want.marked))
			for _, id := range want.marked {
				marked[id] = true
			}
			for _, id := range c.order {
				wantStatus := before[id]
				if want.errKind == "" && marked[id] {
					wantStatus = transaction.StatusReconciled
				}
				if after[id] != wantStatus {
					t.Errorf("row %s: status %s, want %s (was %s)", id, after[id], wantStatus, before[id])
				}
			}

			got, err := c.svc.reconRepo.GetByID(t.Context(), session.ID)
			if err != nil {
				t.Fatalf("read session: %v", err)
			}
			wantSession := SessionStatusInProgress
			if want.errKind == "" {
				wantSession = SessionStatusCompleted
			}
			if got.Status != wantSession {
				t.Errorf("session status %s, want %s", got.Status, wantSession)
			}
		})
	}
}

// A checked row needs a session: its statement date says which rows the
// session can reconcile. With no row checked, the total needs no session.
func TestCalculateClearedTotal_CheckedRowsNeedASession(t *testing.T) {
	svc, txnSvc, accountRepo := createTestReconciliationService(t)
	acct := createTestCheckingAccount(t, accountRepo, "Contoso Checking", "1000.00")
	txn := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-150.00"))
	if err := txnSvc.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create: %v", err)
	}

	_, err := svc.CalculateClearedTotal(t.Context(), acct.ID, []types.ID{txn.ID})
	if _, ok := errors.AsType[*NoActiveError](err); !ok {
		t.Fatalf("CalculateClearedTotal() error = %v, want NoActiveError", err)
	}

	total, err := svc.CalculateClearedTotal(t.Context(), acct.ID, nil)
	if err != nil {
		t.Fatalf("CalculateClearedTotal(nil) error = %v", err)
	}
	if !total.Equal(types.MustNewMoney("1000.00")) {
		t.Errorf("CalculateClearedTotal(nil) = %s, want 1000.00", total)
	}
}

// An account that is not on file gives a NotFoundError, not a driver error.
func TestCalculateClearedTotal_MissingAccountIsNotFound(t *testing.T) {
	svc, _, _ := createTestReconciliationService(t)
	_, err := svc.CalculateClearedTotal(t.Context(), types.NewID(), nil)
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		t.Fatalf("CalculateClearedTotal() error = %v, want NotFoundError", err)
	}
}

// A session on an investment account cannot finish. Start refuses such a
// session, and migration 043 deleted the old ones, but a finish runs the
// same account checks as a start, so it does not rely on that.
func TestFinishReconciliation_InvestmentAccountRefused(t *testing.T) {
	svc, _, accountRepo := createTestReconciliationService(t)
	acct := account.NewAccount("Northwind Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	session := NewSession(acct.ID, types.NewDate(2024, 2, 1), types.ZeroMoney)
	if err := svc.reconRepo.Create(t.Context(), session); err != nil {
		t.Fatal(err)
	}

	err := svc.FinishReconciliation(t.Context(), acct.ID, nil, true)
	if _, ok := errors.AsType[*InvestmentAccountError](err); !ok {
		t.Fatalf("FinishReconciliation() error = %v, want InvestmentAccountError", err)
	}
	got, err := svc.reconRepo.GetByID(t.Context(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.IsInProgress() {
		t.Errorf("session status %s, want in progress", got.Status)
	}
}
