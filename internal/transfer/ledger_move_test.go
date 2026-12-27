package transfer

import (
	"errors"
	"reflect"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// seedCashOnlyHSA fills the invested-HSA fixture with every cash kind the
// move accepts: a deposit, a withdrawal, interest, a fee, an inbound whole
// transfer from Checking, an outbound whole transfer to Brokerage, and an
// inbound paycheck split line from Checking. It returns the ids the
// assertions need.
type cashOnlySeed struct {
	depositID, withdrawalID, interestID, feeID   types.ID
	inTransferID, outTransferID, splitTransferID types.ID
}

func (h *harness) seedCashOnlyHSA() cashOnlySeed {
	h.t.Helper()
	var s cashOnlySeed
	must := func(txn *investment.Transaction, err error) types.ID {
		h.t.Helper()
		if err != nil {
			h.t.Fatalf("seed hsa: %v", err)
		}
		return txn.ID
	}
	s.depositID = must(h.invSvc.Deposit(h.t.Context(), h.hsa.ID, testDate(), types.MustNewMoney("1000.00"), "opening deposit"))
	s.withdrawalID = must(h.invSvc.Withdrawal(h.t.Context(), h.hsa.ID, testDate(), types.MustNewMoney("180.25"), "clinic visit"))
	s.interestID = must(h.invSvc.Interest(h.t.Context(), h.hsa.ID, testDate(), types.MustNewMoney("0.12"), ""))
	s.feeID = must(h.invSvc.Fee(h.t.Context(), h.hsa.ID, testDate(), types.MustNewMoney("2.00"), "monthly fee"))
	s.inTransferID, _, _ = h.seed(h.checking, h.hsa, "250.00", "payroll", types.NullableID{})
	s.outTransferID, _, _ = h.seed(h.hsa, h.brokerage, "600.00", "sweep to invest", types.NullableID{})

	salary := h.newCategory("Salary", category.TypeIncome)
	parent := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("950.00"))
	earnings := transaction.NewSplit(parent.ID, salary.ID, types.MustNewMoney("1000.00"))
	line := &transaction.Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parent.ID,
		Amount:            types.MustNewMoney("-50.00"),
		TransferAccountID: types.NullableID{ID: h.hsa.ID, Valid: true},
	}
	if err := h.txnSvc.CreateWithSplits(h.t.Context(), parent, []*transaction.Split{earnings, line}); err != nil {
		h.t.Fatalf("seed hsa: paycheck split: %v", err)
	}
	splits, err := h.txnSvc.GetSplits(h.t.Context(), parent.ID)
	if err != nil {
		h.t.Fatalf("seed hsa: GetSplits: %v", err)
	}
	for _, sp := range splits {
		if sp.TransferID.Valid {
			s.splitTransferID = sp.TransferID.ID
		}
	}
	if s.splitTransferID.IsNil() {
		h.t.Fatal("seed hsa: paycheck line minted no transfer id")
	}
	return s
}

func (h *harness) invCount(acctID types.ID) int {
	h.t.Helper()
	rows, err := h.invRepo.ListByAccount(h.t.Context(), acctID, investment.TransactionFilter{})
	if err != nil {
		h.t.Fatalf("list investment rows: %v", err)
	}
	return len(rows)
}

func (h *harness) regCount(acctID types.ID) int {
	h.t.Helper()
	n, err := h.txnRepo.CountByAccount(h.t.Context(), acctID)
	if err != nil {
		h.t.Fatalf("count register rows: %v", err)
	}
	return n
}

// editedAs loads the account and sets its type, the way a caller builds the
// edited account it hands to ChangeAccountType.
func (h *harness) editedAs(acctID types.ID, to account.Type) *account.Account {
	h.t.Helper()
	a, err := h.accountRepo.GetByID(h.t.Context(), acctID)
	if err != nil {
		h.t.Fatalf("load account: %v", err)
	}
	a.Type = to
	return a
}

func (h *harness) accountType(acctID types.ID) account.Type {
	h.t.Helper()
	a, err := h.accountRepo.GetByID(h.t.Context(), acctID)
	if err != nil {
		h.t.Fatalf("load account: %v", err)
	}
	return a.Type
}

