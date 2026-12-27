package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-46: a share transfer from an account that does not track lots stored
// the basis it had when it was written. A back-dated buy moved the average at
// the transfer, the replay of the sending account took the shares out at the
// new average, and the receiving account kept the old one: 40 @ 75, 15 sent,
// then 10 @ 100 back-dated before the transfer gave 35 @ 80 and 15 @ 75, so
// $3,925 of basis for $4,000 paid.

// basisFixture is one security and the accounts that trade it.
type basisFixture struct {
	env *testServiceEnv
	sec types.ID
}

func newBasisFixture(t *testing.T, ticker string) basisFixture {
	t.Helper()
	env := createFullTestService(t)
	return basisFixture{env: env, sec: createSec(t, env.secRepo, ticker).ID}
}

func basisDay(month time.Month, d int) types.Date { return types.NewDate(2024, month, d) }

func (f basisFixture) buy(t *testing.T, acct *account.Account, date types.Date, shares, price string) *Transaction {
	t.Helper()
	p := types.MustNewMoney(price)
	txn, err := f.env.svc.Buy(t.Context(), acct.ID, f.sec, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(%s @ %s on %s in %s) error = %v", shares, price, date, acct.Name, err)
	}
	return txn
}

func (f basisFixture) transfer(t *testing.T, src, dst *account.Account, date types.Date, shares string, lots ...SellLotAllocation) *ShareTransferResult {
	t.Helper()
	res, err := f.env.svc.TransferShares(t.Context(), src.ID, dst.ID, f.sec, date, types.MustNewQuantity(shares), "", lots)
	if err != nil {
		t.Fatalf("TransferShares(%s from %s to %s on %s) error = %v", shares, src.Name, dst.Name, date, err)
	}
	return res
}

// wantLegs checks the basis on both legs of a share transfer.
func (f basisFixture) wantLegs(t *testing.T, res *ShareTransferResult, basis string) {
	t.Helper()
	for _, leg := range []struct {
		id   types.ID
		want string
	}{
		{res.SourceTransaction.ID, "-" + basis},
		{res.DestinationTransaction.ID, basis},
	} {
		txn, err := f.env.invRepo.GetByID(t.Context(), leg.id)
		if err != nil {
			t.Fatalf("GetByID(leg) error = %v", err)
		}
		if got := txn.TotalAmount.Decimal().StringFixed(4); got != types.MustNewMoney(leg.want).Decimal().StringFixed(4) {
			t.Errorf("leg %s total = %s, want %s", leg.id, got, leg.want)
		}
	}
}

// wantPosition checks the stored position of the account, and that it is the
// one a replay of its ledger gives.
func (f basisFixture) wantPosition(t *testing.T, acct *account.Account, shares, avg string) {
	t.Helper()
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), acct.ID, f.sec)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity(%s) error = %v", acct.Name, err)
	}
	if pos.Shares.String() != shares || pos.AverageCostPerShare.String() != avg {
		t.Errorf("%s position = %s @ %s, want %s @ %s", acct.Name, pos.Shares, pos.AverageCostPerShare, shares, avg)
	}
	assertPositionMatchesReplay(t, f.env, acct.ID, f.sec)
}

// wantLotCost checks the cost per share of a lot and of each junction on it.
func (f basisFixture) wantLotCost(t *testing.T, lotID types.ID, cost string) {
	t.Helper()
	lot, err := f.env.lotRepo.GetByID(t.Context(), lotID)
	if err != nil {
		t.Fatalf("GetByID(lot) error = %v", err)
	}
	if lot.CostPerShare.String() != cost {
		t.Errorf("lot cost = %s, want %s", lot.CostPerShare, cost)
	}
	junctions, err := f.env.transactionLotRepo.ListByLot(t.Context(), lotID)
	if err != nil {
		t.Fatalf("ListByLot() error = %v", err)
	}
	for _, j := range junctions {
		if !j.CostPerShare.Valid || j.CostPerShare.Money.String() != cost {
			t.Errorf("junction of row %s cost = %v, want %s", j.TransactionID, j.CostPerShare, cost)
		}
	}
}

func openedLot(t *testing.T, env *testServiceEnv, dst *Transaction) *Lot {
	t.Helper()
	lots, err := env.lotRepo.ListBySourceTransaction(t.Context(), dst.ID)
	if err != nil || len(lots) != 1 {
		t.Fatalf("ListBySourceTransaction() = %d lots, %v; want 1", len(lots), err)
	}
	return lots[0]
}

