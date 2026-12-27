package transfer

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// shapeCase names one of the four (From, To) ledger combinations by the fixture
// accounts that produce it, so every verb can be driven across all four.
type shapeCase struct {
	name       string
	fromOf     func(h *harness) *account.Account
	toOf       func(h *harness) *account.Account
	wantKind   Kind
	fromLedger Ledger
	toLedger   Ledger
	// categorizable is false for inv↔inv, whose legs both live in
	// investment_transactions and so have no category column.
	categorizable bool
}

func allShapes() []shapeCase {
	return []shapeCase{
		{
			name:          "reg→reg",
			fromOf:        func(h *harness) *account.Account { return h.checking },
			toOf:          func(h *harness) *account.Account { return h.savings },
			wantKind:      KindRegToReg,
			fromLedger:    LedgerRegular,
			toLedger:      LedgerRegular,
			categorizable: true,
		},
		{
			name:          "inv→reg",
			fromOf:        func(h *harness) *account.Account { return h.brokerage },
			toOf:          func(h *harness) *account.Account { return h.checking },
			wantKind:      KindInvToReg,
			fromLedger:    LedgerInvestment,
			toLedger:      LedgerRegular,
			categorizable: true,
		},
		{
			name:          "reg→inv",
			fromOf:        func(h *harness) *account.Account { return h.checking },
			toOf:          func(h *harness) *account.Account { return h.brokerage },
			wantKind:      KindRegToInv,
			fromLedger:    LedgerRegular,
			toLedger:      LedgerInvestment,
			categorizable: true,
		},
		{
			name:          "inv→inv",
			fromOf:        func(h *harness) *account.Account { return h.brokerage },
			toOf:          func(h *harness) *account.Account { return h.ira },
			wantKind:      KindInvToInv,
			fromLedger:    LedgerInvestment,
			toLedger:      LedgerInvestment,
			categorizable: false,
		},
	}
}

func (sc shapeCase) spec(h *harness, amount string) Spec {
	return Spec{
		FromAccountID: sc.fromOf(h).ID,
		ToAccountID:   sc.toOf(h).ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney(amount),
		Memo:          "matrix " + sc.name,
	}
}

// =============================================================================
// Create
// =============================================================================

// TestCreate_AllFourShapes is the core claim of the design: one Create, with no
// dispatch switch, produces all four transfer shapes correctly.
func TestCreate_AllFourShapes(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			res, err := h.svc.Create(t.Context(), sc.spec(h, "400.00"))
			if err != nil {
				t.Fatalf("Create(%s) error = %v", sc.name, err)
			}

			if res.Kind != sc.wantKind {
				t.Errorf("Kind = %v, want %v", res.Kind, sc.wantKind)
			}
			if res.From.Ledger != sc.fromLedger {
				t.Errorf("From.Ledger = %v, want %v", res.From.Ledger, sc.fromLedger)
			}
			if res.To.Ledger != sc.toLedger {
				t.Errorf("To.Ledger = %v, want %v", res.To.Ledger, sc.toLedger)
			}
			if res.Before != nil {
				t.Error("Before should be nil for Create")
			}

			// Read it back through the read model and check the invariants.
			got, err := h.svc.Get(t.Context(), res.TransferID)
			if err != nil {
				t.Fatalf("Get after Create: %v", err)
			}
			assertTransfer(t, got, sc.wantKind, sc.fromOf(h).ID, sc.toOf(h).ID, "400.00")
			if got.Memo != "matrix "+sc.name {
				t.Errorf("Memo = %q, want %q", got.Memo, "matrix "+sc.name)
			}
			if got.Status != transaction.StatusUncleared {
				t.Errorf("Status = %q, want %q (the zero-value default)", got.Status, transaction.StatusUncleared)
			}
		})
	}
}

// TestCreate_InvestmentLegsAreTypedTransferCash pins the load-bearing detail
// that fails silently: GetCashBalance sums TotalAmount only over rows whose
// Type.AffectsCash(), so an investment leg written with the wrong transaction
// type stops counting as money with no error anywhere.
func TestCreate_InvestmentLegsAreTypedTransferCash(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		if sc.fromLedger != LedgerInvestment && sc.toLedger != LedgerInvestment {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			res, err := h.svc.Create(t.Context(), sc.spec(h, "250.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			for _, ref := range []LegRef{res.From, res.To} {
				if ref.Ledger != LedgerInvestment {
					continue
				}
				row, err := h.invRepo.GetByID(t.Context(), ref.RowID)
				if err != nil {
					t.Fatalf("load investment leg: %v", err)
				}
				if row.Type != investment.TransactionTypeTransferCash {
					t.Errorf("investment leg type = %q, want %q", row.Type, investment.TransactionTypeTransferCash)
				}
				if !row.Type.AffectsCash() {
					t.Errorf("investment leg type %q does not affect cash; the leg would vanish from the cash balance", row.Type)
				}
			}
		})
	}
}

