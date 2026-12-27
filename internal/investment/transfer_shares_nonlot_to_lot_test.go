package investment

import (
	"errors"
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
	if _, err := env.svc.Deposit(t.Context(), f.src.ID, buyDate, cost, ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	if _, err := env.svc.Buy(t.Context(), f.src.ID, f.sec.ID, buyDate, bought, &cost, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	return f
}

func (f nonLotToLotFixture) srcShares(t *testing.T) types.Quantity {
	t.Helper()
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), f.src.ID, f.sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	return pos.Shares
}

func (f nonLotToLotFixture) dstLots(t *testing.T) []*Lot {
	t.Helper()
	lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), f.dst.ID, f.sec.ID, true)
	if err != nil {
		t.Fatalf("ListByAccountAndSecurity(dst) error = %v", err)
	}
	return lots
}

func TestService_TransferShares_NonLotToLot(t *testing.T) {
	t.Parallel()
	t.Run("opens one destination lot at the source average cost", func(t *testing.T) {
		f := newNonLotToLotFixture(t, "VTI", types.MustNewQuantity("50"), types.MustNewMoney("5000.00"))
		xferDate := types.NewDate(2024, time.June, 3)

		result, err := f.env.svc.TransferShares(t.Context(), f.src.ID, f.dst.ID, f.sec.ID, xferDate, types.MustNewQuantity("20"), "in kind", nil)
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

		holdings, err := f.env.valSvc.GetHoldings(t.Context(), f.dst.ID, xferDate, ValuationOptions{})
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

		_, err := f.env.svc.TransferShares(t.Context(), f.src.ID, f.dst.ID, f.sec.ID, date, types.MustNewQuantity("5"), "", allocs)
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
			txns, err := f.env.invRepo.ListByAccount(t.Context(), acct.ID, TransactionFilter{})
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

		result, err := f.env.svc.TransferShares(t.Context(), f.src.ID, f.dst.ID, f.sec.ID, date, types.MustNewQuantity("40"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		if err := f.env.svc.DeleteTransaction(t.Context(), result.SourceTransaction.ID); err != nil {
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
		result, err := f.env.svc.TransferShares(t.Context(), f.src.ID, f.dst.ID, f.sec.ID, date, types.MustNewQuantity("30"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		editDate := types.NewDate(2024, time.July, 1)
		edited, err := f.env.editSvc.UpdateTransferShares(t.Context(), result.SourceTransaction.ID, f.src.ID, f.dst.ID, editDate, f.sec.ID, types.MustNewQuantity("12"), "", nil)
		if err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}

		srcPos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), f.src.ID, f.sec.ID)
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
	t.Parallel()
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
			srcPos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), f.src.ID, f.sec.ID)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
			}
			avgCost := srcPos.AverageCostPerShare
			date := types.NewDate(2024, time.June, 3)

			result, err := f.env.svc.TransferShares(t.Context(), f.src.ID, f.dst.ID, f.sec.ID, date, moved, "", nil)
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

			plan, err := f.env.svc.PlanLotBackfill(t.Context(), f.dst.ID, LotMethodFIFO)
			if err != nil {
				t.Fatalf("PlanLotBackfill(dst) error = %v", err)
			}
			if len(plan.Lots) != len(lots) {
				t.Fatalf("backfill plans %d lots, transfer wrote %d", len(plan.Lots), len(lots))
			}
			leg, err := f.env.invRepo.GetByID(t.Context(), result.DestinationTransaction.ID)
			if err != nil {
				t.Fatalf("GetByID(leg) error = %v", err)
			}
			for j, want := range plan.Lots {
				got := lots[j]
				// The backfill sees only the leg's total, at 4 places, so it
				// gives the lot the cost total / shares. The transfer gives
				// the lot the source's average at 8 places, which the total
				// cannot give back. Both costs give the leg's total (MED-20).
				gives := func(cost types.Money) bool {
					return transferBasis(cost, got.Shares).Equal(leg.TotalAmount)
				}
				if got.Shares.Cmp(want.Shares) != 0 || !gives(got.CostPerShare) || !gives(want.CostPerShare) ||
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
	t.Parallel()
	cases := []struct {
		name      string
		dstLots   bool
		moved     string
		laterBuy  bool
		laterSell string // shares sold on 2024-08-01; empty for none
		wantShare string
		wantCost  string
	}{
		{"part to lot account", true, "15", false, "", "40", "75"},
		{"full to lot account", true, "40", false, "", "40", "75"},
		{"part to average account", false, "15", false, "", "40", "75"},
		{"full to average account", false, "40", false, "", "40", "75"},
		{"full then a later buy", true, "40", true, "", "50", "80"},
		{"part then a later buy", false, "15", true, "", "50", "80"},
		// The sell removed basis at the average the transfer left behind, so
		// only a replay gives the average without the transfer.
		{"part then a buy and a sell", true, "15", true, "20", "30", "80"},
		{"full then a buy and a sell", false, "40", true, "5", "45", "80"},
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
			if _, err := env.svc.Deposit(t.Context(), src.ID, buyDate, types.MustNewMoney("10000.00"), ""); err != nil {
				t.Fatalf("Deposit() error = %v", err)
			}
			// 40 shares at $75.
			cost := types.MustNewMoney("3000.00")
			if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, buyDate, types.MustNewQuantity("40"), &cost, nil, types.ZeroMoney, ""); err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, types.NewDate(2024, time.June, 3), types.MustNewQuantity(tc.moved), "", nil)
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}
			if tc.laterBuy {
				// 10 shares at $100: with the 40 at $75 that is 50 at $80.
				later := types.MustNewMoney("1000.00")
				if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.July, 1), types.MustNewQuantity("10"), &later, nil, types.ZeroMoney, ""); err != nil {
					t.Fatalf("later Buy() error = %v", err)
				}
			}
			if tc.laterSell != "" {
				price := types.MustNewMoney("120.00")
				if _, err := env.svc.Sell(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.August, 1), types.MustNewQuantity(tc.laterSell), nil, &price, types.ZeroMoney, "", nil); err != nil {
					t.Fatalf("later Sell() error = %v", err)
				}
			}

			if err := env.svc.DeleteTransaction(t.Context(), result.SourceTransaction.ID); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}

			got, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
			if err != nil {
				t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
			}
			if got.Shares.String() != tc.wantShare || got.AverageCostPerShare.String() != tc.wantCost {
				t.Errorf("source position = %s @ %s, want %s @ %s", got.Shares, got.AverageCostPerShare, tc.wantShare, tc.wantCost)
			}

			assertPositionMatchesReplay(t, env, src.ID, sec.ID)
			assertPositionMatchesReplay(t, env, dst.ID, sec.ID)
		})
	}
}

