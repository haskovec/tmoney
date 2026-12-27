package transfer

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestService_ReadOnce_Property compares the import checks of a ReadOnce copy
// with those of the service, on random rows on and near the edges of the import
// window, in a bank and in an investment account.
func TestService_ReadOnce_Property(t *testing.T) {
	base := types.NewDate(2024, 6, 15)
	partners, refusals := 0, 0
	for seed := range uint64(4) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 11))
			h := newHarness(t)
			amount := func() types.Money { return types.MustNewMoney([]string{"10.00", "20.00"}[r.IntN(2)]) }
			var ids []types.ID
			for range 14 {
				day := base.AddDays(r.IntN(41) - 20)
				row := transaction.NewTransaction(h.savings.ID, day, amount())
				if err := h.txnRepo.Create(t.Context(), row); err != nil {
					t.Fatal(err)
				}
				ids = append(ids, row.ID)
				if r.IntN(2) == 0 {
					cash := investment.NewTransaction(h.brokerage.ID, day, investment.TransactionTypeDeposit, amount())
					if err := h.invRepo.Create(t.Context(), cash); err != nil {
						t.Fatal(err)
					}
				}
			}

			once := h.svc.ReadOnce()
			text := func(id types.ID, err error) string { return fmt.Sprintf("%s %v", id, err) }
			for offset := -28; offset <= 28; offset++ {
				taken := map[types.ID]bool{ids[r.IntN(len(ids))]: true}
				for _, other := range []*account.Account{h.savings, h.brokerage} {
					for _, amt := range []string{"-10.00", "-20.00"} {
						row := transaction.NewTransaction(h.checking.ID, base.AddDays(offset), types.MustNewMoney(amt))
						wantID, wantErr := h.svc.CheckFromRow(t.Context(), row, other.ID, taken)
						gotID, gotErr := once.CheckFromRow(t.Context(), row, other.ID, taken)
						if got, want := text(gotID, gotErr), text(wantID, wantErr); got != want {
							t.Errorf("day %+d, %s to %s: ReadOnce gives %s; the service gives %s", offset, amt, other.Name, got, want)
						}
						want := h.svc.CheckImportLine(t.Context(), other.ID, row.Amount, row.Date, taken)
						got := once.CheckImportLine(t.Context(), other.ID, row.Amount, row.Date, taken)
						if fmt.Sprint(got) != fmt.Sprint(want) {
							t.Errorf("day %+d, line %s to %s: ReadOnce gives %v; the service gives %v", offset, amt, other.Name, got, want)
						}
						if !wantID.IsNil() {
							partners++
						}
						if want != nil {
							refusals++
						}
					}
				}
			}

			// The copy reads each account one time, and InTx reads again.
			far := base.AddDays(100)
			late := transaction.NewTransaction(h.savings.ID, far, types.MustNewMoney("10.00"))
			if err := h.txnRepo.Create(t.Context(), late); err != nil {
				t.Fatal(err)
			}
			if err := h.invRepo.Create(t.Context(), investment.NewTransaction(h.brokerage.ID, far, investment.TransactionTypeDeposit, types.MustNewMoney("10.00"))); err != nil {
				t.Fatal(err)
			}
			for _, other := range []*account.Account{h.savings, h.brokerage} {
				line := types.MustNewMoney("-10.00")
				if err := once.CheckImportLine(t.Context(), other.ID, line, far, nil); err != nil {
					t.Errorf("the ReadOnce copy read %s again: %v", other.Name, err)
				}
				if err := once.InTx(h.db.Conn()).CheckImportLine(t.Context(), other.ID, line, far, nil); err == nil {
					t.Errorf("InTx of a ReadOnce copy must read %s from the database", other.Name)
				}
			}
			h.closeAccount(h.brokerage)
			row := transaction.NewTransaction(h.checking.ID, far, types.MustNewMoney("-10.00"))
			if _, err := once.CheckFromRow(t.Context(), row, h.brokerage.ID, nil); err != nil {
				t.Errorf("the ReadOnce copy read the accounts again: %v", err)
			}
			if _, err := h.svc.CheckFromRow(t.Context(), row, h.brokerage.ID, nil); err == nil {
				t.Error("the service must refuse a transfer to a closed account")
			}
		})
	}
	if partners == 0 || refusals == 0 {
		t.Errorf("the random rows did not cover an other side (%d) or a refusal (%d)", partners, refusals)
	}
}