// TestCreate_MovesCashBalanceOnBothSides is the end-to-end money assertion: the
// two legs must actually move the two accounts' balances by equal and opposite
// amounts.
func TestCreate_MovesCashBalanceOnBothSides(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	amount := types.MustNewMoney("321.00")

	beforeBrokerage, err := h.invSvc.GetCashBalance(t.Context(), h.brokerage.ID)
	if err != nil {
		t.Fatalf("GetCashBalance(brokerage) before: %v", err)
	}
	beforeIRA, err := h.invSvc.GetCashBalance(t.Context(), h.ira.ID)
	if err != nil {
		t.Fatalf("GetCashBalance(ira) before: %v", err)
	}

	if _, err := h.svc.Create(t.Context(), Spec{
		FromAccountID: h.brokerage.ID,
		ToAccountID:   h.ira.ID,
		Date:          testDate(),
		Amount:        amount,
	}); err != nil {
		t.Fatalf("Create: %v", err)
	}

	afterBrokerage, err := h.invSvc.GetCashBalance(t.Context(), h.brokerage.ID)
	if err != nil {
		t.Fatalf("GetCashBalance(brokerage) after: %v", err)
	}
	afterIRA, err := h.invSvc.GetCashBalance(t.Context(), h.ira.ID)
	if err != nil {
		t.Fatalf("GetCashBalance(ira) after: %v", err)
	}

	if want := beforeBrokerage.Sub(amount); !afterBrokerage.Equal(want) {
		t.Errorf("brokerage cash = %s, want %s (fell by %s)", afterBrokerage, want, amount)
	}
	if want := beforeIRA.Add(amount); !afterIRA.Equal(want) {
		t.Errorf("IRA cash = %s, want %s (rose by %s)", afterIRA, want, amount)
	}
}

// TestCreate_CategoryLandsOnRegularLegsOnly pins where a category can live.
func TestCreate_CategoryLandsOnRegularLegsOnly(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		if !sc.categorizable {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			cat := h.newCategory("Transfers Out", category.TypeExpense)

			spec := sc.spec(h, "150.00")
			spec.CategoryID = types.NullableID{ID: cat.ID, Valid: true}
			res, err := h.svc.Create(t.Context(), spec)
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			got, err := h.svc.Get(t.Context(), res.TransferID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if !got.CategoryID.Valid || got.CategoryID.ID != cat.ID {
				t.Errorf("CategoryID = %+v, want %s", got.CategoryID, cat.ID)
			}
			for _, leg := range got.Legs() {
				if leg.Ledger == LedgerInvestment && leg.CategoryID.Valid {
					t.Error("an investment leg reported a category; that table has no category column")
				}
			}
		})
	}
}

// =============================================================================
// Guard matrix
// =============================================================================

