package transaction

import (
	"context"
	"errors"
	"testing"
	"testing/quick"
	"time"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin the guards of RestoreVoidedTransaction and
// RestoreVoidedTransactionWithSplits, the undo of VoidTransaction (MED-07).
// A restore writes a live amount back onto a row, so it follows the rules of
// the void that it undoes: the account must be open, the row must not be a
// leg of a transfer or the counterpart of a split's transfer line, and the
// status that it writes back must be one that a void can have found
// (cleared or uncleared), with an amount that is not zero.

// voidedRow creates a row in acctID with amount and memo, voids it, and
// returns its ID.
func voidedRow(t *testing.T, svc *Service, acctID types.ID, amount string) types.ID {
	t.Helper()
	txn := NewTransaction(acctID, types.NewDate(2000, time.March, 1), types.MustNewMoney(amount))
	txn.SetMemo("Fictional Grocer")
	if err := svc.Create(t.Context(), txn); err != nil {
		t.Fatalf("setup: Create: %v", err)
	}
	if err := svc.VoidTransaction(t.Context(), txn.ID); err != nil {
		t.Fatalf("setup: VoidTransaction: %v", err)
	}
	return txn.ID
}

// assertStillVoid fails the test unless the row id is still as the void left
// it: void, with a zero amount and the **VOID** memo.
func assertStillVoid(t *testing.T, svc *Service, id types.ID) {
	t.Helper()
	got, err := svc.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID: %v", err)
	}
	if !got.IsVoid() || !got.Amount.IsZero() || got.Memo.String != "**VOID**" {
		t.Errorf("row after a refused restore = status %s, amount %s, memo %q; want void, 0, **VOID**",
			got.Status, got.Amount, got.Memo.String)
	}
}

// restoreVariants are the two restore verbs, called for a row with no splits.
var restoreVariants = []struct {
	name    string
	restore func(svc *Service, id types.ID, amount types.Money, memo types.NullableString, status Status) error
}{
	{"RestoreVoidedTransaction", func(svc *Service, id types.ID, amount types.Money, memo types.NullableString, status Status) error {
		return svc.RestoreVoidedTransaction(context.Background(), id, amount, memo, status)
	}},
	{"RestoreVoidedTransactionWithSplits", func(svc *Service, id types.ID, amount types.Money, memo types.NullableString, status Status) error {
		return svc.RestoreVoidedTransactionWithSplits(context.Background(), id, amount, memo, status, nil, nil)
	}},
}

// TestRestoreVoidedTransaction_RefusesClosedAccount: an account is closed
// only when it holds nothing, and a void zeroes a row, so a row voided before
// the close can be the reason the account could close. A restore after the
// close gave the closed account a balance again. It is refused, as the void
// itself is refused in a closed account, and the row stays void.
func TestRestoreVoidedTransaction_RefusesClosedAccount(t *testing.T) {
	for _, v := range restoreVariants {
		t.Run(v.name, func(t *testing.T) {
			svc, accountRepo := createTestTransactionService(t)
			acct := createTestAccount(t, accountRepo, "Checking")
			id := voidedRow(t, svc, acct.ID, "-42.00")
			closeTestAccount(t, accountRepo, acct)

			err := v.restore(svc, id, types.MustNewMoney("-42.00"),
				types.NullableString{String: "Fictional Grocer", Valid: true}, StatusUncleared)
			assertAccountClosed(t, err)
			assertStillVoid(t, svc, id)
		})
	}
}

// TestRestoreVoidedTransaction_RefusesTransferRow: VoidTransaction refuses a
// leg of a whole transfer (transfer.Service voids both legs) and the
// counterpart of a split's transfer line (the parent's void removes it). A
// restore of one such row gave a live amount to one leg of a void pair, or a
// line's counterpart that no line names. It is refused by name, as the void
// is, and the row stays void.
func TestRestoreVoidedTransaction_RefusesTransferRow(t *testing.T) {
	for _, v := range restoreVariants {
		t.Run(v.name, func(t *testing.T) {
			svc, accountRepo := createTestTransactionService(t)
			checking := createTestAccount(t, accountRepo, "Checking")
			savings := createTestAccount(t, accountRepo, "Savings")

			// A void pair as transfer.Service.Void leaves it, written straight
			// through the repository: this package has no transfer verb.
			transferID := types.NewID()
			out := NewTransaction(checking.ID, types.NewDate(2000, time.March, 1), types.ZeroMoney)
			out.SetTransfer(transferID, savings.ID)
			out.SetMemo("**VOID**")
			out.Void()
			in := NewTransaction(savings.ID, out.Date, types.ZeroMoney)
			in.SetTransfer(transferID, checking.ID)
			in.SetMemo("**VOID**")
			in.Void()
			for _, row := range []*Transaction{out, in} {
				if err := svc.txnRepo.Create(t.Context(), row); err != nil {
					t.Fatalf("setup: create void leg: %v", err)
				}
			}

			err := v.restore(svc, out.ID, types.MustNewMoney("-75.00"), types.NullableString{}, StatusUncleared)
			if _, ok := errors.AsType[*IsTransferError](err); !ok {
				t.Fatalf("restore of one leg of a void transfer = %v (%T); want *IsTransferError", err, err)
			}
			assertStillVoid(t, svc, out.ID)
		})
	}
}