// assertPositionMatchesReplay checks that the stored position of an account
// that does not track lots is the one a replay of its ledger gives. The ledger
// is replayed here, from the rows, not through the code under test.
func assertPositionMatchesReplay(t *testing.T, env *testServiceEnv, accountID, securityID types.ID) {
	t.Helper()
	acct, err := env.accountRepo.GetByID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("GetByID(account) error = %v", err)
	}
	if acct.TrackLots {
		return
	}
	got, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), accountID, securityID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	txns, err := env.invRepo.ListByAccount(t.Context(), accountID, TransactionFilter{})
	if err != nil {
		t.Fatalf("ListByAccount() error = %v", err)
	}
	var ledger []*Transaction
	for _, txn := range txns {
		if txn.SecurityID.Valid && txn.SecurityID.ID == securityID {
			ledger = append(ledger, txn)
		}
	}
	sortLedger(ledger)
	want, err := env.svc.replayPosition(accountID, securityID, ledger, nil)
	if err != nil {
		t.Fatalf("replayPosition() error = %v", err)
	}
	// A position with no shares is not stored, so it reads back at a $0
	// average whatever average the replay ends with.
	if want.Shares.IsZero() {
		want.AverageCostPerShare = types.ZeroMoney
	}
	// positions keep average cost at types.PerSharePlaces.
	wantCost := want.AverageCostPerShare.Decimal().Round(types.PerSharePlaces)
	if got.Shares.Cmp(want.Shares) != 0 || !got.AverageCostPerShare.Decimal().Equal(wantCost) {
		t.Errorf("%s position = %s @ %s, replay of its ledger gives %s @ %s",
			acct.Name, got.Shares, got.AverageCostPerShare, want.Shares, wantCost)
	}
}

