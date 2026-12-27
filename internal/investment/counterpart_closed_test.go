package investment

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// TestCounterpart_WritesRefuseClosedAccount covers the investment side of
// HIGH-08: every write of a split line's counterpart refuses a row in a closed
// account, as CreateCounterpart and UpdateCounterpartDate already did. A
// closed account is frozen, and a delete or an amount change of its row
// changes its balance. A refused write leaves the row as it was. An amount
// that is already the row's amount writes nothing, so it is not refused.
func TestCounterpart_WritesRefuseClosedAccount(t *testing.T) {
	t.Parallel()
	writes := []struct {
		name  string
		write func(cp *CounterpartService, q db.Queryer, rowID types.ID) error
	}{
		{"DeleteCounterpart", func(cp *CounterpartService, q db.Queryer, rowID types.ID) error {
			return cp.DeleteCounterpart(t.Context(), q, rowID)
		}},
		{"UpdateCounterpartAmount", func(cp *CounterpartService, q db.Queryer, rowID types.ID) error {
			return cp.UpdateCounterpartAmount(t.Context(), q, rowID, types.MustNewMoney("175.00"))
		}},
	}
	for _, w := range writes {
		for _, closed := range []bool{false, true} {
			name := w.name + "/open"
			if closed {
				name = w.name + "/closed"
			}
			t.Run(name, func(t *testing.T) {
				cp, accountRepo, invRepo, database, brokerage, checking := newCounterpartFixture(t)
				rowID, err := cp.CreateCounterpart(t.Context(), database.Conn(), brokerage.ID, checking.ID,
					types.NewDate(2024, time.March, 1), types.MustNewMoney("250.00"), "", "", types.NewID(), types.NilID)
				if err != nil {
					t.Fatalf("CreateCounterpart() error = %v", err)
				}
				if closed {
					brokerage.Active = false
					if err := accountRepo.Update(t.Context(), brokerage); err != nil {
						t.Fatalf("close the account: %v", err)
					}
				}

				err = w.write(cp, database.Conn(), rowID)
				var closedErr *account.AccountClosedError
				if closed != errors.As(err, &closedErr) {
					t.Fatalf("closed=%v: error = %v, want AccountClosedError only on a closed account", closed, err)
				}
				if !closed && err != nil {
					t.Fatalf("open account: error = %v", err)
				}

				row, getErr := invRepo.GetByID(t.Context(), rowID)
				switch {
				case closed && (getErr != nil || !row.TotalAmount.Equal(types.MustNewMoney("250.00"))):
					t.Fatalf("a refused write changed the row: %v, %v", row, getErr)
				case closed:
				case w.name == "DeleteCounterpart" && getErr == nil:
					t.Fatal("the delete left the row")
				case w.name == "UpdateCounterpartAmount" && !row.TotalAmount.Equal(types.MustNewMoney("175.00")):
					t.Fatalf("the row holds %s, want 175.00", row.TotalAmount)
				}

				if closed && w.name == "UpdateCounterpartAmount" {
					if err := cp.UpdateCounterpartAmount(t.Context(), database.Conn(), rowID, types.MustNewMoney("250.00")); err != nil {
						t.Fatalf("an amount the row already holds: error = %v, want none (nothing is written)", err)
					}
				}
			})
		}
	}
}