// restoreStatuses holds every status a restore can be given: the two that a
// void can have found, the two that it cannot (a void refuses a reconciled
// row and a void row), and two that are not statuses.
var restoreStatuses = []Status{StatusCleared, StatusUncleared, StatusReconciled, StatusVoid, "", "pending"}

// TestRestoreVoidedTransaction_ValuesProperty: for any amount and status, a
// restore writes the row back only when the row is one that the void can have
// found: a status of cleared or uncleared, and an amount that is not zero (a
// live row with a zero amount fails Transaction.Validate). Any other restore
// is refused and leaves the row void. A restore used to write any of them: a
// reconciled row that no reconciliation made, a live $0 row, or a void row
// with an amount.
func TestRestoreVoidedTransaction_ValuesProperty(t *testing.T) {
	for _, v := range restoreVariants {
		t.Run(v.name, func(t *testing.T) {
			svc, accountRepo := createTestTransactionService(t)
			acct := createTestAccount(t, accountRepo, "Checking")

			property := func(cents int32, zero bool, pick uint8) bool {
				amount := types.NewMoneyFromDecimal(alpacadecimal.New(int64(cents), -2))
				if zero {
					amount = types.ZeroMoney
				}
				status := restoreStatuses[int(pick)%len(restoreStatuses)]
				id := voidedRow(t, svc, acct.ID, "-10.00")

				err := v.restore(svc, id, amount, types.NullableString{String: "Fictional Grocer", Valid: true}, status)

				valid := !amount.IsZero() && (status == StatusCleared || status == StatusUncleared)
				got, gerr := svc.GetByID(t.Context(), id)
				if gerr != nil {
					t.Logf("GetByID: %v", gerr)
					return false
				}
				if valid {
					if err != nil {
						t.Logf("restore of amount %s, status %q = %v; want nil", amount, status, err)
						return false
					}
					return got.Status == status && got.Amount.Equal(amount) && got.Memo.String == "Fictional Grocer"
				}
				if err == nil {
					t.Logf("restore of amount %s, status %q = nil; want a refusal", amount, status)
					return false
				}
				return got.IsVoid() && got.Amount.IsZero() && got.Memo.String == "**VOID**"
			}
			if err := quick.Check(property, &quick.Config{MaxCount: 60}); err != nil {
				t.Error(err)
			}
		})
	}
}

// TestRestoreVoidedTransaction_RefusesSplitLineCounterpart: a void
// counterpart of a split's transfer line (a void of one row before CRIT-10
// made one) is not restored alone: its line gives it its amount. The restore
// is refused with a *SplitLineCounterpartError that names the parent, as the
// void of the counterpart is, and the row stays void.
func TestRestoreVoidedTransaction_RefusesSplitLineCounterpart(t *testing.T) {
	for _, v := range restoreVariants {
		t.Run(v.name, func(t *testing.T) {
			f := setupBankXfer(t)
			cp, err := f.svc.GetByID(t.Context(), f.counterpartID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			cp.Amount = types.ZeroMoney
			cp.SetMemo("**VOID**")
			cp.Void()
			if err := f.svc.txnRepo.Update(t.Context(), cp); err != nil {
				t.Fatalf("setup: void the counterpart: %v", err)
			}

			err = v.restore(f.svc, cp.ID, types.MustNewMoney("40.00"), types.NullableString{}, StatusUncleared)
			lineErr, ok := errors.AsType[*SplitLineCounterpartError](err)
			if !ok {
				t.Fatalf("restore of a split line's counterpart = %v (%T); want *SplitLineCounterpartError", err, err)
			}
			if lineErr.ParentID != f.parentID.String() {
				t.Errorf("SplitLineCounterpartError.ParentID = %s, want %s", lineErr.ParentID, f.parentID)
			}
			assertStillVoid(t, f.svc, cp.ID)
		})
	}
}