func TestPlanAccountTypeChange_SameLedgerIsEmpty(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()

	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeInvestment)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plan.CrossesLedger() || plan.MovesRows() || plan.Total != 0 {
		t.Errorf("hsa_investment → investment should not cross ledgers: %+v", plan)
	}

	plan, err = h.svc.PlanAccountTypeChange(t.Context(), h.checking.ID, account.TypeSavings)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if plan.CrossesLedger() {
		t.Errorf("checking → savings should not cross ledgers: %+v", plan)
	}
}

func TestPlanAccountTypeChange_CashOnlyCounts(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()

	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if !plan.CrossesLedger() || plan.FromLedger != LedgerInvestment || plan.ToLedger != LedgerRegular {
		t.Fatalf("plan ledgers = %s → %s, want investment → regular", plan.FromLedger, plan.ToLedger)
	}
	want := map[investment.TransactionType]int{
		investment.TransactionTypeDeposit:      1,
		investment.TransactionTypeWithdrawal:   1,
		investment.TransactionTypeInterest:     1,
		investment.TransactionTypeFee:          1,
		investment.TransactionTypeTransferCash: 3, // in, out, paycheck line
	}
	if !sameCounts(plan.RowsByType, want) || plan.Total != 7 {
		t.Errorf("RowsByType = %v (total %d), want %v (7)", plan.RowsByType, plan.Total, want)
	}
	if got := plan.SortedTypes(); len(got) != 5 || got[0] != investment.TransactionTypeDeposit {
		t.Errorf("SortedTypes = %v", got)
	}
}

func TestChangeAccountType_MovesCashRowsAndKeepsLinks(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	seed := h.seedCashOnlyHSA()
	// Cash: +1000 −180.25 +0.12 −2 +250 −600 +50 = 517.87
	before, err := h.accountRepo.BalanceAsOf(t.Context(), h.checking.ID, testDate())
	if err != nil {
		t.Fatal(err)
	}

	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if err := h.svc.ChangeAccountType(t.Context(), plan, h.editedAs(h.hsa.ID, account.TypeHSA)); err != nil {
		t.Fatalf("change: %v", err)
	}

	if got := h.accountType(h.hsa.ID); got != account.TypeHSA {
		t.Errorf("type = %s, want hsa", got)
	}
	if n := h.invCount(h.hsa.ID); n != 0 {
		t.Errorf("investment rows left behind: %d", n)
	}
	if n := h.regCount(h.hsa.ID); n != 7 {
		t.Errorf("register rows = %d, want 7", n)
	}

	// Field mapping on the withdrawal: same id, signed amount, memo, uncleared.
	w, err := h.txnRepo.GetByID(t.Context(), seed.withdrawalID)
	if err != nil {
		t.Fatalf("moved withdrawal not found by its original id: %v", err)
	}
	if !w.Amount.Equal(types.MustNewMoney("-180.25")) || w.Memo.String != "clinic visit" || w.Status != transaction.StatusUncleared {
		t.Errorf("moved withdrawal = amount %s memo %q status %s", w.Amount, w.Memo.String, w.Status)
	}
	if w.CategoryID.Valid || w.PayeeID.Valid || w.TransferID.Valid {
		t.Errorf("moved withdrawal should carry no category, payee or transfer: %+v", w)
	}

	// Balance follows the rows into the register.
	bal, err := h.accountRepo.BalanceAsOf(t.Context(), h.hsa.ID, testDate())
	if err != nil {
		t.Fatal(err)
	}
	if !bal.Equal(types.MustNewMoney("517.87")) {
		t.Errorf("register balance = %s, want 517.87", bal)
	}
	// And the other side of every transfer is untouched.
	after, err := h.accountRepo.BalanceAsOf(t.Context(), h.checking.ID, testDate())
	if err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) {
		t.Errorf("checking balance moved: %s → %s", before, after)
	}

	// The whole transfers now read with the new kinds and both legs intact.
	in, err := h.svc.Get(t.Context(), seed.inTransferID)
	if err != nil {
		t.Fatalf("read inbound transfer: %v", err)
	}
	if in.Kind != KindRegToReg || in.To.AccountID != h.hsa.ID {
		t.Errorf("checking → hsa reads as %s (to %s)", in.Kind, in.To.AccountID)
	}
	out, err := h.svc.Get(t.Context(), seed.outTransferID)
	if err != nil {
		t.Fatalf("read outbound transfer: %v", err)
	}
	if out.Kind != KindRegToInv || out.From.AccountID != h.hsa.ID {
		t.Errorf("hsa → brokerage reads as %s (from %s)", out.Kind, out.From.AccountID)
	}
	if n := h.invCount(h.brokerage.ID); n != 1 {
		t.Errorf("brokerage leg count = %d, want 1", n)
	}

	// The paycheck line's counterpart is now the register row the
	// transaction service looks for by transfer id.
	legs, err := h.txnRepo.ListByTransferID(t.Context(), seed.splitTransferID)
	if err != nil {
		t.Fatal(err)
	}
	if len(legs) != 1 || legs[0].AccountID != h.hsa.ID || !legs[0].Amount.Equal(types.MustNewMoney("50.00")) {
		t.Errorf("paycheck counterpart = acct %s (hsa %s) amount %s", legs[0].AccountID, h.hsa.ID, legs[0].Amount)
	}
}