func TestCreate_GuardMatrix(t *testing.T) {
	t.Parallel()
	t.Run("non-positive amount", func(t *testing.T) {
		h := newHarness(t)
		for _, amt := range []string{"0.00", "-5.00"} {
			spec := Spec{FromAccountID: h.checking.ID, ToAccountID: h.savings.ID, Date: testDate(), Amount: types.MustNewMoney(amt)}
			_, err := h.svc.Create(t.Context(), spec)
			if _, ok := errors.AsType[*InvalidAmountError](err); !ok {
				t.Errorf("Create(amount=%s) error = %T (%v), want *InvalidAmountError", amt, err, err)
			}
		}
	})

	t.Run("same account", func(t *testing.T) {
		h := newHarness(t)
		spec := Spec{FromAccountID: h.checking.ID, ToAccountID: h.checking.ID, Date: testDate(), Amount: types.MustNewMoney("10.00")}
		_, err := h.svc.Create(t.Context(), spec)
		if _, ok := errors.AsType[*SameAccountError](err); !ok {
			t.Fatalf("error = %T (%v), want *SameAccountError", err, err)
		}
	})

	t.Run("missing account", func(t *testing.T) {
		h := newHarness(t)
		spec := Spec{FromAccountID: types.NewID(), ToAccountID: h.savings.ID, Date: testDate(), Amount: types.MustNewMoney("10.00")}
		if _, err := h.svc.Create(t.Context(), spec); err == nil {
			t.Fatal("expected an error for a missing from-account")
		}
	})

	// A closed account on EITHER side is refused, for every shape. Note that
	// inv↔inv already had this via requireInvestmentAccount, so unifying the
	// guard is not a silent behavior change for that path.
	t.Run("closed account either side", func(t *testing.T) {
		for _, sc := range allShapes() {
			for _, side := range []string{"from", "to"} {
				t.Run(sc.name+"/"+side, func(t *testing.T) {
					h := newHarness(t)
					victim := sc.fromOf(h)
					if side == "to" {
						victim = sc.toOf(h)
					}
					victim.Active = false
					if err := h.accountRepo.Update(t.Context(), victim); err != nil {
						t.Fatalf("close account: %v", err)
					}

					_, err := h.svc.Create(t.Context(), sc.spec(h, "10.00"))
					if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
						t.Fatalf("error = %T (%v), want *account.AccountClosedError", err, err)
					}
				})
			}
		}
	})

	t.Run("date before opening date either side", func(t *testing.T) {
		for _, sc := range allShapes() {
			t.Run(sc.name, func(t *testing.T) {
				h := newHarness(t)
				spec := sc.spec(h, "10.00")
				spec.Date = types.NewDate(1999, time.January, 1) // before every fixture's opening date
				if _, err := h.svc.Create(t.Context(), spec); err == nil {
					t.Fatal("expected an opening-date error")
				}
			})
		}
	})

	t.Run("missing category", func(t *testing.T) {
		h := newHarness(t)
		spec := sc0(h, "10.00")
		spec.CategoryID = types.NullableID{ID: types.NewID(), Valid: true}
		if _, err := h.svc.Create(t.Context(), spec); err == nil {
			t.Fatal("expected a not-found error for an unknown category")
		}
	})

	// NEW ENFORCEMENT for the three investment paths: internal/investment does
	// no category validation at all and its comments delegate it to the caller.
	t.Run("system category refused", func(t *testing.T) {
		for _, sc := range allShapes() {
			if !sc.categorizable {
				continue
			}
			t.Run(sc.name, func(t *testing.T) {
				h := newHarness(t)
				sys := category.NewCategory("Transfer", category.TypeExpense)
				sys.IsSystem = true
				if err := h.categoryRepo.Create(t.Context(), sys); err != nil {
					t.Fatalf("create system category: %v", err)
				}

				spec := sc.spec(h, "10.00")
				spec.CategoryID = types.NullableID{ID: sys.ID, Valid: true}
				_, err := h.svc.Create(t.Context(), spec)
				if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](err); !ok {
					t.Fatalf("error = %T (%v), want *transaction.SystemCategoryTransferError", err, err)
				}
			})
		}
	})

	// The domain home for a refusal that lives in five presentation sites today
	// and nowhere in the domain.
	t.Run("category on inv-to-inv refused", func(t *testing.T) {
		h := newHarness(t)
		cat := h.newCategory("Rollover", category.TypeExpense)
		spec := Spec{
			FromAccountID: h.brokerage.ID, ToAccountID: h.ira.ID,
			Date: testDate(), Amount: types.MustNewMoney("10.00"),
			CategoryID: types.NullableID{ID: cat.ID, Valid: true},
		}
		_, err := h.svc.Create(t.Context(), spec)
		var target *CategoryNotSupportedError
		if !errors.As(err, &target) {
			t.Fatalf("error = %T (%v), want *CategoryNotSupportedError", err, err)
		}
		if target.Kind != KindInvToInv {
			t.Errorf("Kind = %v, want KindInvToInv", target.Kind)
		}
	})

	// The status rule (step 8) is TestCreateUpdate_StatusGuard_Property.
}

// sc0 is the reg↔reg spec, used by guard cases that are shape-independent.
func sc0(h *harness, amount string) Spec { return allShapes()[0].spec(h, amount) }

// =============================================================================
// Update
// =============================================================================

// TestUpdate_AllFourShapes_EditsInPlace pins the identity-preserving property.
// investment.UpdateTransferCash deletes both legs and recreates them under a
// brand-new transfer_id, orphaning anything that referenced the old one.
func TestUpdate_AllFourShapes_EditsInPlace(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "100.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			newDate := types.NewDate(2024, time.July, 4)
			res, err := h.svc.Update(t.Context(), created.TransferID, Edit{
				Date:       newDate,
				Amount:     types.MustNewMoney("175.50"),
				Memo:       "edited",
				FromStatus: transaction.StatusCleared,
				ToStatus:   transaction.StatusCleared,
			})
			if err != nil {
				t.Fatalf("Update: %v", err)
			}

			// Identity preserved: same transfer_id, same row IDs.
			if res.TransferID != created.TransferID {
				t.Errorf("transfer_id changed: %s -> %s", created.TransferID, res.TransferID)
			}
			if res.From.RowID != created.From.RowID || res.To.RowID != created.To.RowID {
				t.Errorf("row IDs changed: (%s,%s) -> (%s,%s)",
					created.From.RowID, created.To.RowID, res.From.RowID, res.To.RowID)
			}
			if res.Before == nil {
				t.Fatal("Before is nil; Update must carry the pre-edit state")
			}
			if !res.Before.Amount.Equal(types.MustNewMoney("100.00")) {
				t.Errorf("Before.Amount = %s, want 100.00", res.Before.Amount)
			}

			got, err := h.svc.Get(t.Context(), created.TransferID)
			if err != nil {
				t.Fatalf("Get after Update: %v", err)
			}
			assertTransfer(t, got, sc.wantKind, sc.fromOf(h).ID, sc.toOf(h).ID, "175.50")
			if got.Date != newDate {
				t.Errorf("Date = %v, want %v", got.Date, newDate)
			}
			if got.Memo != "edited" {
				t.Errorf("Memo = %q, want %q", got.Memo, "edited")
			}
			if got.Status != transaction.StatusCleared {
				t.Errorf("Status = %q, want cleared", got.Status)
			}
		})
	}
}