func TestSentBasis_AdditionBeforeTheTransferMovesIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		day  types.Date
	}{
		{"a buy dated before the transfer", basisDay(time.March, 1)},
		{"a buy on the transfer's date written after it", basisDay(time.June, 3)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newBasisFixture(t, "SBAA")
			a := createInvAccount(t, f.env.accountRepo, "Sender")
			b := createInvAccount(t, f.env.accountRepo, "Receiver")
			f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
			res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
			f.wantLegs(t, res, "1125")

			f.buy(t, a, tc.day, "10", "100.00")

			// 40 @ 75 and 10 @ 100 is 50 @ 80; the 15 shares leave at 80.
			f.wantLegs(t, res, "1200")
			f.wantPosition(t, a, "35", "80")
			f.wantPosition(t, b, "15", "80")
		})
	}
}

func TestSentBasis_DeleteAndEditMoveIt(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBDE")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createInvAccount(t, f.env.accountRepo, "Receiver")
	first := f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
	res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
	late := f.buy(t, a, basisDay(time.March, 1), "10", "100.00")
	f.wantLegs(t, res, "1200")

	if err := f.env.svc.DeleteTransaction(t.Context(), late.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	f.wantLegs(t, res, "1125")
	f.wantPosition(t, b, "15", "75")

	price := types.MustNewMoney("85.00")
	if _, err := f.env.editSvc.UpdateBuy(t.Context(), first.ID, a.ID, f.sec, basisDay(time.January, 2), types.MustNewQuantity("40"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}
	f.wantLegs(t, res, "1275")
	f.wantPosition(t, a, "25", "85")
	f.wantPosition(t, b, "15", "85")
}

func TestSentBasis_SellThatEmptiesThePositionMovesIt(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBSE")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createInvAccount(t, f.env.accountRepo, "Receiver")
	f.buy(t, a, basisDay(time.January, 2), "10", "10.00")
	f.buy(t, a, basisDay(time.March, 1), "10", "20.00")
	res := f.transfer(t, a, b, basisDay(time.April, 1), "5")
	f.wantLegs(t, res, "75")

	// The sell empties the position before the second buy, so the transfer
	// sends shares of the second buy alone.
	price := types.MustNewMoney("12.00")
	if _, err := f.env.svc.Sell(t.Context(), a.ID, f.sec, basisDay(time.February, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}
	f.wantLegs(t, res, "100")
	f.wantPosition(t, a, "5", "20")
	f.wantPosition(t, b, "5", "20")
}

func TestSentBasis_MovesOnThroughAChain(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBCH")
	a := createInvAccount(t, f.env.accountRepo, "First")
	b := createInvAccount(t, f.env.accountRepo, "Second")
	c := createInvAccount(t, f.env.accountRepo, "Third")
	f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
	ab := f.transfer(t, a, b, basisDay(time.June, 3), "15")
	bc := f.transfer(t, b, c, basisDay(time.July, 1), "5")

	f.buy(t, a, basisDay(time.March, 1), "10", "100.00")

	f.wantLegs(t, ab, "1200")
	f.wantLegs(t, bc, "400")
	f.wantPosition(t, b, "10", "80")
	f.wantPosition(t, c, "5", "80")
}

func TestSentBasis_LotTrackingReceiver(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBLT")
	a := createInvAccount(t, f.env.accountRepo, "Average Sender")
	b := createLotTrackingAccount(t, f.env.accountRepo, "Lot Receiver")
	c := createInvAccount(t, f.env.accountRepo, "Average Onward")
	d := createLotTrackingAccount(t, f.env.accountRepo, "Lot Onward")
	f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
	ab := f.transfer(t, a, b, basisDay(time.June, 3), "15")
	lot := openedLot(t, f.env, ab.DestinationTransaction)
	f.wantLotCost(t, lot.ID, "75")

	// B sells 5 of the lot, and sends 5 on to an account that does not track
	// lots and 3 to one that does.
	price := types.MustNewMoney("90.00")
	if _, err := f.env.svc.Sell(t.Context(), b.ID, f.sec, basisDay(time.July, 1), types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, "",
		[]SellLotAllocation{{LotID: lot.ID, Shares: types.MustNewQuantity("5")}}); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}
	bc := f.transfer(t, b, c, basisDay(time.August, 1), "5", SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("5")})
	bd := f.transfer(t, b, d, basisDay(time.August, 2), "3", SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("3")})
	onward := openedLot(t, f.env, bd.DestinationTransaction)

	f.buy(t, a, basisDay(time.March, 1), "10", "100.00")

	f.wantLegs(t, ab, "1200")
	f.wantLotCost(t, lot.ID, "80")
	f.wantLegs(t, bc, "400")
	f.wantPosition(t, c, "5", "80")
	f.wantLegs(t, bd, "240")
	f.wantLotCost(t, onward.ID, "80")

	gain, err := f.env.valSvc.realizedGainLotTracked(b.ID, f.sec)
	if err != nil {
		t.Fatalf("realizedGainLotTracked() error = %v", err)
	}
	if gain.String() != "50" {
		t.Errorf("realized gain of the lot sale = %s, want 50 ((90 - 80) x 5)", gain)
	}
}