func TestChangeAccountType_RefusesSecurityRows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()
	sec := security.NewSecurity("ACME", "Acme Index Fund", security.TypeETF)
	if err := h.securityRepo.Create(t.Context(), sec); err != nil {
		t.Fatal(err)
	}
	total := types.MustNewMoney("250.00")
	if _, err := h.invSvc.Buy(t.Context(), h.hsa.ID, sec.ID, testDate(), types.MustNewQuantity("10"), &total, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("buy: %v", err)
	}
	invBefore := h.invCount(h.hsa.ID)

	_, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	var refused *LedgerMoveRefusedError
	if !errors.As(err, &refused) {
		t.Fatalf("plan error = %v, want LedgerMoveRefusedError", err)
	}
	if refused.Rows != 1 {
		t.Errorf("refused rows = %d, want 1 (the buy)", refused.Rows)
	}

	// A plan forged by hand is re-checked inside the transaction.
	forged := &LedgerMovePlan{AccountID: h.hsa.ID, From: account.TypeHSAInvestment, To: account.TypeHSA,
		FromLedger: LedgerInvestment, ToLedger: LedgerRegular, RowsByType: map[investment.TransactionType]int{}}
	if err := h.svc.ChangeAccountType(t.Context(), forged, h.editedAs(h.hsa.ID, account.TypeHSA)); !errors.As(err, &refused) {
		t.Fatalf("forged plan error = %v, want LedgerMoveRefusedError", err)
	}
	if h.invCount(h.hsa.ID) != invBefore || h.regCount(h.hsa.ID) != 0 || h.accountType(h.hsa.ID) != account.TypeHSAInvestment {
		t.Error("a refused change wrote something")
	}
}

func TestChangeAccountType_RefusesRegularWithRows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedRegToReg("100.00", types.NullableID{})

	_, err := h.svc.PlanAccountTypeChange(t.Context(), h.checking.ID, account.TypeInvestment)
	if _, ok := errors.AsType[*LedgerMoveRefusedError](err); !ok {
		t.Fatalf("plan error = %v, want LedgerMoveRefusedError", err)
	}
	if h.accountType(h.checking.ID) != account.TypeChecking {
		t.Error("refused plan changed the type")
	}

	// An empty regular account may cross into the investment ledger.
	empty := h.newAccount("Empty", account.TypeChecking, "0.00", testDate())
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), empty.ID, account.TypeHSAInvestment)
	if err != nil {
		t.Fatalf("plan empty: %v", err)
	}
	if !plan.CrossesLedger() || plan.MovesRows() {
		t.Errorf("empty plan = %+v", plan)
	}
	if err := h.svc.ChangeAccountType(t.Context(), plan, h.editedAs(empty.ID, account.TypeHSAInvestment)); err != nil {
		t.Fatalf("change empty: %v", err)
	}
	if h.accountType(empty.ID) != account.TypeHSAInvestment {
		t.Error("empty account did not change type")
	}
}