// =============================================================================
// Status
// =============================================================================

// TestSetLegStatus_TouchesOneLegOnly is what the register's cleared toggle needs:
// clearing your side of a transfer says your bank posted it, independent of the
// other account.
func TestSetLegStatus_TouchesOneLegOnly(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "30.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}

			if _, err := h.svc.SetLegStatus(t.Context(), created.From.RowID, transaction.StatusCleared); err != nil {
				t.Fatalf("SetLegStatus: %v", err)
			}

			got, err := h.svc.Get(t.Context(), created.TransferID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			for _, leg := range got.Legs() {
				want := transaction.StatusUncleared
				if leg.RowID == created.From.RowID {
					want = transaction.StatusCleared
				}
				if leg.Status != want {
					t.Errorf("leg %s status = %q, want %q", leg.RowID, leg.Status, want)
				}
			}
		})
	}
}

// =============================================================================
// Void / Restore
// =============================================================================

func TestVoid_RegToReg_ZeroesBothLegsAndRestoreBringsThemBack(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	created, err := h.svc.Create(t.Context(), sc0(h, "500.00"))
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Snapshot before the void, RowID-addressed.
	before, err := h.svc.Get(t.Context(), created.TransferID)
	if err != nil {
		t.Fatalf("Get before void: %v", err)
	}
	snaps := make([]RestoreLeg, 0, 2)
	for _, leg := range before.Legs() {
		snaps = append(snaps, RestoreLeg{
			RowID:  leg.RowID,
			Amount: leg.Amount,
			Memo:   nullableMemo(leg.Memo),
			Status: leg.Status,
		})
	}

	if _, err := h.svc.Void(t.Context(), created.TransferID); err != nil {
		t.Fatalf("Void: %v", err)
	}

	voided, err := h.svc.Get(t.Context(), created.TransferID)
	if err != nil {
		t.Fatalf("Get after void: %v", err)
	}
	for _, leg := range voided.Legs() {
		if !leg.Amount.IsZero() {
			t.Errorf("voided leg %s amount = %s, want 0", leg.RowID, leg.Amount)
		}
		if leg.Status != transaction.StatusVoid {
			t.Errorf("voided leg %s status = %q, want void", leg.RowID, leg.Status)
		}
		if leg.Memo != transaction.VoidMemo {
			t.Errorf("voided leg %s memo = %q, want %q", leg.RowID, leg.Memo, transaction.VoidMemo)
		}
	}

	if _, err := h.svc.Restore(t.Context(), created.TransferID, snaps); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	restored, err := h.svc.Get(t.Context(), created.TransferID)
	if err != nil {
		t.Fatalf("Get after restore: %v", err)
	}
	assertTransfer(t, restored, KindRegToReg, h.checking.ID, h.savings.ID, "500.00")
	if got, want := render(restored), render(before); got != want {
		t.Errorf("restored transfer = %s, want %s", got, want)
	}
	if restored.Status != transaction.StatusUncleared {
		t.Errorf("restored status = %q, want uncleared", restored.Status)
	}
}

// TestVoid_InvestmentInvolvingIsRefusedByName replaces the misleading
// "expected 2 transactions for transfer, found 1" a user gets today.
func TestVoid_InvestmentInvolvingIsRefusedByName(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		if sc.wantKind == KindRegToReg {
			continue
		}
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "40.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			_, err = h.svc.Void(t.Context(), created.TransferID)
			if _, ok := errors.AsType[*VoidNotSupportedError](err); !ok {
				t.Fatalf("error = %T (%v), want *VoidNotSupportedError", err, err)
			}
		})
	}
}

// =============================================================================
// Delete / Recreate
// =============================================================================

func TestDelete_AllFourShapes(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "80.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			if _, err := h.svc.Delete(t.Context(), created.TransferID); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if _, err := h.svc.Get(t.Context(), created.TransferID); err == nil {
				t.Fatal("Get after Delete returned no error; both legs should be gone")
			}
		})
	}
}

