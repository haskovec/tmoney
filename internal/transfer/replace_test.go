package transfer

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

func TestReplaceWithTransfer_WithdrawalBecomesTransfer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wd, err := h.invSvc.Withdrawal(t.Context(), h.brokerage.ID, testDate(), types.MustNewMoney("400.00"), "to checking")
	if err != nil {
		t.Fatal(err)
	}

	res, err := h.svc.ReplaceWithTransfer(t.Context(), wd.ID, Spec{
		FromAccountID: h.brokerage.ID,
		ToAccountID:   h.checking.ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney("400.00"),
		Memo:          "to checking",
	})
	if err != nil {
		t.Fatalf("ReplaceWithTransfer: %v", err)
	}

	if _, err := h.invRepo.GetByID(t.Context(), wd.ID); err == nil {
		t.Error("the withdrawal row should be gone")
	}
	tr, err := h.svc.Get(t.Context(), res.TransferID)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	if tr.From.AccountID != h.brokerage.ID || tr.To.AccountID != h.checking.ID {
		t.Errorf("transfer %s -> %s, want brokerage -> checking", tr.From.AccountID, tr.To.AccountID)
	}
	if !tr.Amount.Equal(types.MustNewMoney("400.00")) {
		t.Errorf("amount = %s, want 400.00", tr.Amount)
	}
}

func TestReplaceWithTransfer_DepositBecomesTransfer(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	dep, err := h.invSvc.Deposit(t.Context(), h.brokerage.ID, testDate(), types.MustNewMoney("250.00"), "")
	if err != nil {
		t.Fatal(err)
	}

	if _, err := h.svc.ReplaceWithTransfer(t.Context(), dep.ID, Spec{
		FromAccountID: h.checking.ID,
		ToAccountID:   h.brokerage.ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney("250.00"),
	}); err != nil {
		t.Fatalf("ReplaceWithTransfer: %v", err)
	}
	if _, err := h.invRepo.GetByID(t.Context(), dep.ID); err == nil {
		t.Error("the deposit row should be gone")
	}
}

// replaceRowKind is the kind of investment row handed to ReplaceWithTransfer.
type replaceRowKind string

const (
	replaceDeposit    replaceRowKind = "deposit"
	replaceWithdrawal replaceRowKind = "withdrawal"
	replaceFee        replaceRowKind = "fee"
	replaceInterest   replaceRowKind = "interest"
	replaceLeg        replaceRowKind = "transfer leg"
	replaceHalfLinked replaceRowKind = "deposit with only a transfer account"
)

// replaceSide is where the spec puts the row's account.
type replaceSide string

const (
	rowOnFrom    replaceSide = "row on From"
	rowOnTo      replaceSide = "row on To"
	rowOnNeither replaceSide = "row on neither"
)

// makeReplaceRow writes one row of kind into acct with status, and returns its
// ID. A transfer leg is the acct side of a transfer to other, and a deposit
// with only a transfer account names other as its transfer account.
func (h *harness) makeReplaceRow(kind replaceRowKind, acct, other *account.Account, status investment.TransactionStatus) types.ID {
	h.t.Helper()
	amount := types.MustNewMoney("40.00")
	var row *investment.Transaction
	var err error
	switch kind {
	case replaceDeposit:
		row, err = h.invSvc.Deposit(h.t.Context(), acct.ID, testDate(), amount, "row memo")
	case replaceWithdrawal:
		row, err = h.invSvc.Withdrawal(h.t.Context(), acct.ID, testDate(), amount, "row memo")
	case replaceFee:
		row, err = h.invSvc.Fee(h.t.Context(), acct.ID, testDate(), amount, "row memo")
	case replaceInterest:
		row, err = h.invSvc.Interest(h.t.Context(), acct.ID, testDate(), amount, "row memo")
	case replaceLeg:
		var res *Result
		res, err = h.svc.Create(h.t.Context(), Spec{FromAccountID: acct.ID, ToAccountID: other.ID, Date: testDate(), Amount: amount})
		if err == nil {
			row, err = h.invRepo.GetByID(h.t.Context(), res.From.RowID)
		}
	case replaceHalfLinked:
		// No verb writes a transfer_account_id without a transfer_id, but a
		// file can hold one, and checkLinkableRow refuses it too.
		row = investment.NewTransaction(acct.ID, testDate(), investment.TransactionTypeDeposit, amount)
		row.TransferAccountID = types.NullableID{ID: other.ID, Valid: true}
		err = h.invRepo.Create(h.t.Context(), row)
	}
	if err != nil {
		h.t.Fatalf("setup: make %s row: %v", kind, err)
	}
	if err := h.invRepo.UpdateStatus(h.t.Context(), row.ID, status); err != nil {
		h.t.Fatalf("setup: set %s row status: %v", kind, err)
	}
	return row.ID
}