func TestChangeAccountType_StalePlanIsRefused(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()

	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.invSvc.Deposit(t.Context(), h.hsa.ID, testDate(), types.MustNewMoney("5.00"), "late"); err != nil {
		t.Fatal(err)
	}

	err = h.svc.ChangeAccountType(t.Context(), plan, h.editedAs(h.hsa.ID, account.TypeHSA))
	if _, ok := errors.AsType[*StalePlanError](err); !ok {
		t.Fatalf("error = %v, want StalePlanError", err)
	}
	if h.invCount(h.hsa.ID) != 8 || h.regCount(h.hsa.ID) != 0 {
		t.Error("stale plan wrote something")
	}
}

// TestAccountServiceUpdate_GuardsLedgerChange pins the domain guard the move
// relies on: a plain Update cannot strand rows in the other ledger.
func TestAccountServiceUpdate_GuardsLedgerChange(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()
	acctSvc := account.NewService(h.accountRepo, h.db)

	a, _ := h.accountRepo.GetByID(t.Context(), h.hsa.ID)
	a.Type = account.TypeHSA
	err := acctSvc.Update(t.Context(), a)
	var guard *account.LedgerChangeError
	if !errors.As(err, &guard) {
		t.Fatalf("Update error = %v, want LedgerChangeError", err)
	}
	if guard.Rows != 7 {
		t.Errorf("guard rows = %d, want 7", guard.Rows)
	}

	// Same-ledger change passes.
	a.Type = account.TypeInvestment
	if err := acctSvc.Update(t.Context(), a); err != nil {
		t.Errorf("same-ledger Update: %v", err)
	}
}

// TestChangeAccountType_FieldEditsCommitWithTheMove pins that the other
// fields of the edit are written in the same transaction as the row move.
func TestChangeAccountType_FieldEditsCommitWithTheMove(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	edited := h.editedAs(h.hsa.ID, account.TypeHSA)
	edited.Name = "Cedar Bank HSA"
	edited.SetInstitution("Cedar Bank")
	edited.TrackLots = true // cleared, because hsa is not an investment type

	if err := h.svc.ChangeAccountType(t.Context(), plan, edited); err != nil {
		t.Fatalf("change: %v", err)
	}
	got, err := h.accountRepo.GetByID(t.Context(), h.hsa.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Type != account.TypeHSA || got.Name != "Cedar Bank HSA" || got.Institution.String != "Cedar Bank" || got.TrackLots {
		t.Errorf("account after move = %+v", got)
	}
}

// TestChangeAccountType_BadEditMovesNothing pins that a validation failure
// or a duplicate name rolls back the row move with it.
func TestChangeAccountType_BadEditMovesNothing(t *testing.T) {
	t.Parallel()
	cases := map[string]func(a *account.Account){
		"validation failure": func(a *account.Account) { a.Name = "" },
		"duplicate name":     func(a *account.Account) { a.Name = "Checking" },
	}
	for name, spoil := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.seedCashOnlyHSA()
			plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
			if err != nil {
				t.Fatal(err)
			}
			edited := h.editedAs(h.hsa.ID, account.TypeHSA)
			spoil(edited)

			if err := h.svc.ChangeAccountType(t.Context(), plan, edited); err == nil {
				t.Fatal("expected an error")
			}
			if h.accountType(h.hsa.ID) != account.TypeHSAInvestment {
				t.Error("type changed on a failed edit")
			}
			if h.invCount(h.hsa.ID) != 7 || h.regCount(h.hsa.ID) != 0 {
				t.Errorf("rows moved on a failed edit: inv %d reg %d", h.invCount(h.hsa.ID), h.regCount(h.hsa.ID))
			}
		})
	}
}

func TestChangeAccountType_RejectsMismatchedEdit(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	var bad *InvalidEditError
	if err := h.svc.ChangeAccountType(t.Context(), plan, h.editedAs(h.hsa.ID, account.TypeChecking)); !errors.As(err, &bad) {
		t.Errorf("wrong type: error = %v, want InvalidEditError", err)
	}
	if err := h.svc.ChangeAccountType(t.Context(), plan, h.editedAs(h.checking.ID, account.TypeHSA)); !errors.As(err, &bad) {
		t.Errorf("wrong account: error = %v, want InvalidEditError", err)
	}
	if h.invCount(h.hsa.ID) != 7 {
		t.Error("a rejected edit moved rows")
	}
}