// TestRecreate_ReusesTheTransferIDAndRows is what undo needs: the recreated
// transfer must be the same transfer, with the same leg rows, so a later undo
// step still addresses it and each of its legs. Each leg also gets back its own
// status: here the To leg alone was cleared before the delete.
func TestRecreate_ReusesTheTransferIDAndRows(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "90.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			transferID := created.TransferID
			if _, err := h.svc.SetLegStatus(t.Context(), created.To.RowID, transaction.StatusCleared); err != nil {
				t.Fatalf("SetLegStatus: %v", err)
			}
			deleted, err := h.svc.Delete(t.Context(), transferID)
			if err != nil {
				t.Fatalf("Delete: %v", err)
			}

			res, err := h.svc.Recreate(t.Context(), deleted.Before)
			if err != nil {
				t.Fatalf("Recreate: %v", err)
			}
			if res.TransferID != transferID {
				t.Errorf("Recreate minted a new transfer_id %s, want %s", res.TransferID, transferID)
			}
			if res.From.RowID != created.From.RowID || res.To.RowID != created.To.RowID {
				t.Errorf("Recreate wrote legs %s and %s, want the deleted rows %s and %s",
					res.From.RowID, res.To.RowID, created.From.RowID, created.To.RowID)
			}
			got, err := h.svc.Get(t.Context(), transferID)
			if err != nil {
				t.Fatalf("Get after Recreate: %v", err)
			}
			assertTransfer(t, got, sc.wantKind, sc.fromOf(h).ID, sc.toOf(h).ID, "90.00")
			if got.From.Status != transaction.StatusUncleared || got.To.Status != transaction.StatusCleared {
				t.Errorf("leg statuses after Recreate = %s and %s, want %s and %s",
					got.From.Status, got.To.Status, transaction.StatusUncleared, transaction.StatusCleared)
			}
		})
	}
}

// =============================================================================
// LinkExisting
// =============================================================================

// TestLinkExisting_LinksTwoUnrelatedRows covers transferlink's write.
func TestLinkExisting_LinksTwoUnrelatedRows(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	out := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("-200.00"))
	if err := h.txnRepo.Create(t.Context(), out); err != nil {
		t.Fatalf("create out row: %v", err)
	}
	in := transaction.NewTransaction(h.savings.ID, testDate(), types.MustNewMoney("200.00"))
	if err := h.txnRepo.Create(t.Context(), in); err != nil {
		t.Fatalf("create in row: %v", err)
	}

	transferID, err := h.svc.LinkExisting(t.Context(), out.ID, in.ID)
	if err != nil {
		t.Fatalf("LinkExisting: %v", err)
	}

	got, err := h.svc.Get(t.Context(), transferID)
	if err != nil {
		t.Fatalf("Get after LinkExisting: %v", err)
	}
	assertTransfer(t, got, KindRegToReg, h.checking.ID, h.savings.ID, "200.00")
}

// TestLinkExisting_KeepsTodaysPermissiveSemantics pins the deliberate decision
// NOT to adopt Update's guards: transferlink links reconciled rows and rows
// dated before their account's opening date today, and must keep doing so.
// Tightening that here would be a silent capability reduction.
func TestLinkExisting_KeepsTodaysPermissiveSemantics(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	out := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("-75.00"))
	out.Status = transaction.StatusReconciled
	if err := h.txnRepo.Create(t.Context(), out); err != nil {
		t.Fatalf("create reconciled out row: %v", err)
	}
	in := transaction.NewTransaction(h.savings.ID, testDate(), types.MustNewMoney("75.00"))
	in.Status = transaction.StatusReconciled
	if err := h.txnRepo.Create(t.Context(), in); err != nil {
		t.Fatalf("create reconciled in row: %v", err)
	}

	if _, err := h.svc.LinkExisting(t.Context(), out.ID, in.ID); err != nil {
		t.Fatalf("LinkExisting refused reconciled rows: %v (transferlink links them today)", err)
	}
}

func TestLinkExisting_RefusesSameAccountAndSelf(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	a := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("-10.00"))
	if err := h.txnRepo.Create(t.Context(), a); err != nil {
		t.Fatalf("create a: %v", err)
	}
	b := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("10.00"))
	if err := h.txnRepo.Create(t.Context(), b); err != nil {
		t.Fatalf("create b: %v", err)
	}

	if _, err := h.svc.LinkExisting(t.Context(), a.ID, a.ID); err == nil {
		t.Error("linking a row to itself should fail")
	}
	_, err := h.svc.LinkExisting(t.Context(), a.ID, b.ID)
	if _, ok := errors.AsType[*SameAccountError](err); !ok {
		t.Errorf("same-account link error = %T (%v), want *SameAccountError", err, err)
	}
}