// TestService_TransferShares_BackDated covers share transfers dated before
// later rows in an account that does not track lots. The shares leave at the
// average cost on the transfer date, and the positions are the ones a replay
// gives.
func TestService_TransferShares_BackDated(t *testing.T) {
	t.Parallel()
	// setup: 40 shares at $75 on 2023-02-01, then 10 at $100 on 2024-07-01.
	setup := func(t *testing.T, ticker string, dstLots bool) (*testServiceEnv, *account.Account, *account.Account, *security.Security) {
		t.Helper()
		env := createFullTestService(t)
		src := createInvAccount(t, env.accountRepo, "Average Brokerage")
		var dst *account.Account
		if dstLots {
			dst = createLotTrackingAccount(t, env.accountRepo, "Lot Brokerage")
		} else {
			dst = createInvAccount(t, env.accountRepo, "Other Brokerage")
		}
		sec := createSec(t, env.secRepo, ticker)
		if _, err := env.svc.Deposit(t.Context(), src.ID, types.NewDate(2023, time.February, 1), types.MustNewMoney("10000.00"), ""); err != nil {
			t.Fatalf("Deposit() error = %v", err)
		}
		first := types.MustNewMoney("3000.00")
		if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2023, time.February, 1), types.MustNewQuantity("40"), &first, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() error = %v", err)
		}
		later := types.MustNewMoney("1000.00")
		if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.July, 1), types.MustNewQuantity("10"), &later, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("later Buy() error = %v", err)
		}
		return env, src, dst, sec
	}
	june := types.NewDate(2024, time.June, 3)

	t.Run("a new transfer leaves at the average on its date", func(t *testing.T) {
		env, src, dst, sec := setup(t, "BDA", true)

		result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, june, types.MustNewQuantity("15"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		if got := result.DestinationTransaction.TotalAmount.String(); got != "1125" {
			t.Errorf("destination leg total = %s, want 1125 (15 @ 75, not the later average)", got)
		}
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), dst.ID, sec.ID, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity(dst) error = %v", err)
		}
		if len(lots) != 1 || lots[0].CostPerShare.String() != "75" {
			t.Fatalf("destination lots = %+v, want one lot at 75", lots)
		}
		// 25 @ 75 then 10 @ 100: 35 @ 82.14285714.
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
		}
		if pos.Shares.String() != "35" || pos.AverageCostPerShare.String() != "82.14285714" {
			t.Errorf("source position = %s @ %s, want 35 @ 82.14285714", pos.Shares, pos.AverageCostPerShare)
		}
		assertPositionMatchesReplay(t, env, src.ID, sec.ID)
	})

	t.Run("an edit keeps the average on the transfer date", func(t *testing.T) {
		env, src, dst, sec := setup(t, "BDB", false)

		result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, june, types.MustNewQuantity("15"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		edited, err := env.editSvc.UpdateTransferShares(t.Context(), result.SourceTransaction.ID, src.ID, dst.ID, june, sec.ID, types.MustNewQuantity("12"), "", nil)
		if err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}
		if got := edited.DestinationTransaction.TotalAmount.String(); got != "900" {
			t.Errorf("edited destination leg total = %s, want 900 (12 @ 75; the later buy must not reprice it)", got)
		}
		assertPositionMatchesReplay(t, env, src.ID, sec.ID)
		assertPositionMatchesReplay(t, env, dst.ID, sec.ID)
	})

	t.Run("a transfer a later sell needs is refused", func(t *testing.T) {
		env, src, dst, sec := setup(t, "BDC", true)
		proceeds := types.MustNewMoney("5400.00")
		if _, err := env.svc.Sell(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.August, 1), types.MustNewQuantity("45"), &proceeds, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}

		// 40 shares on the transfer date, but the sell of 45 needs 35 of them.
		if _, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, june, types.MustNewQuantity("15"), "", nil); err == nil {
			t.Fatal("TransferShares() error = nil, want a refusal: the later sell would be short of shares")
		}
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
		}
		if pos.Shares.String() != "5" {
			t.Errorf("source shares = %s, want 5 (unchanged)", pos.Shares)
		}
		if lots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), dst.ID, sec.ID, true); len(lots) != 0 {
			t.Errorf("destination lots = %d, want 0", len(lots))
		}
	})

	t.Run("a transfer dated before the shares were bought is refused", func(t *testing.T) {
		env, src, dst, sec := setup(t, "BDE", false)

		// The first buy is dated 2023-02-01. A transfer out on 2023-01-15 would
		// send shares the replay does not have yet, and the heal that every
		// share operation runs first would then fail for this account.
		if _, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, types.NewDate(2023, time.January, 15), types.MustNewQuantity("5"), "", nil); err == nil {
			t.Fatal("TransferShares() error = nil, want insufficient shares on the transfer date")
		}
		more := types.MustNewMoney("100.00")
		if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, types.NewDate(2024, time.September, 2), types.MustNewQuantity("1"), &more, nil, types.ZeroMoney, ""); err != nil {
			t.Fatalf("Buy() after the refused transfer error = %v", err)
		}
		assertPositionMatchesReplay(t, env, src.ID, sec.ID)
	})

	t.Run("deleting a transfer-in a later sell needs is refused", func(t *testing.T) {
		env, src, dst, sec := setup(t, "BDD", false)
		result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, june, types.MustNewQuantity("15"), "", nil)
		if err != nil {
			t.Fatalf("TransferShares() error = %v", err)
		}
		proceeds := types.MustNewMoney("1200.00")
		if _, err := env.svc.Sell(t.Context(), dst.ID, sec.ID, types.NewDate(2024, time.August, 1), types.MustNewQuantity("10"), &proceeds, nil, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell(dst) error = %v", err)
		}

		if err := env.svc.DeleteTransaction(t.Context(), result.SourceTransaction.ID); err == nil {
			t.Fatal("DeleteTransaction() error = nil, want a refusal: the destination sold the shares")
		}
		if _, err := env.invRepo.GetByID(t.Context(), result.DestinationTransaction.ID); err != nil {
			t.Errorf("destination leg is gone after a refused delete: %v", err)
		}
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), dst.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity(dst) error = %v", err)
		}
		if pos.Shares.String() != "5" {
			t.Errorf("destination shares = %s, want 5 (unchanged)", pos.Shares)
		}
	})
}

