package investment

import (
	"errors"
	"fmt"
	"math/rand/v2"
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
	txn, err := f.env.svc.Buy(acct.ID, f.sec, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "")
	if err != nil {
		t.Fatalf("Buy(%s @ %s on %s in %s) error = %v", shares, price, date, acct.Name, err)
	}
	return txn
}

func (f basisFixture) transfer(t *testing.T, src, dst *account.Account, date types.Date, shares string, lots ...SellLotAllocation) *ShareTransferResult {
	t.Helper()
	res, err := f.env.svc.TransferShares(src.ID, dst.ID, f.sec, date, types.MustNewQuantity(shares), "", lots)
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
		txn, err := f.env.invRepo.GetByID(leg.id)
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
	pos, err := f.env.positionRepo.GetByAccountAndSecurity(acct.ID, f.sec)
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
	lot, err := f.env.lotRepo.GetByID(lotID)
	if err != nil {
		t.Fatalf("GetByID(lot) error = %v", err)
	}
	if lot.CostPerShare.String() != cost {
		t.Errorf("lot cost = %s, want %s", lot.CostPerShare, cost)
	}
	junctions, err := f.env.transactionLotRepo.ListByLot(lotID)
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
	lots, err := env.lotRepo.ListBySourceTransaction(dst.ID)
	if err != nil || len(lots) != 1 {
		t.Fatalf("ListBySourceTransaction() = %d lots, %v; want 1", len(lots), err)
	}
	return lots[0]
}

func TestSentBasis_AdditionBeforeTheTransferMovesIt(t *testing.T) {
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
	f := newBasisFixture(t, "SBDE")
	a := createInvAccount(t, f.env.accountRepo, "Sender")
	b := createInvAccount(t, f.env.accountRepo, "Receiver")
	first := f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
	res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
	late := f.buy(t, a, basisDay(time.March, 1), "10", "100.00")
	f.wantLegs(t, res, "1200")

	if err := f.env.svc.DeleteTransaction(late.ID); err != nil {
		t.Fatalf("DeleteTransaction() error = %v", err)
	}
	f.wantLegs(t, res, "1125")
	f.wantPosition(t, b, "15", "75")

	price := types.MustNewMoney("85.00")
	if _, err := f.env.editSvc.UpdateBuy(first.ID, a.ID, f.sec, basisDay(time.January, 2), types.MustNewQuantity("40"), nil, &price, types.ZeroMoney, ""); err != nil {
		t.Fatalf("UpdateBuy() error = %v", err)
	}
	f.wantLegs(t, res, "1275")
	f.wantPosition(t, a, "25", "85")
	f.wantPosition(t, b, "15", "85")
}

func TestSentBasis_SellThatEmptiesThePositionMovesIt(t *testing.T) {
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
	if _, err := f.env.svc.Sell(a.ID, f.sec, basisDay(time.February, 1), types.MustNewQuantity("10"), nil, &price, types.ZeroMoney, "", nil); err != nil {
		t.Fatalf("Sell() error = %v", err)
	}
	f.wantLegs(t, res, "100")
	f.wantPosition(t, a, "5", "20")
	f.wantPosition(t, b, "5", "20")
}