// =============================================================================
// Refusals shared by every verb
// =============================================================================

// TestVerbs_RefuseSplitLines pins that every verb that changes a transfer line
// inside a multi-line split refuses it, naming the parent. Reads still succeed.
func TestVerbs_RefuseSplitLines(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	transferID, _, parentID := h.seedSplitTransferLine()

	assertSplitRefusal := func(t *testing.T, name string, err error) {
		t.Helper()
		var target *SplitLineError
		if !errors.As(err, &target) {
			t.Errorf("%s error = %T (%v), want *SplitLineError", name, err, err)
			return
		}
		if target.ParentID != parentID {
			t.Errorf("%s: ParentID = %s, want %s", name, target.ParentID, parentID)
		}
	}

	_, err := h.svc.Update(t.Context(), transferID, Edit{Date: testDate(), Amount: types.MustNewMoney("50.00")})
	assertSplitRefusal(t, "Update", err)

	_, err = h.svc.Delete(t.Context(), transferID)
	assertSplitRefusal(t, "Delete", err)

	_, err = h.svc.Void(t.Context(), transferID)
	assertSplitRefusal(t, "Void", err)

	// SetLegStatus changes only the counterpart's own row, so it does not
	// refuse a split line (TestSetLegStatus_SplitLineCounterpart).
}

// TestSetLegStatus_SplitLineCounterpart pins that the counterpart of a split's
// transfer line clears and unclears as any other leg (HIGH-43): its status is
// its own, as the status of each leg of a transfer is. The write changes only
// the counterpart's row: the parent and its splits stay as they are. A
// reconciled parent or a closed parent account does not block it, and a
// reconciled counterpart or a closed counterpart account does. Before the fix
// every status write was refused with SplitLineError, so the register's
// cleared toggle and `reconcile mark` could not clear the counterpart.
func TestSetLegStatus_SplitLineCounterpart(t *testing.T) {
	t.Parallel()

	status := func(h *harness, id types.ID) transaction.Status {
		t.Helper()
		row, err := h.txnRepo.GetByID(h.t.Context(), id)
		if err != nil {
			t.Fatalf("read row %s: %v", id, err)
		}
		return row.Status
	}
	splitsOf := func(h *harness, parentID types.ID) string {
		t.Helper()
		splits, err := h.txnSvc.GetSplits(h.t.Context(), parentID)
		if err != nil {
			t.Fatalf("GetSplits: %v", err)
		}
		out := ""
		for _, s := range splits {
			out += fmt.Sprintf("%s %s %v %v|", s.ID, s.Amount, s.TransferID, s.TransferAccountID)
		}
		return out
	}

	t.Run("clears and unclears only the counterpart", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		_, counterpart, parentID := h.seedSplitTransferLine()
		h.forceLegStatus(LedgerRegular, parentID, transaction.StatusReconciled)
		h.closeAccount(h.checking) // the parent's account
		splitsBefore := splitsOf(h, parentID)

		for _, want := range []transaction.Status{transaction.StatusCleared, transaction.StatusUncleared} {
			if _, err := h.svc.SetLegStatus(t.Context(), counterpart, want); err != nil {
				t.Fatalf("SetLegStatus(%s): %v", want, err)
			}
			if got := status(h, counterpart); got != want {
				t.Errorf("counterpart status %s, want %s", got, want)
			}
			if got := status(h, parentID); got != transaction.StatusReconciled {
				t.Errorf("parent status %s, want reconciled (unchanged)", got)
			}
			if got := splitsOf(h, parentID); got != splitsBefore {
				t.Errorf("splits changed:\n got %s\nwant %s", got, splitsBefore)
			}
		}
	})

	t.Run("reconciled counterpart refused", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		_, counterpart, _ := h.seedSplitTransferLine()
		h.forceLegStatus(LedgerRegular, counterpart, transaction.StatusReconciled)
		_, err := h.svc.SetLegStatus(t.Context(), counterpart, transaction.StatusCleared)
		if _, ok := errors.AsType[*ReconciledLegError](err); !ok {
			t.Fatalf("SetLegStatus error = %T (%v), want *ReconciledLegError", err, err)
		}
		if got := status(h, counterpart); got != transaction.StatusReconciled {
			t.Errorf("counterpart status %s, want reconciled", got)
		}
	})

	t.Run("closed counterpart account refused", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t)
		_, counterpart, _ := h.seedSplitTransferLine()
		h.closeAccount(h.savings) // the counterpart's account
		_, err := h.svc.SetLegStatus(t.Context(), counterpart, transaction.StatusCleared)
		if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
			t.Fatalf("SetLegStatus error = %T (%v), want *account.AccountClosedError", err, err)
		}
		if got := status(h, counterpart); got != transaction.StatusUncleared {
			t.Errorf("counterpart status %s, want uncleared", got)
		}
	})
}