// A leg that one change moves from two sides must move by the whole of the
// difference once, not once for each side: the lot it opened moves by a
// delta, so a second move of the same leg would count it twice.
func TestSentBasis_LotMovesOnceForEachChange(t *testing.T) {
	t.Parallel()
	t.Run("an edit moves a buy between two accounts of one chain", func(t *testing.T) {
		f := newBasisFixture(t, "SBMA")
		a := createInvAccount(t, f.env.accountRepo, "First")
		b := createInvAccount(t, f.env.accountRepo, "Second")
		c := createLotTrackingAccount(t, f.env.accountRepo, "Lot Receiver")
		f.buy(t, a, basisDay(time.January, 1), "10", "100.00")
		moved := f.buy(t, a, basisDay(time.January, 10), "10", "200.00")
		ab := f.transfer(t, a, b, basisDay(time.February, 1), "10")
		bc := f.transfer(t, b, c, basisDay(time.March, 1), "10")
		lot := openedLot(t, f.env, bc.DestinationTransaction)
		f.wantLotCost(t, lot.ID, "150")

		price := types.MustNewMoney("200.00")
		if _, err := f.env.editSvc.UpdateBuy(t.Context(), moved.ID, b.ID, f.sec, basisDay(time.April, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantLegs(t, ab, "1000")
		f.wantLegs(t, bc, "1000")
		f.wantLotCost(t, lot.ID, "100")
	})

	t.Run("shares that come back before the transfer to the lot", func(t *testing.T) {
		f := newBasisFixture(t, "SBMB")
		a := createInvAccount(t, f.env.accountRepo, "Sender")
		b := createInvAccount(t, f.env.accountRepo, "Bounce")
		c := createLotTrackingAccount(t, f.env.accountRepo, "Lot Receiver")
		f.buy(t, a, basisDay(time.January, 1), "10", "100.00")
		edited := f.buy(t, a, basisDay(time.January, 10), "10", "200.00")
		ab := f.transfer(t, a, b, basisDay(time.February, 1), "10")
		price := types.MustNewMoney("150.00")
		if _, err := f.env.svc.Sell(t.Context(), a.ID, f.sec, basisDay(time.February, 15), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "", nil); err != nil {
			t.Fatalf("Sell() error = %v", err)
		}
		f.buy(t, a, basisDay(time.February, 20), "10", "150.00")
		ba := f.transfer(t, b, a, basisDay(time.March, 1), "10")
		ac := f.transfer(t, a, c, basisDay(time.April, 1), "10")
		lot := openedLot(t, f.env, ac.DestinationTransaction)
		f.wantLotCost(t, lot.ID, "150")

		price = types.MustNewMoney("100.00")
		if _, err := f.env.editSvc.UpdateBuy(t.Context(), edited.ID, a.ID, f.sec, basisDay(time.January, 10), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, ""); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		// A's 10 @ 150 and the 10 that came back at 100 average 125.
		f.wantLegs(t, ab, "1000")
		f.wantLegs(t, ba, "1000")
		f.wantLegs(t, ac, "1250")
		f.wantLotCost(t, lot.ID, "125")
	})
}

// Shares that go out of an account and come back to it on one date, through an
// account that tracks lots, move the lot again while the first move of it is
// not complete. Each move must start from the costs the one before it left.
func TestSentBasis_LotInASameDayCircle(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBCI")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createLotTrackingAccount(t, f.env.accountRepo, "Lot Receiver")
	c := createInvAccount(t, f.env.accountRepo, "Way Back")
	d := createLotTrackingAccount(t, f.env.accountRepo, "Lot Onward")
	day := basisDay(time.June, 3)
	f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
	ab := f.transfer(t, a, b, day, "15")
	lot := openedLot(t, f.env, ab.DestinationTransaction)
	take := func(shares string) SellLotAllocation {
		return SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity(shares)}
	}
	bc := f.transfer(t, b, c, day, "5", take("5"))
	ca := f.transfer(t, c, a, day, "5")
	bd := f.transfer(t, b, d, basisDay(time.July, 1), "4", take("4"))
	onward := openedLot(t, f.env, bd.DestinationTransaction)
	price := types.MustNewMoney("90.00")
	if _, err := f.env.svc.Sell(t.Context(), b.ID, f.sec, basisDay(time.July, 2), types.MustNewQuantity("3"), nil, &price, types.ZeroMoney, "", []SellLotAllocation{take("3")}); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}

	f.buy(t, a, basisDay(time.March, 1), "10", "100.00")

	// The circle adds 5 shares at the average itself, so it settles at the
	// average of the 50 shares that A paid for: 80.
	f.wantLegs(t, ab, "1200")
	f.wantLotCost(t, lot.ID, "80")
	f.wantLegs(t, bc, "400")
	f.wantLegs(t, ca, "400")
	f.wantLegs(t, bd, "320")
	f.wantLotCost(t, onward.ID, "80")
	f.wantPosition(t, a, "40", "80")
}