// dumpLedgers writes out every column of every row of both ledgers, except the
// rows named in skip, so a test can tell whether a call wrote anything.
func (h *harness) dumpLedgers(skip ...types.ID) string {
	h.t.Helper()
	skipped := make(map[string]bool, len(skip))
	for _, id := range skip {
		skipped[id.String()] = true
	}
	var b strings.Builder
	for _, query := range []string{
		`SELECT CAST(id AS VARCHAR), * FROM transactions ORDER BY id`,
		`SELECT CAST(id AS VARCHAR), * FROM investment_transactions ORDER BY id`,
	} {
		rows, err := h.db.Conn().QueryContext(h.t.Context(), query)
		if err != nil {
			h.t.Fatalf("dump ledgers: %v", err)
		}
		cols, err := rows.Columns()
		if err != nil {
			h.t.Fatalf("dump ledgers: %v", err)
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				h.t.Fatalf("dump ledgers: %v", err)
			}
			if id, _ := vals[0].(string); skipped[id] {
				continue
			}
			fmt.Fprintln(&b, vals...)
		}
		if err := rows.Err(); err != nil {
			h.t.Fatalf("dump ledgers: %v", err)
		}
		_ = rows.Close()
	}
	return b.String()
}

// TestReplaceWithTransfer_Property checks the guards of ReplaceWithTransfer
// (HIGH-06) for each kind of row, each row status, a bank and an investment
// account on the other side, each place of the row's account in the spec, each
// set of closed accounts, and a spec status left out or cleared.
//
// The call is refused with the error of the first rule broken, in this order,
// and writes nothing: a row linked to another account (a transfer_id or a
// transfer_account_id), a type other than Deposit or Withdrawal, a reconciled
// row, a spec that leaves out the row's account (each a *NotReplaceableError),
// then a closed account (*account.AccountClosedError). It used to delete a
// reconciled row. Otherwise the row is gone, the transfer is the spec, the leg
// in the row's account keeps the row's status (both legs used to get the
// spec's), the other leg has the spec's status, and no other row changes.
func TestReplaceWithTransfer_Property(t *testing.T) {
	t.Parallel()
	kinds := []replaceRowKind{replaceDeposit, replaceWithdrawal, replaceFee, replaceInterest, replaceLeg, replaceHalfLinked}
	statuses := []investment.TransactionStatus{
		investment.TransactionStatusPending,
		investment.TransactionStatusCleared,
		investment.TransactionStatusReconciled,
	}
	otherTypes := []account.Type{account.TypeChecking, account.TypeInvestment}
	sides := []replaceSide{rowOnFrom, rowOnTo, rowOnNeither}
	closedSets := []struct {
		name       string
		row, other bool
	}{
		{"none", false, false},
		{"row's account", true, false},
		{"other account", false, true},
	}
	// The zero status is the one a caller leaves out: withDefaults makes it
	// uncleared.
	specStatuses := []transaction.Status{"", transaction.StatusCleared}

	open := types.NewDate(2000, time.January, 1)
	for _, kind := range kinds {
		// Each kind has a database of its own, so the kinds run at the same
		// time, and the ledgers that a case dumps hold only its own kind's rows.
		t.Run(string(kind), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			n := 0
			for _, status := range statuses {
				for _, otherType := range otherTypes {
					for _, side := range sides {
						for _, closed := range closedSets {
							for _, specStatus := range specStatuses {
								n++
								name := fmt.Sprintf("%s/other=%s/%s/closed=%s/spec=%s",
									status, otherType, side, closed.name, cmp.Or(specStatus, "default"))
								t.Run(name, func(t *testing.T) {
									defer h.bind(t)()
									rowAcct := h.newAccount(fmt.Sprintf("Row %d", n), account.TypeInvestment, "0.00", open)
									other := h.newAccount(fmt.Sprintf("Other %d", n), otherType, "1000.00", open)
									third := h.newAccount(fmt.Sprintf("Third %d", n), account.TypeChecking, "1000.00", open)
									rowID := h.makeReplaceRow(kind, rowAcct, third, status)
									if closed.row {
										h.closeAccount(rowAcct)
									}
									if closed.other {
										h.closeAccount(other)
									}

									spec := Spec{Date: testDate(), Amount: types.MustNewMoney("55.00"), Memo: "now a transfer", Status: specStatus}
									switch side {
									case rowOnFrom:
										spec.FromAccountID, spec.ToAccountID = rowAcct.ID, other.ID
									case rowOnTo:
										spec.FromAccountID, spec.ToAccountID = other.ID, rowAcct.ID
									case rowOnNeither:
										spec.FromAccountID, spec.ToAccountID = other.ID, third.ID
									}
									before := h.dumpLedgers()
									others := h.dumpLedgers(rowID)

									res, err := h.svc.ReplaceWithTransfer(t.Context(), rowID, spec)

									var wantReason string
									switch {
									case kind == replaceLeg || kind == replaceHalfLinked:
										wantReason = reasonReplaceLeg
									case kind == replaceFee || kind == replaceInterest:
										wantReason = reasonReplaceType
									case status == investment.TransactionStatusReconciled:
										wantReason = reasonReplaceReconciled
									case side == rowOnNeither:
										wantReason = reasonReplaceAccount
									}
									switch {
									case wantReason != "":
										refused, ok := errors.AsType[*NotReplaceableError](err)
										if !ok || refused.RowID != rowID || refused.Reason != wantReason {
											t.Fatalf("error = %T (%v), want *NotReplaceableError for %s: %q", err, err, rowID, wantReason)
										}
									case closed.row || closed.other:
										if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
											t.Fatalf("error = %T (%v), want *account.AccountClosedError", err, err)
										}
									default:
										if err != nil {
											t.Fatalf("ReplaceWithTransfer: %v", err)
										}
										checkReplaced(t, h, res, rowID, rowAcct.ID, spec, StatusToRegular(status), others)
										return
									}
									if after := h.dumpLedgers(); after != before {
										t.Errorf("a refused call wrote the ledgers:\nbefore %s\n after %s", before, after)
									}
								})
							}
						}
					}
				}
			}
		})
	}
}