// TestChangeAccountType_RejectsNilInputs pins that a nil plan or a nil edited
// account is refused with InvalidEditError and moves nothing. A nil plan
// panicked on plan.AccountID (HIGH-11); a nil edited account was already
// refused.
func TestChangeAccountType_RejectsNilInputs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]func() error{
		"nil plan":           func() error { return h.svc.ChangeAccountType(t.Context(), nil, h.editedAs(h.hsa.ID, account.TypeHSA)) },
		"nil edited account": func() error { return h.svc.ChangeAccountType(t.Context(), plan, nil) },
		"both nil":           func() error { return h.svc.ChangeAccountType(t.Context(), nil, nil) },
	}
	for name, call := range cases {
		t.Run(name, func(t *testing.T) {
			var bad *InvalidEditError
			if err := call(); !errors.As(err, &bad) {
				t.Fatalf("error = %v, want InvalidEditError", err)
			}
			if h.accountType(h.hsa.ID) != account.TypeHSAInvestment {
				t.Error("type changed on a refused edit")
			}
			if h.invCount(h.hsa.ID) != 7 || h.regCount(h.hsa.ID) != 0 {
				t.Errorf("rows moved on a refused edit: inv %d reg %d", h.invCount(h.hsa.ID), h.regCount(h.hsa.ID))
			}
		})
	}
}

// TestChangeAccountType_RefusesEditOfGuardedFields pins that the edit that a
// ledger move writes gets the field checks of account.Service.Update
// (account.CheckEdit). It wrote every field with no check: it could close or
// reopen the account, or change the opening balance of a closed account,
// with the move. A refused edit moves no row.
//
// The plan is made while the account is open, and the account is closed
// after it, so the cases of a closed account get to ChangeAccountType. Its
// own plan, made again in its transaction, refuses the type change of a
// closed account first.
func TestChangeAccountType_RefusesEditOfGuardedFields(t *testing.T) {
	t.Parallel()
	closeState := func(err error) bool { _, ok := errors.AsType[*account.CloseStateEditError](err); return ok }
	locked := func(err error) bool { _, ok := errors.AsType[*account.LockedWhileClosedError](err); return ok }
	cases := []struct {
		name   string
		closed bool
		spoil  func(a *account.Account)
		want   func(error) bool
	}{
		{"close flag", false, func(a *account.Account) { a.Active = false }, closeState},
		{"close with a date", false, func(a *account.Account) { a.Close(types.MustParseDate("2024-07-01")) }, closeState},
		{"close date alone", false, func(a *account.Account) {
			a.ClosedDate = types.NullableDate{Date: types.MustParseDate("2024-07-01"), Valid: true}
		}, closeState},
		{"type of a closed account", true, func(*account.Account) {}, locked},
		{"reopen", true, func(a *account.Account) { a.Reopen() }, locked},
		{"opening balance of a closed account", true, func(a *account.Account) {
			a.OpeningBalance = types.MustNewMoney("125.00")
		}, locked},
		{"opening date of a closed account", true, func(a *account.Account) {
			a.OpeningDate = types.MustParseDate("2023-02-01")
		}, locked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedCashOnlyHSA()
			plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
			if err != nil {
				t.Fatal(err)
			}
			if tc.closed {
				hsa, err := h.accountRepo.GetByID(t.Context(), h.hsa.ID)
				if err != nil {
					t.Fatal(err)
				}
				hsa.ClosedDate = types.NullableDate{Date: types.MustParseDate("2024-07-01"), Valid: true}
				h.closeAccount(hsa)
			}
			edited := h.editedAs(h.hsa.ID, account.TypeHSA)
			tc.spoil(edited)

			if err := h.svc.ChangeAccountType(t.Context(), plan, edited); !tc.want(err) {
				t.Fatalf("error = %v (%T), want the error of the guarded field", err, err)
			}
			got, err := h.accountRepo.GetByID(t.Context(), h.hsa.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.Type != account.TypeHSAInvestment || got.Active == tc.closed {
				t.Errorf("account after a refused edit: type %s, active %v", got.Type, got.Active)
			}
			if h.invCount(h.hsa.ID) != 7 || h.regCount(h.hsa.ID) != 0 {
				t.Errorf("rows moved on a refused edit: inv %d reg %d", h.invCount(h.hsa.ID), h.regCount(h.hsa.ID))
			}
		})
	}
}

