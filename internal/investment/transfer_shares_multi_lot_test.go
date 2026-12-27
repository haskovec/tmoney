package investment

import (
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// multiLotTransferFixture is a lot-to-lot share transfer that moves shares
// from two source lots, so the destination leg creates two lots that share
// one source_transaction_id (CRIT-05).
type multiLotTransferFixture struct {
	env          *testServiceEnv
	srcID, dstID types.ID
	secID        types.ID
	lotA, lotB   types.ID // source lots: 10 @ $10 and 20 @ $15
	srcTxnID     types.ID
	dstTxnID     types.ID
	transferDate types.Date
}

func newMultiLotTransferFixture(t *testing.T) *multiLotTransferFixture {
	t.Helper()
	env := createFullTestService(t)
	src := createLotTrackingAccount(t, env.accountRepo, "Source Lots")
	dst := createLotTrackingAccount(t, env.accountRepo, "Dest Lots")
	sec := createSec(t, env.secRepo, "TWOL")

	priceA := types.MustNewMoney("10")
	buyA, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.January, 2), types.MustNewQuantity("10"), nil, &priceA, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(A) error = %v", err)
	}
	priceB := types.MustNewMoney("15")
	buyB, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.February, 5), types.MustNewQuantity("20"), nil, &priceB, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(B) error = %v", err)
	}
	lotA, err := env.lotRepo.GetBySourceTransaction(t.Context(), buyA.ID)
	if err != nil {
		t.Fatalf("GetBySourceTransaction(A) error = %v", err)
	}
	lotB, err := env.lotRepo.GetBySourceTransaction(t.Context(), buyB.ID)
	if err != nil {
		t.Fatalf("GetBySourceTransaction(B) error = %v", err)
	}

	date := types.NewDate(2024, time.March, 4)
	res, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, types.MustNewQuantity("10"), "", []SellLotAllocation{
		{LotID: lotA.ID, Shares: types.MustNewQuantity("4")},
		{LotID: lotB.ID, Shares: types.MustNewQuantity("6")},
	})
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	f := &multiLotTransferFixture{
		env: env, srcID: src.ID, dstID: dst.ID, secID: sec.ID,
		lotA: lotA.ID, lotB: lotB.ID,
		srcTxnID: res.SourceTransaction.ID, dstTxnID: res.DestinationTransaction.ID,
		transferDate: date,
	}
	if got := f.lotShares(t, f.dstID); len(got) != 2 {
		t.Fatalf("destination lots after transfer = %v, want 2", got)
	}
	return f
}

// lotShares returns the shares of every lot (open or closed) in the account,
// by purchase date.
func (f *multiLotTransferFixture) lotShares(t *testing.T, accountID types.ID) []string {
	t.Helper()
	lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), accountID, f.secID, true)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	out := make([]string, 0, len(lots))
	for _, l := range lots {
		out = append(out, l.Shares.String())
	}
	return out
}

func (f *multiLotTransferFixture) assertLots(t *testing.T, accountID types.ID, want ...string) {
	t.Helper()
	got := f.lotShares(t, accountID)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("lots = %v, want %v", got, want)
	}
}

func TestReverseShareTransfer_MultiLotDestination(t *testing.T) {
	t.Parallel()
	t.Run("delete removes every destination lot", func(t *testing.T) {
		f := newMultiLotTransferFixture(t)

		if err := f.env.svc.DeleteTransaction(t.Context(), f.srcTxnID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}

		f.assertLots(t, f.dstID)
		f.assertLots(t, f.srcID, "10", "20")
	})

	t.Run("delete from the destination leg removes every destination lot", func(t *testing.T) {
		f := newMultiLotTransferFixture(t)

		if err := f.env.svc.DeleteTransaction(t.Context(), f.dstTxnID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}

		f.assertLots(t, f.dstID)
		f.assertLots(t, f.srcID, "10", "20")
	})

	t.Run("edit to one lot leaves one destination lot", func(t *testing.T) {
		f := newMultiLotTransferFixture(t)

		res, err := f.env.editSvc.UpdateTransferShares(t.Context(), f.srcTxnID, f.srcID, f.dstID, f.transferDate, f.secID,
			types.MustNewQuantity("5"), "", []SellLotAllocation{{LotID: f.lotA, Shares: types.MustNewQuantity("5")}})
		if err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}

		f.assertLots(t, f.dstID, "5")
		f.assertLots(t, f.srcID, "5", "20")
		dstLots, err := f.env.lotRepo.ListBySourceTransaction(t.Context(), res.DestinationTransaction.ID)
		if err != nil {
			t.Fatalf("ListBySourceTransaction() error = %v", err)
		}
		if len(dstLots) != 1 || !dstLots[0].CostPerShare.Equal(types.MustNewMoney("10")) {
			t.Errorf("destination lots of the edited transfer = %v, want one lot at $10", dstLots)
		}
	})

	t.Run("delete refused when a later destination lot was sold from", func(t *testing.T) {
		f := newMultiLotTransferFixture(t)
		dstLots, err := f.env.lotRepo.ListBySourceTransaction(t.Context(), f.dstTxnID)
		if err != nil {
			t.Fatalf("ListBySourceTransaction() error = %v", err)
		}
		if len(dstLots) != 2 {
			t.Fatalf("ListBySourceTransaction() = %d lots, want 2", len(dstLots))
		}
		// Sell from the second destination lot only: a check of only the
		// first lot would let the delete through.
		sold := dstLots[1]
		price := types.MustNewMoney("20")
		sellDate := types.NewDate(2024, time.April, 1)
		if _, err := f.env.svc.Sell(t.Context(), f.dstID, f.secID, sellDate, types.MustNewQuantity("2"), nil, &price, types.ZeroMoney, "",
			[]SellLotAllocation{{LotID: sold.ID, Shares: types.MustNewQuantity("2")}}); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		err = f.env.svc.DeleteTransaction(t.Context(), f.srcTxnID)
		if err == nil || !strings.Contains(err.Error(), sold.ID.String()) {
			t.Fatalf("DeleteTransaction() error = %v, want a refusal that names lot %s", err, sold.ID)
		}

		f.assertLots(t, f.srcID, "6", "14")
		if got := f.lotShares(t, f.dstID); len(got) != 2 {
			t.Errorf("destination lots after refused delete = %v, want both kept", got)
		}
		if _, err := f.env.invRepo.GetByID(t.Context(), f.srcTxnID); err != nil {
			t.Errorf("GetByID(source leg) error = %v, want it kept", err)
		}
	})
}