// TestVerbs_RefuseShareTransfers closes the corruption hole: today
// investment.UpdateTransferCash never checks the row type, so a cash edit handed
// a share transfer's (or a buy's) ID deletes rows via repo.Delete WITHOUT
// calling reverseTxnEffects, silently corrupting lots and positions.
func TestVerbs_RefuseShareTransfers(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	transferID, srcLeg, dstLeg := h.seedShareTransferPair()
	before := legStates(t, h, transferID)

	assertShareRefusal := func(t *testing.T, name string, err error) {
		t.Helper()
		if _, ok := errors.AsType[*ShareTransferError](err); !ok {
			t.Errorf("%s error = %T (%v), want *ShareTransferError", name, err, err)
		}
	}

	_, err := h.svc.Void(t.Context(), transferID)
	assertShareRefusal(t, "Void", err)

	// Valid snapshots, so the refusal comes from the transfer and not from
	// checkRestoreLegs.
	_, err = h.svc.Restore(t.Context(), transferID, []RestoreLeg{
		{RowID: srcLeg, Amount: types.MustNewMoney("-1500.00"), Status: transaction.StatusUncleared},
		{RowID: dstLeg, Amount: types.MustNewMoney("1500.00"), Status: transaction.StatusUncleared},
	})
	assertShareRefusal(t, "Restore", err)

	_, err = h.svc.Update(t.Context(), transferID, Edit{Date: testDate(), Amount: types.MustNewMoney("50.00")})
	assertShareRefusal(t, "Update", err)

	_, err = h.svc.Delete(t.Context(), transferID)
	assertShareRefusal(t, "Delete", err)

	_, err = h.svc.SetLegStatus(t.Context(), srcLeg, transaction.StatusCleared)
	assertShareRefusal(t, "SetLegStatus", err)

	if after := legStates(t, h, transferID); after != before {
		t.Errorf("a refused verb wrote the share transfer:\nbefore %s\n after %s", before, after)
	}
}

// TestVerbs_RefuseReconciledLegs is NEW ENFORCEMENT for every
// investment-involving shape: grep IsReconciled in investment_service.go returns
// exactly one hit, inside FindTransferCashCounterpart, so UpdateTransferCash and
// DeleteTransaction have no reconciled guard and the TUI can silently edit and
// delete reconciled investment transfers.
//
// Both legs are checked, so a HALF-reconciled pair is refused — the case that
// matters, since reconciliation reconciles one leg at a time.
func TestVerbs_RefuseReconciledLegs(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "55.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			// Reconcile ONE leg only.
			h.forceLegStatus(created.From.Ledger, created.From.RowID, transaction.StatusReconciled)

			for name, err := range map[string]error{
				"Update": errOf(h.svc.Update(t.Context(), created.TransferID, Edit{Date: testDate(), Amount: types.MustNewMoney("1.00")})),
				"Delete": errOf(h.svc.Delete(t.Context(), created.TransferID)),
			} {
				if _, ok := errors.AsType[*ReconciledLegError](err); !ok {
					t.Errorf("%s error = %T (%v), want *ReconciledLegError", name, err, err)
				}
			}
		})
	}
}

func errOf(_ *Result, err error) error { return err }

// =============================================================================
// Atomicity
// =============================================================================

// failingQueryer wraps a real db.Queryer and errors on the Nth Exec, so a test
// can prove a mid-flow failure rolls the whole flow back rather than leaving one
// leg behind. Same shape as transaction_service_tx_test.go's.
type failingQueryer struct {
	inner  db.Queryer
	failOn int
	execN  int
}

func (f *failingQueryer) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	f.execN++
	if f.failOn != 0 && f.execN == f.failOn {
		return nil, fmt.Errorf("injected fault on exec #%d", f.execN)
	}
	return f.inner.ExecContext(ctx, query, args...)
}

func (f *failingQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	return f.inner.QueryContext(ctx, query, args...)
}

func (f *failingQueryer) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	return f.inner.QueryRowContext(ctx, query, args...)
}