// wantCarried checks that every sending leg of the account carries the basis
// that a replay gives it.
func (f basisFixture) wantCarried(t *testing.T, acct *account.Account) {
	t.Helper()
	legs, err := f.env.svc.replayedSentLegs(t.Context(), acct.ID, f.sec)
	if err != nil {
		t.Fatalf("replayedSentLegs(%s) error = %v", acct.Name, err)
	}
	for _, l := range legs {
		if got := l.txn.TotalAmount.Neg(); !got.Equal(l.basis()) {
			t.Errorf("%s sent %s on %s with basis %s, the replay gives %s", acct.Name, l.txn.Shares.Quantity, l.txn.Date, got, l.basis())
		}
	}
}

// A new transfer moves the average of the account it goes to, and a transfer
// back on the same date then moves the average the new one left at.
func TestSentBasis_NewTransferInASameDayCircleMovesToo(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBNT")
	a := createInvAccount(t, f.env.accountRepo, "First")
	b := createInvAccount(t, f.env.accountRepo, "Second")
	f.buy(t, a, basisDay(time.January, 2), "10", "100.00")
	f.buy(t, b, basisDay(time.January, 2), "10", "50.00")
	f.transfer(t, b, a, basisDay(time.June, 3), "5")
	f.transfer(t, a, b, basisDay(time.June, 3), "5")
	f.wantCarried(t, a)
	f.wantCarried(t, b)
}

