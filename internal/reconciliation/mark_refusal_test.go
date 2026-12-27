package reconciliation

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// TestReconcileMark_RefusalAfterAWriteWritesNothing: MarkCleared and
// UnmarkCleared write their rows one at a time, and the write of a later row
// can refuse: a transfer leg whose other leg is void alone (an old file can
// have it) gives transfer.VoidLegError. The refusal must undo the write of
// each row before it, because all the rows go in one transaction.
func TestReconcileMark_RefusalAfterAWriteWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name string
		from transaction.Status // the status of both rows before the call
		mark bool
	}{
		{"mark", transaction.StatusUncleared, true},
		{"unmark", transaction.StatusCleared, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			svc, txnSvc, acctRepo := createTestReconciliationService(t)
			acct := createTestCheckingAccount(t, acctRepo, "Contoso Checking", "1000.00")
			other := createTestCheckingAccount(t, acctRepo, "Cedar Bank Checking", "500.00")

			plain := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-40.00"))
			if err := txnSvc.Create(t.Context(), plain); err != nil {
				t.Fatalf("create row: %v", err)
			}
			res, err := svc.transferSvc.Create(t.Context(), transfer.Spec{
				FromAccountID: acct.ID, ToAccountID: other.ID,
				Date: types.NewDate(2024, 1, 12), Amount: types.MustNewMoney("100.00"),
			})
			if err != nil {
				t.Fatalf("create transfer: %v", err)
			}
			for _, id := range []types.ID{plain.ID, res.From.RowID} {
				if err := svc.txnRepo.UpdateStatus(t.Context(), id, tc.from); err != nil {
					t.Fatal(err)
				}
			}
			// The other leg is void alone.
			if err := svc.txnRepo.UpdateStatus(t.Context(), res.To.RowID, transaction.StatusVoid); err != nil {
				t.Fatal(err)
			}
			if _, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("860.00")); err != nil {
				t.Fatalf("StartReconciliation: %v", err)
			}

			ids := []types.ID{plain.ID, res.From.RowID}
			if tc.mark {
				_, err = svc.MarkCleared(t.Context(), acct.ID, ids)
			} else {
				_, err = svc.UnmarkCleared(t.Context(), acct.ID, ids)
			}
			if e, ok := errors.AsType[*transfer.VoidLegError](err); !ok || e.RowID != res.To.RowID {
				t.Fatalf("%s: error = %T %v, want VoidLegError naming %s", tc.name, err, err, res.To.RowID)
			}
			for _, id := range ids {
				got, err := svc.txnRepo.GetByID(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				if got.Status != tc.from {
					t.Errorf("%s: row %s is %s after the refusal, want %s", tc.name, id, got.Status, tc.from)
				}
			}
		})
	}
}

// TestFinishCleared_ReturnsTheCompletedSession: FinishCleared gives the
// session as the finish left it, completed and with its CompletedAt, not the
// in-progress copy that it read before the finish (PR #237 review).
func TestFinishCleared_ReturnsTheCompletedSession(t *testing.T) {
	svc, txnSvc, acctRepo := createTestReconciliationService(t)
	acct := createTestCheckingAccount(t, acctRepo, "Contoso Checking", "1000.00")
	row := transaction.NewTransaction(acct.ID, types.NewDate(2024, 1, 10), types.MustNewMoney("-40.00"))
	if err := txnSvc.Create(t.Context(), row); err != nil {
		t.Fatalf("create row: %v", err)
	}
	started, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("960.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}
	if _, err := svc.MarkCleared(t.Context(), acct.ID, []types.ID{row.ID}); err != nil {
		t.Fatalf("MarkCleared: %v", err)
	}

	session, n, err := svc.FinishCleared(t.Context(), acct.ID, false)
	if err != nil {
		t.Fatalf("FinishCleared: %v", err)
	}
	if n != 1 {
		t.Errorf("reconciled %d rows, want 1", n)
	}
	if session.ID != started.ID {
		t.Fatalf("session %s, want %s", session.ID, started.ID)
	}
	if !session.IsCompleted() || !session.CompletedAt.Valid {
		t.Errorf("session status %s, CompletedAt valid %v; want completed with a CompletedAt",
			session.Status, session.CompletedAt.Valid)
	}
	stored, err := svc.reconRepo.GetByID(t.Context(), session.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !stored.CompletedAt.Timestamp.Time().Equal(session.CompletedAt.Timestamp.Time()) {
		t.Errorf("CompletedAt %v, want the stored %v", session.CompletedAt, stored.CompletedAt)
	}
}