// TestCreate_FaultRollsBackBothLegs runs the injection across all four shapes.
// It proves not only that WithTx works — that is proven once in internal/db —
// but that no write ESCAPED the transaction, which is the regression that would
// silently reintroduce a half-written transfer.
func TestCreate_FaultRollsBackBothLegs(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			spec := sc.spec(h, "123.00")

			err := h.db.WithTx(t.Context(), func(tx db.Queryer) error {
				// Fail the second Exec: the from leg lands, the to leg errors,
				// so the whole transaction must roll back.
				fw := &failingQueryer{inner: tx, failOn: 2}
				_, e := h.svc.InTx(fw).Create(t.Context(), spec)
				return e
			})
			if err == nil {
				t.Fatal("expected the injected fault to surface")
			}

			// Neither ledger may hold a leg.
			regRows, err := h.txnRepo.ListByAccount(t.Context(), sc.fromOf(h).ID)
			if err != nil {
				t.Fatalf("list regular rows: %v", err)
			}
			for _, r := range regRows {
				if r.TransferID.Valid {
					t.Errorf("orphaned regular transfer leg survived rollback: %s", r.ID)
				}
			}
			for _, acctID := range []types.ID{sc.fromOf(h).ID, sc.toOf(h).ID} {
				invRows, err := h.invRepo.ListByAccount(t.Context(), acctID, investment.TransactionFilter{})
				if err != nil {
					t.Fatalf("list investment rows: %v", err)
				}
				for _, r := range invRows {
					if r.TransferID.Valid {
						t.Errorf("orphaned investment transfer leg survived rollback: %s", r.ID)
					}
				}
			}
		})
	}
}

// =============================================================================
// Differential: retired
// =============================================================================
//
// TestCreate_MatchesLegacyCreateTransfer compared this package's Create against
// transaction.Service.CreateTransfer column by column while both wrote reg↔reg
// pairs. That coexistence window closed when phase 5 deleted CreateTransfer, so
// the test has served its purpose and is gone. What it was guarding — the sign
// convention, the transfer_id and mutual transfer_account_id linkage, the memo
// and category placement — is asserted directly by TestCreate_AllFourShapes and
// assertTransfer.

// =============================================================================
// Category placement across both legs
// =============================================================================

// TestCreate_MirrorsCategoryToBothRegularLegs ports an assertion from the
// deleted transaction/transfer_category_service_test.go: for a bank↔bank
// transfer BOTH rows carry the category, not just the one the read model
// happens to report.
func TestCreate_MirrorsCategoryToBothRegularLegs(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	cat := h.newCategory("Bills", category.TypeExpense)

	res, err := h.svc.Create(t.Context(), Spec{
		FromAccountID: h.checking.ID,
		ToAccountID:   h.savings.ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney("110.00"),
		CategoryID:    types.NullableID{ID: cat.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	for label, rowID := range map[string]types.ID{"from": res.From.RowID, "to": res.To.RowID} {
		row, err := h.txnRepo.GetByID(t.Context(), rowID)
		if err != nil {
			t.Fatalf("load %s leg: %v", label, err)
		}
		if !row.CategoryID.Valid || row.CategoryID.ID != cat.ID {
			t.Errorf("%s leg category = %+v, want %s", label, row.CategoryID, cat.ID)
		}
	}
}

// TestUpdate_HealsDivergentLegCategories ports the other assertion from that
// file. A pair whose two legs somehow hold DIFFERENT categories — reachable via
// transferlink's older behaviour, or by importing each side separately — must
// converge on one value after an edit rather than staying split.
//
// Under the new write path this holds by construction: planLegs puts the same
// categoryID on every leg that can store one. The test pins it so a future
// change cannot quietly reintroduce per-leg divergence.
func TestUpdate_HealsDivergentLegCategories(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	catA := h.newCategory("Bills", category.TypeExpense)
	catB := h.newCategory("Groceries", category.TypeExpense)

	res, err := h.svc.Create(t.Context(), Spec{
		FromAccountID: h.checking.ID,
		ToAccountID:   h.savings.ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney("64.00"),
		CategoryID:    types.NullableID{ID: catA.ID, Valid: true},
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}

	// Force divergence behind the service's back: give the To leg catB.
	toRow, err := h.txnRepo.GetByID(t.Context(), res.To.RowID)
	if err != nil {
		t.Fatalf("load to leg: %v", err)
	}
	toRow.SetCategory(catB.ID)
	if err := h.txnRepo.Update(t.Context(), toRow); err != nil {
		t.Fatalf("force divergence: %v", err)
	}

	// Any edit converges both legs onto the supplied category.
	if _, err := h.svc.Update(t.Context(), res.TransferID, Edit{
		Date:       testDate(),
		Amount:     types.MustNewMoney("64.00"),
		CategoryID: types.NullableID{ID: catA.ID, Valid: true},
	}); err != nil {
		t.Fatalf("Update: %v", err)
	}

	for label, rowID := range map[string]types.ID{"from": res.From.RowID, "to": res.To.RowID} {
		row, err := h.txnRepo.GetByID(t.Context(), rowID)
		if err != nil {
			t.Fatalf("reload %s leg: %v", label, err)
		}
		if !row.CategoryID.Valid || row.CategoryID.ID != catA.ID {
			t.Errorf("%s leg category = %+v, want %s (both legs must converge)", label, row.CategoryID, catA.ID)
		}
	}
}
