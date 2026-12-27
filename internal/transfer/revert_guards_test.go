package transfer

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestRevert_Refuses pins the guards of Revert, the undo of Update: it writes
// only a transfer that Update can change, back to a state that it had. Each
// case must be refused and must write nothing. The property test of the undo
// commands covers what Revert writes.
func TestRevert_Refuses(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		setup func(h *harness, before *Transfer)
		want  func(error) bool
	}{
		{"a reconciled leg", func(h *harness, before *Transfer) {
			h.forceLegStatus(before.To.Ledger, before.To.RowID, transaction.StatusReconciled)
		}, isError[*ReconciledLegError]},
		{"a snapshot with other rows", func(_ *harness, before *Transfer) {
			before.To.RowID = types.NewID()
		}, isError[*InvalidSnapshotError]},
		{"a snapshot with another From account", func(h *harness, before *Transfer) {
			before.From.AccountID = h.brokerage.ID
		}, isError[*InvalidSnapshotError]},
		{"a snapshot with another To account", func(h *harness, before *Transfer) {
			before.To.AccountID = h.brokerage.ID
		}, isError[*InvalidSnapshotError]},
		{"a snapshot with no From date", func(_ *harness, before *Transfer) {
			before.From.Date = types.Date{}
		}, isError[*InvalidSnapshotError]},
		{"a snapshot with no To date", func(_ *harness, before *Transfer) {
			before.To.Date = types.Date{}
		}, isError[*InvalidSnapshotError]},
		{"a snapshot with a reconciled leg", func(_ *harness, before *Transfer) {
			before.To.Status = transaction.StatusReconciled
		}, isError[*LegStatusError]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			id, _, _ := h.seedRegToReg("50.00", types.NullableID{})
			res, err := h.svc.Update(t.Context(), id, Edit{Date: testDate(), Amount: types.MustNewMoney("60.00"), Memo: "edited"})
			if err != nil {
				t.Fatalf("Update: %v", err)
			}
			tc.setup(h, res.Before)

			if _, err := h.svc.Revert(t.Context(), res.Before); !tc.want(err) {
				t.Fatalf("Revert() error = %v (%T)", err, err)
			}
			got, err := h.svc.Get(t.Context(), id)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}
			if got.Memo != "edited" || !got.Amount.Equal(types.MustNewMoney("60.00")) {
				t.Errorf("the refused Revert changed the transfer: amount %s, memo %q", got.Amount, got.Memo)
			}
		})
	}

	h := newHarness(t)
	if _, err := h.svc.Revert(t.Context(), nil); !isError[*InvalidSnapshotError](err) {
		t.Errorf("Revert(nil) error = %v, want an *InvalidSnapshotError", err)
	}
}

func isError[E error](err error) bool {
	_, ok := errors.AsType[E](err)
	return ok
}