// TestService_TransferShares_ZeroBasisRefused: a share-transfer leg records
// its direction by the sign of its total, so a transfer whose basis is $0 at
// 4 places would replay as shares arriving in both accounts. It is refused.
func TestService_TransferShares_ZeroBasisRefused(t *testing.T) {
	t.Parallel()
	for _, srcLots := range []bool{false, true} {
		name := "average-cost source"
		if srcLots {
			name = "lot-tracked source"
		}
		t.Run(name, func(t *testing.T) {
			env := createFullTestService(t)
			var src *account.Account
			if srcLots {
				src = createLotTrackingAccount(t, env.accountRepo, "Penny Brokerage")
			} else {
				src = createInvAccount(t, env.accountRepo, "Penny Brokerage")
			}
			dst := createInvAccount(t, env.accountRepo, "Other Brokerage")
			sec := createSec(t, env.secRepo, "PNY")
			date := types.NewDate(2024, time.March, 1)
			if _, err := env.svc.Deposit(t.Context(), src.ID, date, types.MustNewMoney("10.00"), ""); err != nil {
				t.Fatalf("Deposit() error = %v", err)
			}
			// Shares received at no cost: a buy at exactly $0 leaves a $0 basis.
			zero := types.ZeroMoney
			if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, date, types.MustNewQuantity("1000000"), nil, &zero, types.ZeroMoney, ""); err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			var allocs []SellLotAllocation
			if srcLots {
				lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), src.ID, sec.ID, false)
				if err != nil || len(lots) != 1 {
					t.Fatalf("source lots = %v, %v; want one lot", lots, err)
				}
				allocs = []SellLotAllocation{{LotID: lots[0].ID, Shares: types.MustNewQuantity("10")}}
			}

			_, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, types.MustNewQuantity("10"), "", allocs)
			if _, ok := errors.AsType[*ZeroBasisShareTransferError](err); !ok {
				t.Fatalf("TransferShares() error = %v, want a ZeroBasisShareTransferError", err)
			}
			for _, acct := range []*account.Account{src, dst} {
				txns, err := env.invRepo.ListByAccount(t.Context(), acct.ID, TransactionFilter{})
				if err != nil {
					t.Fatalf("ListByAccount(%s) error = %v", acct.Name, err)
				}
				for _, txn := range txns {
					if txn.Type == TransactionTypeTransferShares {
						t.Errorf("%s has a transfer_shares row after a refused transfer", acct.Name)
					}
				}
			}
			// The ledger still replays: a later buy heals the pair first.
			more := types.MustNewMoney("1.00")
			if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, date, types.MustNewQuantity("1"), &more, nil, types.ZeroMoney, ""); err != nil {
				t.Fatalf("later Buy() error = %v", err)
			}
			assertPositionMatchesReplay(t, env, src.ID, sec.ID)
		})
	}
}