// The limit on the moves is for shares that go round in a circle. It must not
// refuse a change because many transfers follow it.
func TestSentBasis_ManyTransfersAreNotACircle(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBMT")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createInvAccount(t, f.env.accountRepo, "Receiver")
	f.buy(t, a, basisDay(time.January, 2), "900", "75.00")
	const n = maxLegMoves + 10
	day := basisDay(time.June, 3)
	if err := f.env.svc.runInTx(t.Context(), func(s *Service) error {
		for i := range n {
			id := types.NewID()
			for _, leg := range []struct {
				acct, other *account.Account
				total       string
			}{{a, b, "-75"}, {b, a, "75"}} {
				txn := NewTransactionWithSecurity(leg.acct.ID, day.AddDays(i), TransactionTypeTransferShares,
					types.MustNewMoney(leg.total), f.sec, types.MustNewQuantity("1"))
				txn.SetTransfer(id, leg.other.ID)
				if err := s.repo.Create(t.Context(), txn); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("writing %d transfers: error = %v", n, err)
	}

	f.buy(t, a, basisDay(time.March, 1), "225", "100.00")
	f.wantCarried(t, a)
	f.wantPosition(t, b, fmt.Sprint(n), "80")
}

func TestSentBasis_LegsTheChangeDidNotMakeAreKept(t *testing.T) {
	t.Parallel()
	t.Run("a leg that did not carry the replay's average", func(t *testing.T) {
		f := newBasisFixture(t, "SBKA")
		a := createInvAccount(t, f.env.accountRepo, "Sender")
		b := createInvAccount(t, f.env.accountRepo, "Receiver")
		f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
		// A stale basis, as a transfer written before HIGH-46 or one made
		// while the account tracked lots can have.
		for id, amount := range map[types.ID]string{res.SourceTransaction.ID: "-1000", res.DestinationTransaction.ID: "1000"} {
			if err := f.env.invRepo.UpdateTotalAmount(t.Context(), id, types.MustNewMoney(amount)); err != nil {
				t.Fatalf("UpdateTotalAmount() error = %v", err)
			}
		}

		f.buy(t, a, basisDay(time.March, 1), "10", "100.00")
		f.wantLegs(t, res, "1000")
	})

	t.Run("a transfer from an account that tracks lots", func(t *testing.T) {
		f := newBasisFixture(t, "SBKB")
		a := createLotTrackingAccount(t, f.env.accountRepo, "Lot Sender")
		b := createInvAccount(t, f.env.accountRepo, "Receiver")
		bought := f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
		lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), bought.ID)
		if err != nil {
			t.Fatalf("GetBySourceTransaction() error = %v", err)
		}
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15", SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("15")})

		f.buy(t, a, basisDay(time.March, 1), "10", "100.00")
		f.wantLegs(t, res, "1125")
	})
}

// The first sight of a leg decides. T1's stale basis is, by chance, the one the
// replay gives it after the buy and before the shares from C get their new
// basis. It must not be taken for a leg that carried the average.
func TestSentBasis_StaleLegThatAgreesByChanceIsKept(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBCA")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createInvAccount(t, f.env.accountRepo, "Receiver")
	c := createInvAccount(t, f.env.accountRepo, "Way Back")
	f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
	out := f.transfer(t, a, c, basisDay(time.February, 1), "10")
	back := f.transfer(t, c, a, basisDay(time.May, 1), "10")
	stale := f.transfer(t, a, b, basisDay(time.June, 3), "15")
	for id, amount := range map[types.ID]string{stale.SourceTransaction.ID: "-1185", stale.DestinationTransaction.ID: "1185"} {
		if err := f.env.invRepo.UpdateTotalAmount(t.Context(), id, types.MustNewMoney(amount)); err != nil {
			t.Fatalf("UpdateTotalAmount() error = %v", err)
		}
	}

	f.buy(t, a, basisDay(time.January, 15), "10", "100.00")
	// Between the two moves A holds 40 @ 80 and 10 @ 75, which is 79: 1185.
	f.wantLegs(t, out, "800")
	f.wantLegs(t, back, "800")
	f.wantLegs(t, stale, "1185")
}

// A split before the transfer changed no lot that the transfer opened. No
// replay rebuilds the receiver's stored position then, and the lot holds the
// cost, so the change is not refused.
func TestSentBasis_SplitBeforeTheLotOpened(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "SBSP")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createLotTrackingAccount(t, f.env.accountRepo, "Lot Receiver")
	f.buy(t, a, basisDay(time.January, 2), "20", "150.00")
	if _, err := newCASvc(f.env).Split(t.Context(), f.sec, basisDay(time.February, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
	res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
	lot := openedLot(t, f.env, res.DestinationTransaction)
	f.wantLotCost(t, lot.ID, "75")

	f.buy(t, a, basisDay(time.March, 1), "10", "100.00")
	f.wantLegs(t, res, "1200")
	f.wantLotCost(t, lot.ID, "80")
	// Not wantPosition: its replay does not apply splits.
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(t.Context(), a.ID, f.sec)
	if err != nil {
		t.Fatalf("GetByAccountAndSecurity() error = %v", err)
	}
	if pos.Shares.String() != "35" || pos.AverageCostPerShare.String() != "80" {
		t.Errorf("sender position = %s @ %s, want 35 @ 80", pos.Shares, pos.AverageCostPerShare)
	}
}

func TestSentBasis_Refused(t *testing.T) {
	t.Parallel()
	t.Run("the shares go round in a circle that does not settle", func(t *testing.T) {
		f := newBasisFixture(t, "SBRC")
		a := createInvAccount(t, f.env.accountRepo, "First")
		b := createInvAccount(t, f.env.accountRepo, "Second")
		f.buy(t, a, basisDay(time.January, 2), "1", "100.00")
		f.buy(t, b, basisDay(time.January, 2), "1", "50.00")
		most := f.buy(t, b, basisDay(time.January, 3), "99", "70.00")
		ba := f.transfer(t, b, a, basisDay(time.June, 3), "99")
		ab := f.transfer(t, a, b, basisDay(time.June, 3), "99")
		before := make(map[types.ID]string)
		for _, id := range []types.ID{ba.SourceTransaction.ID, ba.DestinationTransaction.ID, ab.SourceTransaction.ID, ab.DestinationTransaction.ID} {
			txn, err := f.env.invRepo.GetByID(t.Context(), id)
			if err != nil {
				t.Fatalf("GetByID() error = %v", err)
			}
			before[id] = txn.TotalAmount.String()
		}

		// Without the 99 shares, each account sends on 99 of the 100 shares
		// it holds that day: a round takes only 2 % off the difference.
		wantSentBasisRefused(t, f.env.svc.DeleteTransaction(t.Context(), most.ID))
		for id, want := range before {
			txn, err := f.env.invRepo.GetByID(t.Context(), id)
			if err != nil {
				t.Fatalf("GetByID() error = %v", err)
			}
			if got := txn.TotalAmount.String(); got != want {
				t.Errorf("leg %s total = %s after the refusal, want %s", id, got, want)
			}
		}
		f.wantRows(t, b, 4)
	})

	t.Run("the receiving account is closed", func(t *testing.T) {
		f := newBasisFixture(t, "SBRA")
		a := createInvAccount(t, f.env.accountRepo, "Sender")
		b := createInvAccount(t, f.env.accountRepo, "Closed Receiver")
		f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
		b.Close(basisDay(time.December, 31))
		if err := f.env.accountRepo.Update(t.Context(), b); err != nil {
			t.Fatalf("Update(account) error = %v", err)
		}

		p := types.MustNewMoney("100.00")
		_, err := f.env.svc.Buy(t.Context(), a.ID, f.sec, basisDay(time.March, 1), types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, "")
		wantSentBasisRefused(t, err)
		f.wantLegs(t, res, "1125")
		f.wantPosition(t, a, "25", "75")
		f.wantRows(t, a, 2)
	})

	t.Run("a split changed the lot the shares opened", func(t *testing.T) {
		f := newBasisFixture(t, "SBRB")
		a := createInvAccount(t, f.env.accountRepo, "Sender")
		b := createLotTrackingAccount(t, f.env.accountRepo, "Lot Receiver")
		f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
		if _, err := newCASvc(f.env).Split(t.Context(), f.sec, basisDay(time.July, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
			t.Fatalf("Split() error = %v", err)
		}

		p := types.MustNewMoney("100.00")
		_, err := f.env.svc.Buy(t.Context(), a.ID, f.sec, basisDay(time.March, 1), types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, "")
		wantSentBasisRefused(t, err)
		f.wantLegs(t, res, "1125")
		f.wantRows(t, a, 2)
	})
}

func wantSentBasisRefused(t *testing.T, err error) {
	t.Helper()
	if _, ok := errors.AsType[*SentBasisMoveError](err); !ok {
		t.Fatalf("error = %v (%T), want a SentBasisMoveError", err, err)
	}
}

// wantRows checks how many rows the account has in the security.
func (f basisFixture) wantRows(t *testing.T, acct *account.Account, n int) {
	t.Helper()
	txns, err := f.env.invRepo.ListByAccount(t.Context(), acct.ID, TransactionFilter{SecurityID: &f.sec})
	if err != nil {
		t.Fatalf("ListByAccount() error = %v", err)
	}
	if len(txns) != n {
		t.Errorf("%s has %d rows, want %d", acct.Name, len(txns), n)
	}
}

// TestSentBasis_Property enters random buys, sells and share transfers among
// three accounts that do not track lots and two that do, in random date
// order, then edits and deletes random rows. Dates repeat, so rows share dates
// and shares go back and forth on one date. After every change, accepted or
// refused, each sending leg must carry the basis a replay of its account gives
// it, or the cost of the lots it sent, and the receiving leg the same basis.
// Each lot a transfer opened must have the cost the transfer carries, each
// junction the cost of its lot, and each stored position the one a replay
// gives. A failure names its seed; run it again with
// -run 'TestSentBasis_Property/seed=N$'.
func TestSentBasis_Property(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	accts := []*account.Account{
		createInvAccount(t, env.accountRepo, "Property A"),
		createInvAccount(t, env.accountRepo, "Property B"),
		createInvAccount(t, env.accountRepo, "Property C"),
		createLotTrackingAccount(t, env.accountRepo, "Property Lots D"),
		createLotTrackingAccount(t, env.accountRepo, "Property Lots E"),
	}
	cases := uint64(10)
	if testing.Short() {
		cases = 4
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			m := &basisModel{
				t:     t,
				env:   env,
				accts: accts,
				sec:   createSec(t, env.secRepo, fmt.Sprintf("SBP%03d", seed)).ID,
				rng:   rand.New(rand.NewPCG(seed, 0x73656e74)),
			}
			// Shares to send from the start, or most steps are refused.
			for _, a := range accts {
				for range 2 {
					if what, err := m.buy(a, types.NewDate(2024, time.January, 1+m.rng.IntN(5)), types.MustNewQuantity("20")); err != nil {
						t.Fatalf("%s: error = %v", what, err)
					}
				}
			}
			for range 18 {
				m.step()
			}
		})
	}
}

type basisModel struct {
	t     *testing.T
	env   *testServiceEnv
	accts []*account.Account
	sec   types.ID
	rng   *rand.Rand
	days  []types.Date // the dates used, so that rows share them
}

// day is a random date, 1 time in 3 one that a row already used.
func (m *basisModel) day() types.Date {
	if len(m.days) > 0 && m.rng.IntN(3) == 0 {
		return m.days[m.rng.IntN(len(m.days))]
	}
	d := types.NewDate(2024, time.January, 1).AddDays(m.rng.IntN(40))
	m.days = append(m.days, d)
	return d
}

// allocate takes shares from one or two random open lots of the account. The
// date it returns is not before the day each lot came to the account.
func (m *basisModel) allocate(acct *account.Account) (types.Date, types.Quantity, []SellLotAllocation) {
	lots, err := m.env.lotRepo.ListByAccountAndSecurity(m.t.Context(), acct.ID, m.sec, false)
	if err != nil {
		m.t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	m.rng.Shuffle(len(lots), func(i, j int) { lots[i], lots[j] = lots[j], lots[i] })
	date, total := m.day(), types.ZeroQuantity
	var allocs []SellLotAllocation
	for _, lot := range lots[:min(len(lots), 1+m.rng.IntN(2))] {
		take := m.shares()
		if lot.Shares.Cmp(take) < 0 {
			take = lot.Shares
		}
		opened, err := m.env.invRepo.GetByID(m.t.Context(), lot.SourceTransactionID)
		if err != nil {
			m.t.Fatalf("GetByID(the row that opened a lot) error = %v", err)
		}
		if date.Time().Before(opened.Date.Time()) {
			date = opened.Date
		}
		total = total.Add(take)
		allocs = append(allocs, SellLotAllocation{LotID: lot.ID, Shares: take})
	}
	return date, total, allocs
}

func (m *basisModel) acct() *account.Account { return m.accts[m.rng.IntN(len(m.accts))] }

func (m *basisModel) shares() types.Quantity {
	return types.MustNewQuantity(fmt.Sprintf("%d.%02d", 1+m.rng.IntN(15), m.rng.IntN(100)))
}

func (m *basisModel) price() *types.Money {
	p := types.MustNewMoney(fmt.Sprintf("%d.%02d", 5+m.rng.IntN(200), m.rng.IntN(100)))
	return &p
}

// rows returns the account's rows in the security of the given type.
func (m *basisModel) rows(acct *account.Account, typ TransactionType) []*Transaction {
	txns, err := m.env.invRepo.ListByAccount(m.t.Context(), acct.ID, TransactionFilter{SecurityID: &m.sec})
	if err != nil {
		m.t.Fatalf("ListByAccount() error = %v", err)
	}
	var out []*Transaction
	for _, txn := range txns {
		if txn.Type == typ && (typ != TransactionTypeTransferShares || txn.IsShareTransferSource()) {
			out = append(out, txn)
		}
	}
	return out
}

func (m *basisModel) buy(a *account.Account, d types.Date, q types.Quantity) (string, error) {
	p := m.price()
	_, err := m.env.svc.Buy(m.t.Context(), a.ID, m.sec, d, q, nil, p, types.ZeroMoney, "")
	return fmt.Sprintf("buy %s @ %s on %s in %s", q, p, d, a.Name), err
}

func (m *basisModel) step() {
	m.t.Helper()
	var what string
	var err error
	switch k := m.rng.IntN(10); {
	case k < 1:
		what, err = m.buy(m.acct(), m.day(), m.shares())
	case k < 2:
		a, d, q, p := m.acct(), m.day(), m.shares(), m.price()
		var allocs []SellLotAllocation
		if a.TrackLots {
			if d, q, allocs = m.allocate(a); len(allocs) == 0 {
				return
			}
		}
		what = fmt.Sprintf("sell %s on %s in %s", q, d, a.Name)
		_, err = m.env.svc.Sell(m.t.Context(), a.ID, m.sec, d, q, nil, p, types.ZeroMoney, "", allocs)
	case k < 6:
		src, dst, d, q := m.acct(), m.acct(), m.day(), m.shares()
		if src == dst {
			return
		}
		var allocs []SellLotAllocation
		if src.TrackLots {
			if d, q, allocs = m.allocate(src); len(allocs) == 0 {
				return
			}
		}
		what = fmt.Sprintf("send %s on %s from %s to %s", q, d, src.Name, dst.Name)
		_, err = m.env.svc.TransferShares(m.t.Context(), src.ID, dst.ID, m.sec, d, q, "", allocs)
	case k < 9:
		// The edit can move the buy to another account.
		a, to := m.acct(), m.acct()
		buys := m.rows(a, TransactionTypeBuy)
		if len(buys) == 0 {
			return
		}
		old := buys[m.rng.IntN(len(buys))]
		d, p := m.day(), m.price()
		what = fmt.Sprintf("edit buy %s on %s in %s to %s @ %s in %s", old.Shares.Quantity, old.Date, a.Name, d, p, to.Name)
		_, err = m.env.editSvc.UpdateBuy(m.t.Context(), old.ID, to.ID, m.sec, d, old.Shares.Quantity, nil, p, types.ZeroMoney, "")
	default:
		a := m.acct()
		rows := append(m.rows(a, TransactionTypeBuy), m.rows(a, TransactionTypeTransferShares)...)
		if len(rows) == 0 {
			return
		}
		old := rows[m.rng.IntN(len(rows))]
		what = fmt.Sprintf("delete %s %s on %s in %s", old.Type, old.Shares.Quantity, old.Date, a.Name)
		err = m.env.svc.DeleteTransaction(m.t.Context(), old.ID)
	}
	if err != nil && !refusedAtRandom(err) {
		m.t.Fatalf("%s: error = %v", what, err)
	}
	m.check(what)
}

// refusedAtRandom reports whether err is a refusal that a random ledger can
// get: a row short of shares, a basis of $0, a circle that does not settle, or
// a change to a row whose lot a later row took shares from.
func refusedAtRandom(err error) bool {
	_, short := errors.AsType[*InsufficientSharesError](err)
	_, ledger := errors.AsType[*LedgerShortOfSharesError](err)
	_, zero := errors.AsType[*ZeroBasisShareTransferError](err)
	_, circle := errors.AsType[*SentBasisMoveError](err)
	return short || ledger || zero || circle || strings.Contains(err.Error(), "already been sold against")
}

func (m *basisModel) check(what string) {
	m.t.Helper()
	for _, a := range m.accts {
		if a.TrackLots {
			m.checkLots(what, a)
			continue
		}
		assertPositionMatchesReplay(m.t, m.env, a.ID, m.sec)
		legs, err := m.env.svc.replayedSentLegs(m.t.Context(), a.ID, m.sec)
		if err != nil {
			m.t.Fatalf("%s: replayedSentLegs(%s) error = %v", what, a.Name, err)
		}
		for _, l := range legs {
			want := l.basis()
			if got := l.txn.TotalAmount.Neg(); !got.Equal(want) {
				m.t.Fatalf("%s: %s sent %s on %s with basis %s, the replay gives %s",
					what, a.Name, l.txn.Shares.Quantity, l.txn.Date, got, want)
			}
			dst, err := m.env.svc.shareTransferCounterpart(m.t.Context(), l.txn)
			if err != nil {
				m.t.Fatalf("%s: shareTransferCounterpart() error = %v", what, err)
			}
			if !dst.TotalAmount.Equal(want) {
				m.t.Fatalf("%s: the receiving leg of the %s shares %s sent on %s has basis %s, want %s",
					what, l.txn.Shares.Quantity, a.Name, l.txn.Date, dst.TotalAmount, want)
			}
			m.checkOpened(what, l.txn, dst, []string{lotKey(l.cps, l.txn.Shares.Quantity)})
		}
	}
}

// checkLots checks the share transfers that an account that tracks lots sent,
// and the cost of each junction on its lots.
func (m *basisModel) checkLots(what string, a *account.Account) {
	m.t.Helper()
	lots, err := m.env.lotRepo.ListByAccountAndSecurity(m.t.Context(), a.ID, m.sec, true)
	if err != nil {
		m.t.Fatalf("%s: ListByAccountAndSecurity() error = %v", what, err)
	}
	for _, lot := range lots {
		junctions, err := m.env.transactionLotRepo.ListByLot(m.t.Context(), lot.ID)
		if err != nil {
			m.t.Fatalf("%s: ListByLot() error = %v", what, err)
		}
		for _, j := range junctions {
			if !j.CostPerShare.Valid || !j.CostPerShare.Money.Equal(lot.CostPerShare) {
				m.t.Fatalf("%s: a junction of a lot in %s has cost %v, the lot %s", what, a.Name, j.CostPerShare, lot.CostPerShare)
			}
		}
	}
	for _, src := range m.rows(a, TransactionTypeTransferShares) {
		junctions, err := m.env.transactionLotRepo.GetByTransaction(m.t.Context(), src.ID)
		if err != nil {
			m.t.Fatalf("%s: GetByTransaction() error = %v", what, err)
		}
		cost := types.ZeroMoney
		var sent []string
		for _, j := range junctions {
			cost = cost.Add(j.CostPerShare.Money.Mul(j.Shares.Decimal()))
			sent = append(sent, lotKey(j.CostPerShare.Money, j.Shares))
		}
		// A leg of two lots rounds their sum when it is written and each part
		// when a lot moves, so the two can differ in the 4th place.
		if diff := src.TotalAmount.Neg().Sub(cost).Decimal().Abs(); diff.GreaterThan(types.MustNewMoney("0.0002").Decimal()) {
			m.t.Fatalf("%s: %s sent %s on %s with basis %s, its lots cost %s", what, a.Name, src.Shares.Quantity, src.Date, src.TotalAmount.Neg(), cost)
		}
		dst, err := m.env.svc.shareTransferCounterpart(m.t.Context(), src)
		if err != nil {
			m.t.Fatalf("%s: shareTransferCounterpart() error = %v", what, err)
		}
		if !dst.TotalAmount.Equal(src.TotalAmount.Neg()) {
			m.t.Fatalf("%s: the legs of the %s shares %s sent on %s have bases %s and %s",
				what, src.Shares.Quantity, a.Name, src.Date, src.TotalAmount, dst.TotalAmount)
		}
		m.checkOpened(what, src, dst, sent)
	}
}

func lotKey(cost types.Money, shares types.Quantity) string {
	return fmt.Sprintf("%s @ %s", shares.Decimal().StringFixed(6), cost.Decimal().StringFixed(4))
}

// checkOpened checks that a transfer to an account that tracks lots opened one
// lot for each entry of sent, with its shares and cost.
func (m *basisModel) checkOpened(what string, src, dst *Transaction, sent []string) {
	m.t.Helper()
	lots, err := m.env.lotRepo.ListBySourceTransaction(m.t.Context(), dst.ID)
	if err != nil {
		m.t.Fatalf("%s: ListBySourceTransaction() error = %v", what, err)
	}
	if i := slices.IndexFunc(m.accts, func(a *account.Account) bool { return a.ID == dst.AccountID }); !m.accts[i].TrackLots {
		sent = nil
	}
	var opened []string
	for _, lot := range lots {
		opened = append(opened, lotKey(lot.CostPerShare, lot.OriginalShares))
	}
	slices.Sort(opened)
	slices.Sort(sent)
	if !slices.Equal(opened, sent) {
		m.t.Fatalf("%s: the transfer of %s shares on %s opened the lots %v, want %v", what, src.Shares.Quantity, src.Date, opened, sent)
	}
}