// checkReplaced checks a ReplaceWithTransfer that succeeded: the row is gone,
// the transfer is the spec, the leg in the row's account has rowStatus and the
// other leg has the spec's status (uncleared when the spec leaves it out), and
// every other row is as others (the ledgers before the call, less the row) has
// it.
func checkReplaced(t *testing.T, h *harness, res *Result, rowID, rowAcctID types.ID, spec Spec, rowStatus transaction.Status, others string) {
	t.Helper()
	if _, err := h.invRepo.GetByID(t.Context(), rowID); err == nil {
		t.Error("the replaced row is still there")
	}
	tr := getTransfer(t, h, res.TransferID)
	if tr.From.AccountID != spec.FromAccountID || tr.To.AccountID != spec.ToAccountID {
		t.Errorf("transfer %s -> %s, want %s -> %s", tr.From.AccountID, tr.To.AccountID, spec.FromAccountID, spec.ToAccountID)
	}
	if !tr.Amount.Equal(spec.Amount) || tr.Date != spec.Date || tr.Memo != spec.Memo {
		t.Errorf("transfer = %s on %s %q, want %s on %s %q", tr.Amount, tr.Date, tr.Memo, spec.Amount, spec.Date, spec.Memo)
	}
	for _, leg := range tr.Legs() {
		want := cmp.Or(spec.Status, transaction.StatusUncleared)
		if leg.AccountID == rowAcctID {
			want = rowStatus
		}
		if leg.Status != want {
			t.Errorf("leg in %s status = %s, want %s", leg.AccountID, leg.Status, want)
		}
	}
	if after := h.dumpLedgers(res.From.RowID, res.To.RowID); after != others {
		t.Errorf("rows other than the replaced row and the two legs changed:\nbefore %s\n after %s", others, after)
	}
}

// A failed write must leave the old row in place: the delete and the two new
// legs commit together or not at all.
func TestReplaceWithTransfer_FailedGuardKeepsRow(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	wd, err := h.invSvc.Withdrawal(t.Context(), h.brokerage.ID, testDate(), types.MustNewMoney("40.00"), "")
	if err != nil {
		t.Fatal(err)
	}

	_, err = h.svc.ReplaceWithTransfer(t.Context(), wd.ID, Spec{
		FromAccountID: h.brokerage.ID,
		ToAccountID:   h.checking.ID,
		Date:          testDate(),
		Amount:        types.ZeroMoney,
	})
	if _, ok := errors.AsType[*InvalidAmountError](err); !ok {
		t.Fatalf("err = %v, want InvalidAmountError", err)
	}
	row, err := h.invRepo.GetByID(t.Context(), wd.ID)
	if err != nil {
		t.Fatalf("row was deleted: %v", err)
	}
	if row.Type != investment.TransactionTypeWithdrawal {
		t.Errorf("row type = %s, want withdrawal", row.Type)
	}
}
