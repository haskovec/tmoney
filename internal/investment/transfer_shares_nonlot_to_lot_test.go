package investment

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// CRIT-04: a share transfer from an account that does not track lots into one
// that does must open a lot in the destination. Before the fix the destination
// loop ran over the (empty) lot allocations, so the source lost the shares and
// the destination received none — or, given allocations, it panicked on the
// nil source-lot slice.

// nonLotToLotFixture is a position-tracked source that holds bought shares and
// an empty lot-tracked destination.
type nonLotToLotFixture struct {
	env *testServiceEnv
	src *account.Account
	dst *account.Account
	sec *security.Security
}

func newNonLotToLotFixture(t *testing.T, ticker string, bought types.Quantity, cost types.Money) nonLotToLotFixture {
	t.Helper()
	env := createFullTestService(t)
	f := nonLotToLotFixture{
		env: env,
		src: createInvAccount(t, env.accountRepo, "Average Brokerage"),
		dst: createLotTrackingAccount(t, env.accountRepo, "Lot Brokerage"),
		sec: createSec(t, env.secRepo, ticker),
	}
	buyDate := types.NewDate(2023, time.February, 1)
	if _, err := env.svc.Deposit(f.src.ID, buyDate, cost, ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	if _, err := env.svc.Buy(f.src.ID, f.sec.ID, buyDate, bought, &cost, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	return f
}

func (f nonLotToLotFixture) srcShares(t *testing.T) types.Quantity {
	t.Helper()
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(f.src.ID, f.sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	return pos.Shares
}

func (f nonLotToLotFixture) dstLots(t *testing.T) []*Lot {
	t.Helper()
	lots, err := f.env.lotRepo.ListByAccountAndSecurity(f.dst.ID, f.sec.ID, true)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity(dst) error = %v", err)
	}
	return lots
}

func TestService_TransferShares_NonLotToLot(t *testing.T) {
	t.Run("opens one destination lot at the source average cost", func(t *testing.T) {
		f := newNonLotToLotFixture(t, "VTI", types.MustNewQuantity("50"), types.MustNewMoney("5000.00"))
		xferDate := types.NewDate(2024, time.June, 3)

		result, err := f.env.svc.TransferShares(f.src.ID, f.dst.ID, f.sec.ID, xferDate, types.MustNewQuantity("20"), "in kind", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}

		if got := f.srcShares(t).String(); got != "30" {
			t.Errorf("source shares = %s, want 30", got)
		}
		lots := f.dstLots(t)
		if len(lots) != 1 {
			t.Fatalf("destination lots = %d, want 1 (shares were lost in transit)", len(lots))
		}
		lot := lots[0]
		if got := lot.Shares.String(); got != "20" {
			t.Errorf("lot shares = %s, want 20", got)
		}
		if got := lot.OriginalShares.String(); got != "20" {
			t.Errorf("lot original shares = %s, want 20", got)
		}
		if got := lot.CostPerShare.String(); got != "100" {
			t.Errorf("lot cost per share = %s, want 100 (source average cost)", got)
		}
		if !lot.PurchaseDate.Time().Equal(xferDate.Time()) {
			t.Errorf("lot purchase date = %s, want transfer date %s", lot.PurchaseDate, xferDate)
		}
		if lot.SourceTransactionID != result.DestinationTransaction.ID {
			t.Errorf("lot source transaction = %s, want destination leg %s", lot.SourceTransactionID, result.DestinationTransaction.ID)
		}
		if got := result.DestinationTransaction.TotalAmount.String(); got != "2000" {
			t.Errorf("destination leg total = %s, want 2000", got)
		}

		holdings, err := f.env.valSvc.GetHoldings(f.dst.ID, xferDate, ValuationOptions{})
		if err != nil {
			t.Fatalf("GetHoldings(dst) error = %v", err)
		}
		if len(holdings) != 1 || holdings[0].Shares.String() != "20" {
			t.Fatalf("destination holdings = %+v, want one holding of 20 shares", holdings)
		}
		if got := holdings[0].CostBasis.String(); got != "2000" {
			t.Errorf("destination cost basis = %s, want 2000", got)
		}
	})

	t.Run("lot allocations for a non-lot source are refused before any write", func(t *testing.T) {
		f := newNonLotToLotFixture(t, "VXUS", types.MustNewQuantity("10"), types.MustNewMoney("600.00"))
		date := types.NewDate(2024, time.June, 3)
		allocs := []SellLotAllocation{{LotID: types.NewID(), Shares: types.MustNewQuantity("5")}}

		_, err := f.env.svc.TransferShares(f.src.ID, f.dst.ID, f.sec.ID, date, types.MustNewQuantity("5"), "", allocs)
		if err == nil {
			t.Fatal("TransferShares() error = nil, want refusal of lot allocations")
		}
		if !strings.Contains(err.Error(), "does not track lots") {
			t.Errorf("TransferShares() error = %q, want it to say the source does not track lots", err)
		}

		if got := f.srcShares(t).String(); got != "10" {
			t.Errorf("source shares = %s, want 10 (unchanged)", got)
		}
		if lots := f.dstLots(t); len(lots) != 0 {
			t.Errorf("destination lots = %d, want 0", len(lots))
		}
		for _, acct := range []*account.Account{f.src, f.dst} {
			txns, err := f.env.invRepo.ListByAccount(acct.ID, TransactionFilter{})
			if err != nil {
				t.Fatalf("ListByAccount(%s) error = %v", acct.Name, err)
			}
			for _, txn := range txns {
				if txn.Type == TransactionTypeTransferShares {
					t.Errorf("%s has a transfer_shares row %s after a refused transfer", acct.Name, txn.ID)
				}
			}
		}
	})

	t.Run("deleting the transfer restores the source and removes the destination lot", func(t *testing.T) {
		f := newNonLotToLotFixture(t, "BND", types.MustNewQuantity("40"), types.MustNewMoney("3000.00"))
		date := types.NewDate(2024, time.June, 3)

		result, err := f.env.svc.TransferShares(f.src.ID, f.dst.ID, f.sec.ID, date, types.MustNewQuantity("40"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		if err := f.env.svc.DeleteTransaction(result.SourceTransaction.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}

		if got := f.srcShares(t).String(); got != "40" {
			t.Errorf("source shares = %s, want 40", got)
		}
		if lots := f.dstLots(t); len(lots) != 0 {
			t.Errorf("destination lots = %d, want 0 after delete", len(lots))
		}
	})

	t.Run("editing the transfer replaces the destination lot", func(t *testing.T) {
		f := newNonLotToLotFixture(t, "VNQ", types.MustNewQuantity("30"), types.MustNewMoney("2400.00"))
		date := types.NewDate(2024, time.June, 3)

		// The whole position moves, so the source position row is deleted and
		// the edit must restore its basis from the leg, not from that row.
		result, err := f.env.svc.TransferShares(f.src.ID, f.dst.ID, f.sec.ID, date, types.MustNewQuantity("30"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		editDate := types.NewDate(2024, time.July, 1)
		edited, err := f.env.editSvc.UpdateTransferShares(result.SourceTransaction.ID, f.src.ID, f.dst.ID, editDate, f.sec.ID, types.MustNewQuantity("12"), "", nil)
		if err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}

		srcPos, err := f.env.positionRepo.GetByAccountAndSecurity(f.src.ID, f.sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
		}
		if got := srcPos.Shares.String(); got != "18" {
			t.Errorf("source shares = %s, want 18", got)
		}
		if got := srcPos.AverageCostPerShare.String(); got != "80" {
			t.Errorf("source average cost = %s, want 80", got)
		}
		if !edited.SourceTransaction.IsShareTransferSource() {
			t.Errorf("edited source leg total = %s, want a negative source leg", edited.SourceTransaction.TotalAmount)
		}
		lots := f.dstLots(t)
		if len(lots) != 1 {
			t.Fatalf("destination lots = %d, want 1", len(lots))
		}
		if got := lots[0].Shares.String(); got != "12" {
			t.Errorf("lot shares = %s, want 12", got)
		}
		if got := lots[0].CostPerShare.String(); got != "80" {
			t.Errorf("lot cost per share = %s, want 80", got)
		}
		if !lots[0].PurchaseDate.Time().Equal(editDate.Time()) {
			t.Errorf("lot purchase date = %s, want %s", lots[0].PurchaseDate, editDate)
		}
		if lots[0].SourceTransactionID != edited.DestinationTransaction.ID {
			t.Errorf("lot source transaction = %s, want new destination leg %s", lots[0].SourceTransactionID, edited.DestinationTransaction.ID)
		}
	})
}

// TestService_TransferShares_NonLotToLot_Conserves checks, over whole,
// fractional, partial and full transfers, that no share is lost or made, that
// the destination lot carries the basis on its ledger row, and that the lot is
// the one an enable-lots backfill rebuilds from the destination's ledger.
func TestService_TransferShares_NonLotToLot_Conserves(t *testing.T) {
	cases := []struct {
		name, bought, cost, moved string
	}{
		{"partial whole shares", "50", "5000.00", "20"},
		{"full position", "10", "1850.00", "10"},
		{"fractional shares", "12.5", "1000.00", "2.25"},
		{"uneven average cost", "3", "100.00", "2"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			bought := types.MustNewQuantity(tc.bought)
			moved := types.MustNewQuantity(tc.moved)
			f := newNonLotToLotFixture(t, "SEC"+string(rune('A'+i)), bought, types.MustNewMoney(tc.cost))
			srcPos, err := f.env.positionRepo.GetByAccountAndSecurity(f.src.ID, f.sec.ID)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
			}
			avgCost := srcPos.AverageCostPerShare
			date := types.NewDate(2024, time.June, 3)

			result, err := f.env.svc.TransferShares(f.src.ID, f.dst.ID, f.sec.ID, date, moved, "", nil)
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}

			lots := f.dstLots(t)
			received := types.ZeroQuantity
			for _, l := range lots {
				received = received.Add(l.Shares)
				if l.CostPerShare.Cmp(avgCost) != 0 {
					t.Errorf("lot cost per share = %s, want source average %s", l.CostPerShare, avgCost)
				}
			}
			if got := f.srcShares(t).Add(received); got.Cmp(bought) != 0 {
				t.Errorf("source + destination shares = %s, want %s", got, bought)
			}
			if received.Cmp(moved) != 0 {
				t.Errorf("destination received %s shares, want %s", received, moved)
			}
			if len(lots) == 1 && lots[0].CostBasis().Cmp(result.DestinationTransaction.TotalAmount) != 0 {
				t.Errorf("lot cost basis = %s, want destination leg total %s", lots[0].CostBasis(), result.DestinationTransaction.TotalAmount)
			}

			plan, err := f.env.svc.PlanLotBackfill(f.dst.ID, LotMethodFIFO)
			if err != nil {
				t.Fatalf("PlanLotBackfill(dst) error = %v", err)
			}
			if len(plan.Lots) != len(lots) {
				t.Fatalf("backfill plans %d lots, transfer wrote %d", len(plan.Lots), len(lots))
			}
			for j, want := range plan.Lots {
				got := lots[j]
				// The plan is not yet written; investment_lots keeps cost at
				// DECIMAL(19, 4), so compare at that scale.
				wantCost := want.CostPerShare.Decimal().Round(4)
				if got.Shares.Cmp(want.Shares) != 0 || !got.CostPerShare.Decimal().Equal(wantCost) ||
					!got.PurchaseDate.Time().Equal(want.PurchaseDate.Time()) || got.SourceTransactionID != want.SourceTransactionID {
					t.Errorf("written lot {%s @ %s on %s from %s} differs from backfill lot {%s @ %s on %s from %s}",
						got.Shares, got.CostPerShare, got.PurchaseDate, got.SourceTransactionID,
						want.Shares, want.CostPerShare, want.PurchaseDate, want.SourceTransactionID)
				}
			}
		})
	}
}

// TestService_DeleteShareTransfer_RestoresSourceBasis deletes share transfers
// out of an account that does not track lots and checks that the source
// position is the one a replay of its remaining ledger gives: the same shares
// and the same average cost. It covers part and full transfers, both kinds of
// destination, and a later buy at another price. Before the fix, a full
// transfer came back at $0 average cost.
func TestService_DeleteShareTransfer_RestoresSourceBasis(t *testing.T) {
	cases := []struct {
		name      string
		dstLots   bool
		moved     string
		laterBuy  bool
		wantShare string
		wantCost  string
	}{
		{"part to lot account", true, "15", false, "40", "75"},
		{"full to lot account", true, "40", false, "40", "75"},
		{"part to average account", false, "15", false, "40", "75"},
		{"full to average account", false, "40", false, "40", "75"},
		{"full then a later buy", true, "40", true, "50", "80"},
		{"part then a later buy", false, "15", true, "50", "80"},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := createFullTestService(t)
			src := createInvAccount(t, env.accountRepo, "Average Brokerage")
			var dst *account.Account
			if tc.dstLots {
				dst = createLotTrackingAccount(t, env.accountRepo, "Lot Brokerage")
			} else {
				dst = createInvAccount(t, env.accountRepo, "Other Brokerage")
			}
			sec := createSec(t, env.secRepo, "DEL"+string(rune('A'+i)))
			buyDate := types.NewDate(2023, time.February, 1)
			if _, err := env.svc.Deposit(src.ID, buyDate, types.MustNewMoney("10000.00"), ""); err != nil {
				t.Fatalf("Deposit() error = %v", err)
			}
			// 40 shares at $75.
			cost := types.MustNewMoney("3000.00")
			if _, err := env.svc.Buy(src.ID, sec.ID, buyDate, types.MustNewQuantity("40"), &cost, nil, types.ZeroMoney, ""); err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			result, err := env.svc.TransferShares(src.ID, dst.ID, sec.ID, types.NewDate(2024, time.June, 3), types.MustNewQuantity(tc.moved), "", nil)
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}
			if tc.laterBuy {
				// 10 shares at $100: with the 40 at $75 that is 50 at $80.
				later := types.MustNewMoney("1000.00")
				if _, err := env.svc.Buy(src.ID, sec.ID, types.NewDate(2024, time.July, 1), types.MustNewQuantity("10"), &later, nil, types.ZeroMoney, ""); err != nil {
					t.Fatalf("later Buy() error = %v", err)
				}
			}

			if err := env.svc.DeleteTransaction(result.SourceTransaction.ID); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}

			got, err := env.positionRepo.GetByAccountAndSecurity(src.ID, sec.ID)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
			}
			if got.Shares.String() != tc.wantShare || got.AverageCostPerShare.String() != tc.wantCost {
				t.Errorf("source position = %s @ %s, want %s @ %s", got.Shares, got.AverageCostPerShare, tc.wantShare, tc.wantCost)
			}

			txns, err := env.invRepo.ListByAccount(src.ID, TransactionFilter{})
			if err != nil {
				t.Fatalf("ListByAccount(src) error = %v", err)
			}
			var ledger []*Transaction
			for _, txn := range txns {
				if txn.SecurityID.Valid && txn.SecurityID.ID == sec.ID {
					ledger = append(ledger, txn)
				}
			}
			slices.SortStableFunc(ledger, func(a, b *Transaction) int {
				if c := a.Date.Time().Compare(b.Date.Time()); c != 0 {
					return c
				}
				return a.CreatedAt.Time().Compare(b.CreatedAt.Time())
			})
			want, err := env.svc.replayPosition(src.ID, sec.ID, ledger, nil)
			if err != nil {
				t.Fatalf("replayPosition() error = %v", err)
			}
			// positions keep average cost at DECIMAL(19, 4).
			wantCost := want.AverageCostPerShare.Decimal().Round(4)
			if got.Shares.Cmp(want.Shares) != 0 || !got.AverageCostPerShare.Decimal().Equal(wantCost) {
				t.Errorf("source position = %s @ %s, replay of its ledger gives %s @ %s",
					got.Shares, got.AverageCostPerShare, want.Shares, wantCost)
			}
		})
	}
}