// TestChangeAccountType_SameLedgerKeepsTheLotTrackingRule pins that
// ChangeAccountType clears lot tracking only for an account that leaves the
// investment ledger, after the field checks. It cleared the flag of every
// edit to a regular type before any check, so a same-ledger change
// (checking to savings) with lot tracking on was saved with the flag
// cleared, where account.Service.Update refuses it (PR #241 review).
func TestChangeAccountType_SameLedgerKeepsTheLotTrackingRule(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.checking.ID, account.TypeSavings)
	if err != nil {
		t.Fatal(err)
	}
	edited := h.editedAs(h.checking.ID, account.TypeSavings)
	edited.TrackLots = true

	err = h.svc.ChangeAccountType(t.Context(), plan, edited)
	_, lots := errors.AsType[*account.TrackLotsEditError](err)
	_, invalid := errors.AsType[*types.ServiceValidationError](err)
	if !lots && !invalid {
		t.Fatalf("error = %v (%T), want the refusal of the lot tracking flag", err, err)
	}
	if got := h.accountType(h.checking.ID); got != account.TypeChecking {
		t.Errorf("type = %s, want checking", got)
	}
}

// TestChangeAccountType_RefusedChangeLeavesTheCallersAccount pins that
// ChangeAccountType does not change the account that the caller gives it. It
// cleared the lot tracking flag of that account in place before its checks,
// so a change that it then refused (here a stale plan) left the caller with
// an account that it never saved (PR #241 review).
func TestChangeAccountType_RefusedChangeLeavesTheCallersAccount(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.seedCashOnlyHSA()
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := h.invSvc.Deposit(t.Context(), h.hsa.ID, testDate(), types.MustNewMoney("15.00"), "late deposit"); err != nil {
		t.Fatal(err)
	}
	edited := h.editedAs(h.hsa.ID, account.TypeHSA)
	edited.TrackLots = true
	edited.SetNotes("moved to the register")
	want := *edited

	err = h.svc.ChangeAccountType(t.Context(), plan, edited)
	if _, stale := errors.AsType[*StalePlanError](err); !stale {
		t.Fatalf("error = %v (%T), want StalePlanError", err, err)
	}
	if !reflect.DeepEqual(*edited, want) {
		t.Errorf("the caller's account changed:\n got %+v\nwant %+v", *edited, want)
	}
}

// TestPlanAccountTypeChange_RefusesClosedAccount pins that the type of a
// closed account is locked, as its opening balance and opening date are
// (account.LockedWhileClosedError with Field "type"). A ledger move of a
// closed account rewrote the rows of a frozen account into the other
// register. A same-ledger change is refused too, so the rule is one rule for
// every type change. Reopen the account first.
func TestPlanAccountTypeChange_RefusesClosedAccount(t *testing.T) {
	t.Parallel()
	for _, to := range []account.Type{account.TypeHSA, account.TypeInvestment} {
		t.Run(string(to), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.seedCashOnlyHSA()
			hsa, err := h.accountRepo.GetByID(t.Context(), h.hsa.ID)
			if err != nil {
				t.Fatal(err)
			}
			h.closeAccount(hsa)

			_, err = h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, to)
			locked, ok := errors.AsType[*account.LockedWhileClosedError](err)
			if !ok || locked.Field != "type" {
				t.Fatalf("plan error = %v (%T), want LockedWhileClosedError for the type", err, err)
			}

			edited := *hsa
			edited.Type = to
			err = account.NewService(h.accountRepo, h.db).Update(t.Context(), &edited)
			if locked, ok := errors.AsType[*account.LockedWhileClosedError](err); !ok || locked.Field != "type" {
				t.Fatalf("Update error = %v (%T), want LockedWhileClosedError for the type", err, err)
			}
			if h.accountType(h.hsa.ID) != account.TypeHSAInvestment || h.invCount(h.hsa.ID) != 7 {
				t.Error("a refused type change wrote the type or moved rows")
			}
		})
	}

	// A plan to the type that the account has is no type change, so the
	// lock does not refuse it.
	t.Run("same type", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		hsa, err := h.accountRepo.GetByID(t.Context(), h.hsa.ID)
		if err != nil {
			t.Fatal(err)
		}
		h.closeAccount(hsa)
		plan, err := h.svc.PlanAccountTypeChange(t.Context(), h.hsa.ID, account.TypeHSAInvestment)
		if err != nil {
			t.Fatalf("plan to the same type: %v", err)
		}
		if plan.CrossesLedger() || plan.MovesRows() {
			t.Errorf("plan to the same type = %+v, want an empty plan", plan)
		}
	})
}