// TestService_TransferShares_BeforeLaterReverseSplit: a back-dated transfer
// moves shares in the units of its date. The stored position is in units after
// a later 1:10 reverse split, so the transfer must not be taken from it; the
// replay applies the split after the transfer on both sides.
func TestService_TransferShares_BeforeLaterReverseSplit(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	caSvc := NewCorporateActionService(env.caRepo, env.lotRepo, env.transactionLotRepo, env.positionRepo, env.priceRepo, env.invRepo, env.secRepo, env.accountRepo, env.db)
	src := createInvAccount(t, env.accountRepo, "Average Brokerage")
	dst := createInvAccount(t, env.accountRepo, "Other Brokerage")
	sec := createSec(t, env.secRepo, "RSPL")
	buyDate := types.NewDate(2024, time.January, 2)
	if _, err := env.svc.Deposit(t.Context(), src.ID, buyDate, types.MustNewMoney("5000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	cost := types.MustNewMoney("1000.00") // 100 @ $10
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, buyDate, types.MustNewQuantity("100"), &cost, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	if _, err := caSvc.Split(t.Context(), sec.ID, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 1, Denominator: 10}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}

	// 50 of the 100 pre-split shares; the stored position holds only 10.
	result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, types.NewDate(2024, time.February, 1), types.MustNewQuantity("50"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	if got := result.DestinationTransaction.TotalAmount.String(); got != "500" {
		t.Errorf("destination leg total = %s, want 500 (50 @ 10)", got)
	}
	for _, acct := range []*account.Account{src, dst} {
		pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, sec.ID)
		if err != nil {
			t.Fatalf("GetByAccountAndSecurity(%s) error = %v", acct.Name, err)
		}
		if pos.Shares.String() != "5" || pos.AverageCostPerShare.String() != "100" {
			t.Errorf("%s position = %s @ %s, want 5 @ 100 (50 @ 10 before the 1:10 split)", acct.Name, pos.Shares, pos.AverageCostPerShare)
		}
	}

	if err := env.svc.DeleteTransaction(t.Context(), result.SourceTransaction.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	srcPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	if srcPos.Shares.String() != "10" || srcPos.AverageCostPerShare.String() != "100" {
		t.Errorf("source position after delete = %s @ %s, want 10 @ 100", srcPos.Shares, srcPos.AverageCostPerShare)
	}
	dstPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), dst.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(dst) error = %v", err)
	}
	if !dstPos.Shares.IsZero() {
		t.Errorf("destination shares after delete = %s, want 0", dstPos.Shares)
	}
}