func TestSentBasis_MovesOnThroughAChain(t *testing.T) {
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
	if _, err := f.env.svc.Sell(b.ID, f.sec, basisDay(time.July, 1), types.MustNewQuantity("5"), nil, &price, types.ZeroMoney, "",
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

func TestSentBasis_LegsTheChangeDidNotMakeAreKept(t *testing.T) {
	t.Run("a leg that did not carry the replay's average", func(t *testing.T) {
		f := newBasisFixture(t, "SBKA")
		a := createInvAccount(t, f.env.accountRepo, "Sender")
		b := createInvAccount(t, f.env.accountRepo, "Receiver")
		f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
		// A stale basis, as a transfer written before HIGH-46 or one made
		// while the account tracked lots can have.
		for id, amount := range map[types.ID]string{res.SourceTransaction.ID: "-1000", res.DestinationTransaction.ID: "1000"} {
			if err := f.env.invRepo.UpdateTotalAmount(id, types.MustNewMoney(amount)); err != nil {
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
		lot, err := f.env.lotRepo.GetBySourceTransaction(bought.ID)
		if err != nil {
			t.Fatalf("GetBySourceTransaction() error = %v", err)
		}
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15", SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("15")})

		f.buy(t, a, basisDay(time.March, 1), "10", "100.00")
		f.wantLegs(t, res, "1125")
	})
}

func TestSentBasis_Refused(t *testing.T) {
	t.Run("the receiving account is closed", func(t *testing.T) {
		f := newBasisFixture(t, "SBRA")
		a := createInvAccount(t, f.env.accountRepo, "Sender")
		b := createInvAccount(t, f.env.accountRepo, "Closed Receiver")
		f.buy(t, a, basisDay(time.January, 2), "40", "75.00")
		res := f.transfer(t, a, b, basisDay(time.June, 3), "15")
		b.Close(basisDay(time.December, 31))
		if err := f.env.accountRepo.Update(b); err != nil {
			t.Fatalf("Update(account) error = %v", err)
		}

		p := types.MustNewMoney("100.00")
		_, err := f.env.svc.Buy(a.ID, f.sec, basisDay(time.March, 1), types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, "")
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
		if _, err := newCASvc(f.env).Split(f.sec, basisDay(time.July, 1), SplitParams{Numerator: 2, Denominator: 1}); err != nil {
			t.Fatalf("Split() error = %v", err)
		}

		p := types.MustNewMoney("100.00")
		_, err := f.env.svc.Buy(a.ID, f.sec, basisDay(time.March, 1), types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, "")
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
	txns, err := f.env.invRepo.ListByAccount(acct.ID, TransactionFilter{SecurityID: &f.sec})
	if err != nil {
		t.Fatalf("ListByAccount() error = %v", err)
	}
	if len(txns) != n {
		t.Errorf("%s has %d rows, want %d", acct.Name, len(txns), n)
	}
}

// TestSentBasis_Property enters random buys, sells and share transfers among
// three accounts that do not track lots, in random date order, then edits and
// deletes random rows. Dates repeat, so rows share dates and shares go back
// and forth on one date. After every change, accepted or refused, each
// sending leg must carry the basis a replay of its account gives it, the
// receiving leg the same basis, and each stored position the one a replay
// gives. A failure names its seed; run it again with
// -run 'TestSentBasis_Property/seed=N$'.
func TestSentBasis_Property(t *testing.T) {
	env := createFullTestService(t)
	accts := []*account.Account{
		createInvAccount(t, env.accountRepo, "Property A"),
		createInvAccount(t, env.accountRepo, "Property B"),
		createInvAccount(t, env.accountRepo, "Property C"),
	}
	cases := uint64(16)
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
			for range 14 {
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
}

func (m *basisModel) day() types.Date {
	return types.NewDate(2024, time.January, 1).AddDays(m.rng.IntN(40))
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
	txns, err := m.env.invRepo.ListByAccount(acct.ID, TransactionFilter{SecurityID: &m.sec})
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

func (m *basisModel) step() {
	m.t.Helper()
	var what string
	var err error
	switch k := m.rng.IntN(10); {
	case k < 4:
		a, d, q, p := m.acct(), m.day(), m.shares(), m.price()
		what = fmt.Sprintf("buy %s @ %s on %s in %s", q, p, d, a.Name)
		_, err = m.env.svc.Buy(a.ID, m.sec, d, q, nil, p, types.ZeroMoney, "")
	case k < 5:
		a, d, q, p := m.acct(), m.day(), m.shares(), m.price()
		what = fmt.Sprintf("sell %s on %s in %s", q, d, a.Name)
		_, err = m.env.svc.Sell(a.ID, m.sec, d, q, nil, p, types.ZeroMoney, "", nil)
	case k < 8:
		src, dst, d, q := m.acct(), m.acct(), m.day(), m.shares()
		if src == dst {
			return
		}
		what = fmt.Sprintf("send %s on %s from %s to %s", q, d, src.Name, dst.Name)
		_, err = m.env.svc.TransferShares(src.ID, dst.ID, m.sec, d, q, "", nil)
	case k < 9:
		a := m.acct()
		buys := m.rows(a, TransactionTypeBuy)
		if len(buys) == 0 {
			return
		}
		old := buys[m.rng.IntN(len(buys))]
		d, p := m.day(), m.price()
		what = fmt.Sprintf("edit buy %s on %s in %s to %s @ %s", old.Shares.Quantity, old.Date, a.Name, d, p)
		_, err = m.env.editSvc.UpdateBuy(old.ID, a.ID, m.sec, d, old.Shares.Quantity, nil, p, types.ZeroMoney, "")
	default:
		a := m.acct()
		rows := append(m.rows(a, TransactionTypeBuy), m.rows(a, TransactionTypeTransferShares)...)
		if len(rows) == 0 {
			return
		}
		old := rows[m.rng.IntN(len(rows))]
		what = fmt.Sprintf("delete %s %s on %s in %s", old.Type, old.Shares.Quantity, old.Date, a.Name)
		err = m.env.svc.DeleteTransaction(old.ID)
	}
	if err != nil && !refusedForShares(err) {
		m.t.Fatalf("%s: error = %v", what, err)
	}
	m.check(what)
}

// refusedForShares reports whether err is a refusal that a random ledger can
// get: a row short of shares, or a basis of $0.
func refusedForShares(err error) bool {
	_, short := errors.AsType[*InsufficientSharesError](err)
	_, ledger := errors.AsType[*LedgerShortOfSharesError](err)
	_, zero := errors.AsType[*ZeroBasisShareTransferError](err)
	return short || ledger || zero
}

func (m *basisModel) check(what string) {
	m.t.Helper()
	for _, a := range m.accts {
		assertPositionMatchesReplay(m.t, m.env, a.ID, m.sec)
		legs, err := m.env.svc.replayedSentLegs(a.ID, m.sec)
		if err != nil {
			m.t.Fatalf("%s: replayedSentLegs(%s) error = %v", what, a.Name, err)
		}
		for _, l := range legs {
			want := l.basis()
			if got := l.txn.TotalAmount.Neg(); !got.Equal(want) {
				m.t.Fatalf("%s: %s sent %s on %s with basis %s, the replay gives %s",
					what, a.Name, l.txn.Shares.Quantity, l.txn.Date, got, want)
			}
			dst, err := m.env.svc.shareTransferCounterpart(l.txn)
			if err != nil {
				m.t.Fatalf("%s: shareTransferCounterpart() error = %v", what, err)
			}
			if !dst.TotalAmount.Equal(want) {
				m.t.Fatalf("%s: the receiving leg of the %s shares %s sent on %s has basis %s, want %s",
					what, l.txn.Shares.Quantity, a.Name, l.txn.Date, dst.TotalAmount, want)
			}
		}
	}
}