// TestChangeAccountType_KeepsNetWorthWithOpeningBalance pins that a
// non-zero opening balance counts the same way in both ledgers, so the move
// does not change net worth.
func TestChangeAccountType_KeepsNetWorthWithOpeningBalance(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	acct := h.newAccount("Cedar Bank HSA", account.TypeHSAInvestment, "1000.00", testDate())
	if _, err := h.invSvc.Deposit(t.Context(), acct.ID, testDate(), types.MustNewMoney("250.00"), ""); err != nil {
		t.Fatal(err)
	}
	before, err := h.invSvc.GetCashBalance(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !before.Equal(types.MustNewMoney("1250.00")) {
		t.Fatalf("investment cash = %s, want 1250 (opening 1000 + deposit 250)", before)
	}

	plan, err := h.svc.PlanAccountTypeChange(t.Context(), acct.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.NetWorthBefore.Equal(before) || !plan.NetWorthAfter.Equal(before) || plan.FutureRows != 0 {
		t.Errorf("plan net worth = %s before, %s after, %d future; want %s both, 0 future",
			plan.NetWorthBefore, plan.NetWorthAfter, plan.FutureRows, before)
	}
	if err := h.svc.ChangeAccountType(t.Context(), plan, h.editedAs(acct.ID, account.TypeHSA)); err != nil {
		t.Fatal(err)
	}
	after, err := h.accountRepo.BalanceAsOf(t.Context(), acct.ID, types.Today())
	if err != nil {
		t.Fatal(err)
	}
	if !after.Equal(before) {
		t.Errorf("register balance after the move = %s, want %s", after, before)
	}
}

// TestPlanAccountTypeChange_ReportsFutureRows pins that a cash row dated
// after today shows as a net worth difference in the plan, because the
// register counts it only from its date.
func TestPlanAccountTypeChange_ReportsFutureRows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	acct := h.newAccount("Cedar Bank HSA", account.TypeHSAInvestment, "0.00", testDate())
	future := types.Today().AddDays(10)
	for _, d := range []types.Date{testDate(), future} {
		if _, err := h.invSvc.Deposit(t.Context(), acct.ID, d, types.MustNewMoney("100.00"), ""); err != nil {
			t.Fatal(err)
		}
	}
	plan, err := h.svc.PlanAccountTypeChange(t.Context(), acct.ID, account.TypeHSA)
	if err != nil {
		t.Fatal(err)
	}
	if !plan.NetWorthBefore.Equal(types.MustNewMoney("200.00")) ||
		!plan.NetWorthAfter.Equal(types.MustNewMoney("100.00")) || plan.FutureRows != 1 {
		t.Errorf("plan = %s before, %s after, %d future; want 200, 100, 1",
			plan.NetWorthBefore, plan.NetWorthAfter, plan.FutureRows)
	}
}

// TestAccountServiceUpdate_GuardsLeftoverHoldings pins that the domain guard
// counts positions and lots, not only transaction rows.
func TestAccountServiceUpdate_GuardsLeftoverHoldings(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	acct := h.newAccount("Maple Invest HSA", account.TypeHSAInvestment, "0.00", testDate())
	if _, err := h.db.Conn().ExecContext(t.Context(), `
		INSERT INTO investment_positions (id, account_id, security_id, shares, average_cost_per_share)
		VALUES (uuidv7(), CAST(? AS UUID), uuidv7(), 10, 25.00)`, acct.ID.String()); err != nil {
		t.Fatal(err)
	}
	acctSvc := account.NewService(h.accountRepo, h.db)
	a := h.editedAs(acct.ID, account.TypeHSA)
	a.TrackLots = false
	var guard *account.LedgerChangeError
	if err := acctSvc.Update(t.Context(), a); !errors.As(err, &guard) {
		t.Fatalf("Update error = %v, want LedgerChangeError", err)
	}
}
