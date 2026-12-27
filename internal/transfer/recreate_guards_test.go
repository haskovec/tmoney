package transfer

import (
	"errors"
	"fmt"
	"testing"

	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin the guards of Recreate, the undo of Delete (MED-07).
// Recreate writes back a transfer that Delete removed, so it must not write a
// second pair beside a transfer that is still there, and each leg gets back
// only a status that a Delete can have found on it.

// legRows counts the rows of both ledgers that carry transferID.
func (h *harness) legRows(transferID types.ID) int {
	h.t.Helper()
	var n int
	if err := h.db.Conn().QueryRowContext(h.t.Context(),
		`SELECT COUNT(*) FROM (`+legSelect+`) legs WHERE legs.transfer_id = ?`, transferID.String(),
	).Scan(&n); err != nil {
		h.t.Fatalf("count legs of %s: %v", transferID, err)
	}
	return n
}

// TestRecreate_RefusesLiveTransfer: a Recreate of a transfer that is still
// there wrote a second pair under its transfer_id when the snapshot named
// other rows (a pair of four legs, which Get reads as malformed and no verb can
// change), and failed on a primary key when it named the same rows. It is
// refused with a *LiveTransferError, and the live transfer stays as it was.
func TestRecreate_RefusesLiveTransfer(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		t.Run(sc.name, func(t *testing.T) {
			h := newHarness(t)
			created, err := h.svc.Create(t.Context(), sc.spec(h, "125.00"))
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			live, err := h.svc.Get(t.Context(), created.TransferID)
			if err != nil {
				t.Fatalf("Get: %v", err)
			}

			sameRows := *live
			newRows := *live
			newRows.From.RowID, newRows.To.RowID = types.NewID(), types.NewID()
			for _, snap := range []struct {
				name string
				t    *Transfer
			}{{"same rows", &sameRows}, {"new rows", &newRows}} {
				_, err := h.svc.Recreate(t.Context(), snap.t)
				var liveErr *LiveTransferError
				if !errors.As(err, &liveErr) {
					t.Fatalf("Recreate of a live transfer (%s) = %v (%T); want *LiveTransferError", snap.name, err, err)
				}
				if liveErr.TransferID != created.TransferID {
					t.Errorf("LiveTransferError.TransferID = %s, want %s", liveErr.TransferID, created.TransferID)
				}
				if n := h.legRows(created.TransferID); n != 2 {
					t.Errorf("rows with the transfer_id after a refused Recreate (%s) = %d, want 2", snap.name, n)
				}
			}
			got, err := h.svc.Get(t.Context(), created.TransferID)
			if err != nil {
				t.Fatalf("Get after the refused Recreate: %v", err)
			}
			assertTransfer(t, got, sc.wantKind, sc.fromOf(h).ID, sc.toOf(h).ID, "125.00")
		})
	}
}

// TestRecreate_RefusesTransferIDOfSplitLine: a transfer_id that a split's
// transfer line still names belongs to that line and its counterpart. A
// Recreate under it wrote two more rows, and the line then had three rows
// where it needs one. The line names the transfer_id also when its
// counterpart is missing (a damaged file), and Recreate refuses it then too.
func TestRecreate_RefusesTransferIDOfSplitLine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		dropCounterpart bool
		wantRows        int
	}{
		{"line with its counterpart", false, 1},
		{"line with no counterpart", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			lineID, counterpartID, _ := h.seedSplitTransferLine()
			if tc.dropCounterpart {
				if err := h.txnRepo.Delete(t.Context(), counterpartID); err != nil {
					t.Fatalf("setup: delete the line's counterpart: %v", err)
				}
			}

			created, err := h.svc.Create(t.Context(), Spec{
				FromAccountID: h.checking.ID, ToAccountID: h.savings.ID,
				Date: testDate(), Amount: types.MustNewMoney("60.00"),
			})
			if err != nil {
				t.Fatalf("Create: %v", err)
			}
			deleted, err := h.svc.Delete(t.Context(), created.TransferID)
			if err != nil {
				t.Fatalf("Delete: %v", err)
			}
			snap := *deleted.Before
			snap.TransferID = lineID

			_, err = h.svc.Recreate(t.Context(), &snap)
			if _, ok := errors.AsType[*LiveTransferError](err); !ok {
				t.Fatalf("Recreate under the transfer_id of a split line = %v (%T); want *LiveTransferError", err, err)
			}
			if n := h.legRows(lineID); n != tc.wantRows {
				t.Errorf("rows with the split line's transfer_id = %d, want %d", n, tc.wantRows)
			}
		})
	}
}