// TestService_TransferShares_ToLotsBeforeLaterSplit: the replay of the source
// takes the shares of a back-dated transfer out in the units of its date, so
// the lot that the transfer opens gets the later 1:10 split. It opened 50
// shares at $10, and the source lost 5 shares at $100. An edit of the memo
// keeps the lot, and a delete gives the source its shares back.
func TestService_TransferShares_ToLotsBeforeLaterSplit(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	caSvc := NewCorporateActionService(env.caRepo, env.lotRepo, env.transactionLotRepo, env.positionRepo, env.priceRepo, env.invRepo, env.secRepo, env.accountRepo, env.db)
	src := createInvAccount(t, env.accountRepo, "Average Brokerage")
	dst := createLotTrackingAccount(t, env.accountRepo, "Lot Brokerage")
	sec := createSec(t, env.secRepo, "RSPT")
	buyDate := types.NewDate(2024, time.January, 2)
	cost := types.MustNewMoney("1000.00") // 100 @ $10
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, buyDate, types.MustNewQuantity("100"), &cost, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	if _, err := caSvc.Split(t.Context(), sec.ID, types.NewDate(2024, time.March, 1), SplitParams{Numerator: 1, Denominator: 10}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}

	date := types.NewDate(2024, time.February, 1)
	result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, date, types.MustNewQuantity("50"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	wantLot := func(when string) {
		t.Helper()
		lots, err := env.lotRepo.ListByAccountAndSecurity(t.Context(), dst.ID, sec.ID, true)
		if err != nil || len(lots) != 1 {
			t.Fatalf("%s: ListByAccountAndSecurity() = %v, %v; want one lot", when, lots, err)
		}
		if l := lots[0]; l.Shares.String() != "5" || l.OriginalShares.String() != "5" || l.CostPerShare.String() != "100" {
			t.Errorf("%s: lot = %s of %s @ %s, want 5 of 5 @ 100 (50 @ 10 before the 1:10 split)", when, l.Shares, l.OriginalShares, l.CostPerShare)
		}
	}
	wantLot("after the transfer")
	srcPos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	if srcPos.Shares.String() != "5" {
		t.Errorf("source shares = %s, want 5", srcPos.Shares)
	}

	edited, err := env.editSvc.UpdateTransferShares(t.Context(), result.SourceTransaction.ID, src.ID, dst.ID, date, sec.ID, types.MustNewQuantity("50"), "memo", nil)
	if err != nil {
		t.Fatalf("UpdateTransferShares() error = %v", err)
	}
	wantLot("after an edit of the memo")

	if err := env.svc.DeleteTransaction(t.Context(), edited.SourceTransaction.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	if srcPos, err = env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID); err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	if srcPos.Shares.String() != "10" || srcPos.AverageCostPerShare.String() != "100" {
		t.Errorf("source position after delete = %s @ %s, want 10 @ 100", srcPos.Shares, srcPos.AverageCostPerShare)
	}
}

// TestUpdateTransferShares_SameDayBuyComesFirst: a buy of the transfer's date
// comes before the transfer in the ledger order, also when it was written
// after the transfer (HIGH-14). An edit that keeps the date gives the shares
// the average that includes the buy.
func TestUpdateTransferShares_SameDayBuyComesFirst(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	src := createInvAccount(t, env.accountRepo, "Average Brokerage")
	dst := createInvAccount(t, env.accountRepo, "Other Brokerage")
	sec := createSec(t, env.secRepo, "SAME")
	first := types.NewDate(2023, time.February, 1)
	day := types.NewDate(2024, time.June, 3)
	if _, err := env.svc.Deposit(t.Context(), src.ID, first, types.MustNewMoney("10000.00"), ""); err != nil {
		t.Fatalf("Deposit() error = %v", err)
	}
	cost := types.MustNewMoney("3000.00") // 40 @ $75
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, first, types.MustNewQuantity("40"), &cost, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy() error = %v", err)
	}
	result, err := env.svc.TransferShares(t.Context(), src.ID, dst.ID, sec.ID, day, types.MustNewQuantity("15"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	later := types.MustNewMoney("1000.00") // 10 @ $100, the same day, after the transfer
	if _, err := env.svc.Buy(t.Context(), src.ID, sec.ID, day, types.MustNewQuantity("10"), &later, nil, types.ZeroMoney, ""); err != nil {
		t.Fatalf("same-day Buy() error = %v", err)
	}

	edited, err := env.editSvc.UpdateTransferShares(t.Context(), result.SourceTransaction.ID, src.ID, dst.ID, day, sec.ID, types.MustNewQuantity("12"), "", nil)
	if err != nil {
		t.Fatalf("UpdateTransferShares() error = %v", err)
	}
	// 40 @ 75 and the same-day 10 @ 100 is 50 @ 80; 12 leave at 80.
	if got := edited.DestinationTransaction.TotalAmount.String(); got != "960" {
		t.Errorf("edited destination leg total = %s, want 960 (12 @ 80, after the same-day buy)", got)
	}
	pos, err := env.positionRepo.GetByAccountAndSecurity(t.Context(), src.ID, sec.ID)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(src) error = %v", err)
	}
	if pos.Shares.String() != "38" || pos.AverageCostPerShare.String() != "80" {
		t.Errorf("source position = %s @ %s, want 38 @ 80", pos.Shares, pos.AverageCostPerShare)
	}
	assertPositionMatchesReplay(t, env, src.ID, sec.ID)
	assertPositionMatchesReplay(t, env, dst.ID, sec.ID)
}