// TestRecreate_RefusesRowIDInUse: a leg's row ID that a live row has (in
// either ledger) is refused by name, not with a primary-key error from the
// database, and nothing is written.
func TestRecreate_RefusesRowIDInUse(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	created, err := h.svc.Create(t.Context(), Spec{
		FromAccountID: h.checking.ID, ToAccountID: h.savings.ID,
		Date: testDate(), Amount: types.MustNewMoney("70.00"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	deleted, err := h.svc.Delete(t.Context(), created.TransferID)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	other := transaction.NewTransaction(h.checking.ID, testDate(), types.MustNewMoney("-5.00"))
	other.ID = deleted.Before.To.RowID
	if err := h.txnRepo.Create(t.Context(), other); err != nil {
		t.Fatalf("setup: create a row with the To leg's row ID: %v", err)
	}

	_, err = h.svc.Recreate(t.Context(), deleted.Before)
	liveErr, ok := errors.AsType[*LiveTransferError](err)
	if !ok {
		t.Fatalf("Recreate with a leg row ID in use = %v (%T); want *LiveTransferError", err, err)
	}
	if liveErr.RowID != other.ID {
		t.Errorf("LiveTransferError.RowID = %s, want %s", liveErr.RowID, other.ID)
	}
	if n := h.legRows(created.TransferID); n != 0 {
		t.Errorf("rows with the transfer_id after the refused Recreate = %d, want 0", n)
	}
}

// TestRecreate_RefusesLegStatus: Delete refuses a reconciled and a void
// transfer, so a snapshot that it returns has each leg cleared or uncleared.
// Recreate checked only the transfer's status, not each leg's, so a To leg
// (or a From leg whose status differs from the transfer's) was written back
// reconciled or void: a reconciled leg that no reconciliation made, or half a
// void pair with a live amount. It is refused with a *LegStatusError, as
// SetLegStatus and Restore refuse it, and nothing is written.
func TestRecreate_RefusesLegStatus(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		for _, leg := range []string{"from", "to"} {
			for _, status := range []transaction.Status{transaction.StatusReconciled, transaction.StatusVoid, "pending"} {
				t.Run(sc.name+"/"+leg+"/"+string(status), func(t *testing.T) {
					h := newHarness(t)
					created, err := h.svc.Create(t.Context(), sc.spec(h, "33.00"))
					if err != nil {
						t.Fatalf("Create: %v", err)
					}
					deleted, err := h.svc.Delete(t.Context(), created.TransferID)
					if err != nil {
						t.Fatalf("Delete: %v", err)
					}
					snap := *deleted.Before
					if leg == "from" {
						snap.From.Status = status
					} else {
						snap.To.Status = status
					}

					_, err = h.svc.Recreate(t.Context(), &snap)
					if _, ok := errors.AsType[*LegStatusError](err); !ok {
						t.Fatalf("Recreate with a %s leg %q = %v (%T); want *LegStatusError", leg, status, err, err)
					}
					if _, err := h.svc.Get(t.Context(), created.TransferID); !errors.As(err, new(*dberrors.NotFoundError)) {
						t.Errorf("Get after the refused Recreate = %v; want NotFound (nothing written)", err)
					}
				})
			}
		}
	}
}

// TestRecreate_RefusesWhatDeleteRefuses: Delete refuses a split line and a
// transfer of shares, so no snapshot of one comes from Delete. Recreate
// writes two cash legs, so it wrote a split line back as a whole transfer,
// and a transfer of shares as a transfer of cash. It refuses both, as Delete
// does, and writes nothing.
func TestRecreate_RefusesWhatDeleteRefuses(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	created, err := h.svc.Create(t.Context(), Spec{
		FromAccountID: h.brokerage.ID, ToAccountID: h.ira.ID,
		Date: testDate(), Amount: types.MustNewMoney("80.00"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	deleted, err := h.svc.Delete(t.Context(), created.TransferID)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}

	splitLine := *deleted.Before
	splitLine.Shape = ShapeSplitLine
	if _, err := h.svc.Recreate(t.Context(), &splitLine); !errors.As(err, new(*SplitLineError)) {
		t.Errorf("Recreate of a split-line snapshot = %v (%T); want *SplitLineError", err, err)
	}
	shares := *deleted.Before
	shares.Movement = MovementShares
	if _, err := h.svc.Recreate(t.Context(), &shares); !errors.As(err, new(*ShareTransferError)) {
		t.Errorf("Recreate of a share-transfer snapshot = %v (%T); want *ShareTransferError", err, err)
	}
	if n := h.legRows(created.TransferID); n != 0 {
		t.Errorf("rows with the transfer_id after the refused Recreates = %d, want 0", n)
	}
}

// TestRecreate_RefusesSnapshotWithNoTransferID: a nil snapshot, or one with
// no transfer_id, names no transfer that Delete removed. A nil snapshot made
// Recreate panic. A snapshot with the nil transfer_id passed checkGone (no
// row has the nil UUID as its transfer_id) and wrote two legs stamped with
// it. Both are refused with an *InvalidSnapshotError, and nothing is written.
func TestRecreate_RefusesSnapshotWithNoTransferID(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	created, err := h.svc.Create(t.Context(), Spec{
		FromAccountID: h.checking.ID, ToAccountID: h.savings.ID,
		Date: testDate(), Amount: types.MustNewMoney("45.00"),
	})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	deleted, err := h.svc.Delete(t.Context(), created.TransferID)
	if err != nil {
		t.Fatalf("Delete: %v", err)
	}
	noID := *deleted.Before
	noID.TransferID = types.NilID

	for _, tc := range []struct {
		name string
		snap *Transfer
	}{{"nil snapshot", nil}, {"nil transfer_id", &noID}} {
		t.Run(tc.name, func(t *testing.T) {
			err := func() (err error) {
				defer func() {
					if r := recover(); r != nil {
						err = fmt.Errorf("panic: %v", r)
					}
				}()
				_, err = h.svc.Recreate(t.Context(), tc.snap)
				return err
			}()
			if _, ok := errors.AsType[*InvalidSnapshotError](err); !ok {
				t.Fatalf("Recreate of a %s = %v (%T); want *InvalidSnapshotError", tc.name, err, err)
			}
			if n := h.legRows(types.NilID); n != 0 {
				t.Errorf("rows with the nil transfer_id = %d, want 0", n)
			}
		})
	}
}

// TestRecreate_RefusesLegWithNoDate: Recreate gives each leg its own date
// from the snapshot, so a leg with no date was written on 0001-01-01. It is
// refused with an *InvalidSnapshotError, and nothing is written.
func TestRecreate_RefusesLegWithNoDate(t *testing.T) {
	t.Parallel()
	for _, sc := range allShapes() {
		for _, leg := range []string{"from", "to"} {
			t.Run(sc.name+"/"+leg, func(t *testing.T) {
				t.Parallel()
				h := newHarness(t)
				created, err := h.svc.Create(t.Context(), sc.spec(h, "33.00"))
				if err != nil {
					t.Fatalf("Create: %v", err)
				}
				deleted, err := h.svc.Delete(t.Context(), created.TransferID)
				if err != nil {
					t.Fatalf("Delete: %v", err)
				}
				snap := *deleted.Before
				if leg == "from" {
					snap.From.Date = types.Date{}
				} else {
					snap.To.Date = types.Date{}
				}

				_, err = h.svc.Recreate(t.Context(), &snap)
				if _, ok := errors.AsType[*InvalidSnapshotError](err); !ok {
					t.Errorf("Recreate with no date on the %s leg = %v (%T); want *InvalidSnapshotError", leg, err, err)
				}
				if n := h.legRows(created.TransferID); n != 0 {
					t.Errorf("rows with the transfer_id after the refused Recreate = %d, want 0", n)
				}
			})
		}
	}
}
