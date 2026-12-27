package investment

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// ARCH-04: an edit of a buy whose lot a later row took shares from was
// refused in an account that tracks lots. The edit now replays the later rows
// on the edited lot (edit_replay.go).

// wantOpenedLot checks the lot that the row opened.
func (f basisFixture) wantOpenedLot(t *testing.T, row types.ID, date types.Date, shares, original, cost string, closed bool) *Lot {
	t.Helper()
	lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), row)
	if err != nil {
		t.Fatalf("GetBySourceTransaction() error = %v", err)
	}
	got := fmt.Sprintf("%s: %s of %s @ %s closed=%t", lot.PurchaseDate, lot.Shares, lot.OriginalShares, lot.CostPerShare, lot.Closed)
	if want := fmt.Sprintf("%s: %s of %s @ %s closed=%t", date, shares, original, cost, closed); got != want {
		t.Errorf("lot = %s, want %s", got, want)
	}
	return lot
}

func (f basisFixture) sell(t *testing.T, acct *account.Account, date types.Date, shares string, lots ...SellLotAllocation) *Transaction {
	t.Helper()
	p := types.MustNewMoney("30.00")
	txn, err := f.env.svc.Sell(t.Context(), acct.ID, f.sec, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "", lots)
	if err != nil {
		t.Fatalf("Sell(%s on %s) error = %v", shares, date, err)
	}
	return txn
}

func (f basisFixture) editBuy(old types.ID, acct *account.Account, date types.Date, shares, price string) (*Transaction, error) {
	p := types.MustNewMoney(price)
	return f.env.editSvc.UpdateBuy(context.Background(), old, acct.ID, f.sec, date, types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "edited")
}

func (f basisFixture) split(t *testing.T, date types.Date) {
	t.Helper()
	if _, err := newCASvc(f.env).Split(t.Context(), f.sec, date, SplitParams{Numerator: 2, Denominator: 1}); err != nil {
		t.Fatalf("Split() error = %v", err)
	}
}

func wantSoldAgainst(t *testing.T, err error) {
	t.Helper()
	if _, ok := errors.AsType[*LotSoldAgainstError](err); !ok {
		t.Fatalf("error = %v (%T), want a LotSoldAgainstError", err, err)
	}
}

func TestEditBuy_LotSoldAgainst(t *testing.T) {
	t.Parallel()
	jan, feb, mar, jun := basisDay(time.January, 2), basisDay(time.February, 1), basisDay(time.March, 1), basisDay(time.June, 3)
	setup := func(t *testing.T) (basisFixture, *account.Account, *Transaction, *Lot) {
		t.Helper()
		f := newBasisFixture(t, "EDRP")
		a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
		buy := f.buy(t, a, feb, "10", "20.00")
		lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID)
		if err != nil {
			t.Fatalf("GetBySourceTransaction() error = %v", err)
		}
		return f, a, buy, lot
	}

	t.Run("shares, price and date", func(t *testing.T) {
		t.Parallel()
		f, a, buy, lot := setup(t)
		f.sell(t, a, mar, "4")
		edited, err := f.editBuy(buy.ID, a, jan, "12", "21.50")
		if err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		if got := f.wantOpenedLot(t, edited.ID, jan, "8", "12", "21.5", false); got.ID != lot.ID {
			t.Errorf("the edit gave the lot the ID %s, want %s", got.ID, lot.ID)
		}
		f.wantLotCost(t, lot.ID, "21.5")
		gain, _, err := f.env.valSvc.realizedGain(a.ID, f.sec, true)
		if err != nil || gain.String() != "34" {
			t.Errorf("realized gain = %s, %v, want 34", gain, err)
		}
	})

	t.Run("into a reinvested dividend", func(t *testing.T) {
		t.Parallel()
		f, a, buy, lot := setup(t)
		f.sell(t, a, mar, "4")
		p := types.MustNewMoney("20.00")
		edited, err := f.env.editSvc.UpdateReinvestDividend(t.Context(), buy.ID, a.ID, f.sec, feb, types.MustNewQuantity("10"), nil, &p, "")
		if err != nil {
			t.Fatalf("UpdateReinvestDividend() error = %v", err)
		}
		f.wantOpenedLot(t, edited.ID, feb, "6", "10", "20", false)
		f.wantLotCost(t, lot.ID, "20")
	})

	t.Run("a closed lot opens again", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		f.sell(t, a, mar, "10")
		edited, err := f.editBuy(buy.ID, a, feb, "11", "20.00")
		if err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantOpenedLot(t, edited.ID, feb, "1", "11", "20", false)
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		other := createLotTrackingAccount(t, f.env.accountRepo, "Other")
		f.sell(t, a, mar, "4")
		_, err := f.editBuy(buy.ID, a, feb, "3", "20.00")
		wantSoldAgainst(t, err)
		_, err = f.editBuy(buy.ID, a, jun, "10", "20.00")
		wantSoldAgainst(t, err)
		_, err = f.editBuy(buy.ID, other, feb, "10", "20.00")
		wantSoldAgainst(t, err)
		p := types.MustNewMoney("20.00")
		_, err = f.env.editSvc.UpdateBuy(t.Context(), buy.ID, a.ID, createSec(t, f.env.secRepo, "EDRO").ID, feb, types.MustNewQuantity("10"), nil, &p, types.ZeroMoney, "")
		wantSoldAgainst(t, err)
		_, err = f.env.editSvc.UpdateDividend(t.Context(), buy.ID, a.ID, f.sec, feb, types.MustNewMoney("5"), "")
		wantSoldAgainst(t, err)
		f.wantOpenedLot(t, buy.ID, feb, "6", "10", "20", false)
		f.wantRows(t, a, 2)
	})

	t.Run("a share transfer carries the cost and the date on", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		c := createLotTrackingAccount(t, f.env.accountRepo, "Third")
		toB := f.transfer(t, a, b, mar, "5")
		toC := f.transfer(t, b, c, jun, "2")
		if _, err := f.editBuy(buy.ID, a, jan, "10", "24.00"); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantLegs(t, toB, "120")
		f.wantLegs(t, toC, "48")
		f.wantOpenedLot(t, toB.DestinationTransaction.ID, jan, "3", "5", "24", false)
		f.wantOpenedLot(t, toC.DestinationTransaction.ID, jan, "2", "2", "24", false)
	})

	t.Run("a share transfer whose lots were sold against", func(t *testing.T) {
		t.Parallel()
		f, a, buy, lot := setup(t)
		second := f.buy(t, a, mar, "10", "25.00")
		lot2, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), second.ID)
		if err != nil {
			t.Fatalf("GetBySourceTransaction() error = %v", err)
		}
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		send := func(first, second string) []SellLotAllocation {
			return []SellLotAllocation{
				{LotID: lot.ID, Shares: types.MustNewQuantity(first)},
				{LotID: lot2.ID, Shares: types.MustNewQuantity(second)},
			}
		}
		res := f.transfer(t, a, b, mar, "9", send("5", "4")...)
		f.sell(t, b, jun, "3") // from the first lot
		edit := func(date types.Date, shares string, lots ...SellLotAllocation) error {
			r, err := f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, b.ID, date, f.sec, types.MustNewQuantity(shares), "", lots)
			if err == nil {
				res = r
			}
			return err
		}
		wantLots := func(want ...string) {
			t.Helper()
			lots, err := f.env.lotRepo.ListBySourceTransaction(t.Context(), res.DestinationTransaction.ID)
			if err != nil {
				t.Fatalf("ListBySourceTransaction() error = %v", err)
			}
			var got []string
			for _, l := range lots {
				got = append(got, fmt.Sprintf("%s of %s @ %s", l.Shares, l.OriginalShares, l.CostPerShare))
			}
			if !slices.Equal(got, want) {
				t.Errorf("lots of the receiving account = %v, want %v", got, want)
			}
		}
		if err := edit(mar, "13", send("7", "6")...); err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}
		wantLots("4 of 7 @ 20", "6 of 6 @ 25")
		wantSoldAgainst(t, edit(mar, "8", send("2", "6")...))
		wantSoldAgainst(t, edit(basisDay(time.June, 4), "13", send("7", "6")...))
		wantSoldAgainst(t, edit(mar, "6", SellLotAllocation{LotID: lot2.ID, Shares: types.MustNewQuantity("6")}))
		wantLots("4 of 7 @ 20", "6 of 6 @ 25")
		if err := edit(mar, "7", SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("7")}); err != nil {
			t.Fatalf("UpdateTransferShares(without the second lot) error = %v", err)
		}
		wantLots("4 of 7 @ 20")
		if _, err := f.editBuy(buy.ID, a, jan, "10", "22.00"); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		wantLots("4 of 7 @ 22")
	})

	t.Run("to the day of the sale", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		f.sell(t, a, mar, "4")
		edited, err := f.editBuy(buy.ID, a, mar, "10", "20.00")
		if err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantOpenedLot(t, edited.ID, mar, "6", "10", "20", false)
	})

	t.Run("a new date alone goes on with a share transfer", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		res := f.transfer(t, a, b, mar, "5")
		if _, err := f.editBuy(buy.ID, a, jan, "10", "20.00"); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantOpenedLot(t, res.DestinationTransaction.ID, jan, "5", "5", "20", false)
	})

	// The split did not change the lot, which was opened after it. It would
	// change the lot of the new date.
	t.Run("a new date before a split", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		f.split(t, basisDay(time.January, 15))
		f.sell(t, a, mar, "4")
		_, err := f.editBuy(buy.ID, a, jan, "10", "20.00")
		wantSoldAgainst(t, err)
		f.wantOpenedLot(t, buy.ID, feb, "6", "10", "20", false)
	})

	// The heal repairs such a lot, but not when the security has a corporate
	// action.
	t.Run("a lot that does not agree with its sales", func(t *testing.T) {
		t.Parallel()
		f, a, buy, lot := setup(t)
		f.split(t, jan)
		f.sell(t, a, mar, "4")
		if err := f.env.lotRepo.UpdateSharesAndClosed(t.Context(), lot.ID, types.MustNewQuantity("5"), false); err != nil {
			t.Fatal(err)
		}
		_, err := f.editBuy(buy.ID, a, feb, "10", "20.00")
		wantSoldAgainst(t, err)
		f.wantOpenedLot(t, buy.ID, feb, "5", "10", "20", false)
	})

	// A lot of a share transfer is known by its purchase date and cost. Each
	// case sends the shares of two lots of the sending account, sells some of
	// one, and edits the transfer.
	t.Run("a share transfer whose lots are not known apart", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			date       types.Date // of the second buy
			price      string
			sent, edit []int // the lots of the transfer, before and after
		}{
			{"the edit adds a lot like the one sold from", feb, "20.00", []int{0}, []int{0, 1}},
			{"the edit drops one of two like lots", feb, "20.00", []int{0, 1}, []int{0}},
			{"another date", mar, "20.00", []int{0}, []int{1, 2}},
			{"another cost", feb, "25.00", []int{0}, []int{1, 2}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				f, a, _, first := setup(t)
				b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
				lots := []*Lot{first}
				for _, row := range []*Transaction{f.buy(t, a, tc.date, "10", tc.price), f.buy(t, a, mar, "10", "40.00")} {
					lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), row.ID)
					if err != nil {
						t.Fatal(err)
					}
					lots = append(lots, lot)
				}
				send := func(from []int) (allocs []SellLotAllocation) {
					for _, i := range from {
						allocs = append(allocs, SellLotAllocation{LotID: lots[i].ID, Shares: types.MustNewQuantity("5")})
					}
					return allocs
				}
				total := func(from []int) string { return fmt.Sprint(5 * len(from)) }
				res := f.transfer(t, a, b, mar, total(tc.sent), send(tc.sent)...)
				f.sell(t, b, jun, "3")
				_, err := f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, b.ID, mar, f.sec, types.MustNewQuantity(total(tc.edit)), "", send(tc.edit))
				wantSoldAgainst(t, err)
				f.wantRows(t, b, 2)
			})
		}
	})

	t.Run("a share transfer of another security", func(t *testing.T) {
		t.Parallel()
		f, a, _, _ := setup(t)
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		other := basisFixture{f.env, createSec(t, f.env.secRepo, "EDRO").ID}
		other.buy(t, a, feb, "10", "20.00")
		res := f.transfer(t, a, b, mar, "5")
		f.sell(t, b, jun, "3")
		_, err := f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, b.ID, mar, other.sec, types.MustNewQuantity("5"), "", nil)
		wantSoldAgainst(t, err)
		f.wantOpenedLot(t, res.DestinationTransaction.ID, feb, "2", "5", "20", false)
	})

	t.Run("a share transfer to another account", func(t *testing.T) {
		t.Parallel()
		f, a, _, _ := setup(t)
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		c := createLotTrackingAccount(t, f.env.accountRepo, "Third")
		res := f.transfer(t, a, b, mar, "5")
		f.sell(t, b, jun, "3")
		_, err := f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, c.ID, mar, f.sec, types.MustNewQuantity("5"), "", nil)
		wantSoldAgainst(t, err)
		f.wantOpenedLot(t, res.DestinationTransaction.ID, feb, "2", "5", "20", false)
	})

	t.Run("the receiving account is closed", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		res := f.transfer(t, a, b, mar, "5")
		closeInvAccount(t, f.env.accountRepo, b)
		_, err := f.editBuy(buy.ID, a, feb, "10", "24.00")
		wantSentBasisRefused(t, err)
		f.wantLegs(t, res, "100")
		// A change that does not reach the closed account is not refused.
		if _, err := f.editBuy(buy.ID, a, feb, "11", "20.00"); err != nil {
			t.Fatalf("UpdateBuy(shares) error = %v", err)
		}
	})

	t.Run("after a split", func(t *testing.T) {
		t.Parallel()
		f, a, buy, _ := setup(t)
		f.sell(t, a, mar, "4")
		f.split(t, jun)
		edited, err := f.editBuy(buy.ID, a, feb, "12", "20.00")
		if err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantOpenedLot(t, edited.ID, feb, "16", "24", "10", false)
		// The junction keeps its cost in the units of the sale, which a move
		// by one amount cannot follow.
		_, err = f.editBuy(edited.ID, a, feb, "12", "22.00")
		wantSoldAgainst(t, err)
	})

	// A lot that an edit closes, or that is closed and stays so, has every
	// split. A later reversal must not give it one again (catchUpClosedLot).
	t.Run("a split is given once to a lot that the edit closes", func(t *testing.T) {
		t.Parallel()
		for _, bought := range []string{"12", "10"} {
			f, a, buy, _ := setup(t)
			buy, err := f.editBuy(buy.ID, a, feb, bought, "20.00")
			if err != nil {
				t.Fatalf("UpdateBuy() error = %v", err)
			}
			sale := f.sell(t, a, mar, "10")
			f.split(t, jun)
			edited, err := f.editBuy(buy.ID, a, feb, "10", "20.00")
			if err != nil {
				t.Fatalf("UpdateBuy(after the split) error = %v", err)
			}
			f.wantOpenedLot(t, edited.ID, feb, "0", "20", "10", true)
			if err := f.env.svc.DeleteTransaction(t.Context(), sale.ID); err != nil {
				t.Fatalf("DeleteTransaction(sale) error = %v", err)
			}
			f.wantOpenedLot(t, edited.ID, feb, "20", "20", "10", false)
		}
	})
}

// histRow is a row of a random ledger. A buy or a reinvest is in acct, and a
// transfer goes from acct to to. lots names the rows that opened the lots
// that it takes shares from, by their index in the history.
type histRow struct {
	typ      TransactionType
	acct, to int
	day      int
	shares   int
	price    string
	lots     []histLot
	seq      int // the order among the rows of its kind on its day
}

type histLot struct{ row, shares int }

func (r histRow) String() string {
	return fmt.Sprintf("%s %d @ %s on day %d, account %d to %d, lots %v", r.typ, r.shares, r.price, r.day, r.acct, r.to, r.lots)
}

// rank orders the rows of one day so that shares come before they go.
func (r histRow) rank() int {
	switch {
	case r.typ == TransactionTypeTransferShares && r.acct == 0:
		return 1
	case r.typ == TransactionTypeTransferShares:
		return 2
	case r.typ == TransactionTypeBuy || r.typ == TransactionTypeReinvestDividend:
		return 0
	}
	return 3
}

// histLedger is a history in its own accounts: 0 and 3 keep an average cost,
// 1 and 2 track lots. Shares go from 0 to 1, and from 1 to 2 and 3.
type histLedger struct {
	basisFixture
	accts [4]*account.Account
	rows  map[int]types.ID // by index in the history: the row, or the sending leg
	in    map[int]types.ID // the row that opened a lot: the row, or the receiving leg
}

func newHistLedger(t *testing.T, env *testServiceEnv, name string) *histLedger {
	t.Helper()
	l := &histLedger{
		env: env, sec: createSec(t, env.secRepo, name).ID,
		rows: map[int]types.ID{},
		in:   map[int]types.ID{},
	}
	for i := range l.accts {
		create := createInvAccount
		if i == 1 || i == 2 {
			create = createLotTrackingAccount
		}
		l.accts[i] = create(t, env.accountRepo, fmt.Sprintf("%s-%d", name, i))
	}
	return l
}

// put writes row i, or edits it when it is there.
func (l *histLedger) put(i int, r histRow) error {
	var allocs []SellLotAllocation
	for _, hl := range r.lots {
		lot, err := l.env.lotRepo.GetBySourceTransaction(context.Background(), l.in[hl.row])
		if err != nil {
			return err
		}
		allocs = append(allocs, SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity(fmt.Sprint(hl.shares))})
	}
	old, edit := l.rows[i]
	acct, date := l.accts[r.acct].ID, types.NewDate(2024, time.January, 1).AddDays(r.day)
	if r.typ == TransactionTypeTransferShares {
		q, to := types.MustNewQuantity(fmt.Sprint(r.shares)), l.accts[r.to].ID
		var res *ShareTransferResult
		var err error
		if edit {
			res, err = l.env.editSvc.UpdateTransferShares(context.Background(), old, acct, to, date, l.sec, q, "", allocs)
		} else {
			res, err = l.env.svc.TransferShares(context.Background(), acct, to, l.sec, date, q, "", allocs)
		}
		if err != nil {
			return err
		}
		l.rows[i], l.in[i] = res.SourceTransaction.ID, res.DestinationTransaction.ID
		return nil
	}
	v := rowValues{typ: r.typ, date: date, shares: fmt.Sprint(r.shares), price: r.price, lots: allocs}
	var txn *Transaction
	var err error
	if edit {
		txn, err = editRow(l.env, old, acct, l.sec, v)
	} else {
		txn, err = addRow(l.env, acct, l.sec, v)
	}
	if err != nil {
		return err
	}
	l.rows[i], l.in[i] = txn.ID, txn.ID
	return nil
}

// state describes what the accounts hold, the basis of each row, and the
// gains. A closed lot has no split that ran while it was closed until a
// reversal opens it, so its original shares and its cost are left out.
func (l *histLedger) state(t *testing.T) string {
	t.Helper()
	var out []string
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatalf("state: %v", err)
		}
	}
	for i, a := range l.accts {
		cash, err := l.env.svc.GetCashBalance(t.Context(), a.ID)
		must(err)
		gain, _, err := l.env.valSvc.realizedGain(a.ID, l.sec, a.TrackLots)
		must(err)
		pos, err := l.env.positionRepo.GetByAccountAndSecurity(t.Context(), a.ID, l.sec)
		must(err)
		out = append(out, fmt.Sprintf("%d: cash %s, gain %s, position %s @ %s", i, cash, gain, pos.Shares, pos.AverageCostPerShare))
		lots, err := l.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, l.sec, true)
		must(err)
		for _, lot := range lots {
			s := fmt.Sprintf("%d: lot of %s closed", i, lot.PurchaseDate)
			if !lot.Closed {
				s = fmt.Sprintf("%d: lot of %s %s of %s @ %s", i, lot.PurchaseDate, lot.Shares, lot.OriginalShares, lot.CostPerShare)
			}
			junctions, err := l.env.transactionLotRepo.ListByLot(t.Context(), lot.ID)
			must(err)
			taken := types.ZeroQuantity
			var took []string
			for _, j := range junctions {
				taken = taken.Add(j.LotShares)
				took = append(took, fmt.Sprintf("%s @ %s", j.Shares, j.CostPerShare.Money))
			}
			if !lot.OriginalShares.Sub(taken).Equal(lot.Shares) {
				t.Errorf("lot %s holds %s of %s, but its junctions took %s", lot.ID, lot.Shares, lot.OriginalShares, taken)
			}
			slices.Sort(took)
			out = append(out, s+", took "+strings.Join(took, ", "))
		}
		rows, err := l.env.invRepo.ListByAccount(t.Context(), a.ID, TransactionFilter{SecurityID: &l.sec})
		must(err)
		for _, r := range rows {
			out = append(out, fmt.Sprintf("%d: %s %s %s total %s", i, r.Type, r.Date, r.Shares.Quantity, r.TotalAmount))
		}
	}
	slices.Sort(out)
	return strings.Join(out, "\n")
}

// histSplitDay is after every row of a history.
const histSplitDay = 60

// freshLedger enters the history in the order of its days.
func freshLedger(t *testing.T, env *testServiceEnv, name string, hist []histRow, split bool) (*histLedger, error) {
	t.Helper()
	l := newHistLedger(t, env, name)
	order := make([]int, len(hist))
	for i := range order {
		order[i] = i
	}
	slices.SortFunc(order, func(i, j int) int {
		a, b := hist[i], hist[j]
		return cmp.Or(cmp.Compare(a.day, b.day), cmp.Compare(a.rank(), b.rank()), cmp.Compare(a.seq, b.seq))
	})
	for _, i := range order {
		if err := l.put(i, hist[i]); err != nil {
			return nil, fmt.Errorf("row %d (%s): %w", i, hist[i], err)
		}
	}
	if split {
		l.split(t, types.NewDate(2024, time.January, 1).AddDays(histSplitDay))
	}
	return l, nil
}

type histModel struct {
	rng  *rand.Rand
	hist []histRow
	seq  int
}

// next gives a place after every row so far, as a new row and an edit that
// moves its row to another day get.
func (m *histModel) next() int {
	m.seq++
	return 100 + m.seq
}

// price gives a random price, 1 time in 6 $0: shares received at no cost, or
// sold for nothing.
func (m *histModel) price() string {
	if m.rng.IntN(6) == 0 {
		return "0"
	}
	return fmt.Sprintf("%d.%02d", 5+m.rng.IntN(90), m.rng.IntN(100))
}

// row gives a random new row. It takes shares from one or two lots of the
// account when that tracks lots.
func (m *histModel) row() (histRow, bool) {
	r := histRow{day: m.rng.IntN(50), shares: 1 + m.rng.IntN(12), price: m.price(), acct: m.rng.IntN(4), seq: m.next()}
	switch m.rng.IntN(7) {
	case 0, 1:
		r.typ, r.shares = TransactionTypeBuy, r.shares+15
		return r, true
	case 2:
		r.typ = TransactionTypeReinvestDividend
		return r, true
	case 3, 4:
		r.typ, r.acct, r.to = TransactionTypeTransferShares, 1, 2+m.rng.IntN(2)
		if m.rng.IntN(3) == 0 {
			r.acct, r.to = 0, 1
		}
	case 5:
		r.typ = TransactionTypeSell
	default:
		r.typ = TransactionTypeFeeLiquidation
	}
	if r.acct == 0 || r.acct == 3 {
		return r, true
	}
	var opened []int
	for i, h := range m.hist {
		in := h.acct
		if h.typ == TransactionTypeTransferShares {
			in = h.to
		}
		if in == r.acct && h.rank() < 3 {
			opened = append(opened, i)
		}
	}
	if len(opened) == 0 {
		return r, false
	}
	m.rng.Shuffle(len(opened), func(i, j int) { opened[i], opened[j] = opened[j], opened[i] })
	n := 1
	if r.typ != TransactionTypeTransferShares {
		n = min(len(opened), 1+m.rng.IntN(2))
	}
	r.shares = 0
	for _, i := range opened[:n] {
		take := 1 + m.rng.IntN(12)
		r.lots = append(r.lots, histLot{row: i, shares: take})
		r.shares += take
		r.day = max(r.day, m.hist[i].day)
	}
	return r, true
}

// soldAgainst reports whether a later row took shares from the lot that row i
// opened.
func (m *histModel) soldAgainst(i int) bool {
	return slices.ContainsFunc(m.hist, func(h histRow) bool {
		return slices.ContainsFunc(h.lots, func(hl histLot) bool { return hl.row == i })
	})
}

// sentOn reports whether a share transfer took shares from the lot that row i
// opened.
func (m *histModel) sentOn(i int) bool {
	return slices.ContainsFunc(m.hist, func(h histRow) bool {
		return h.typ == TransactionTypeTransferShares && slices.ContainsFunc(h.lots, func(hl histLot) bool { return hl.row == i })
	})
}

// pick gives a row to edit, 4 times in 5 one that was sold against.
func (m *histModel) pick() int {
	var sold []int
	for i := range m.hist {
		if m.soldAgainst(i) {
			sold = append(sold, i)
		}
	}
	if len(sold) > 0 && m.rng.IntN(5) > 0 {
		return sold[m.rng.IntN(len(sold))]
	}
	return m.rng.IntN(len(m.hist))
}

// change gives row i with a new day, new shares or a new price. Most changes
// of a row that was sold against leave the later rows their shares: an
// earlier day, and more shares.
func (m *histModel) change(i int) histRow {
	r := m.hist[i]
	r.lots = slices.Clone(r.lots)
	days, shares := m.rng.IntN(21)-10, m.rng.IntN(9)-4
	if m.soldAgainst(i) && m.rng.IntN(6) > 0 {
		days, shares = -m.rng.IntN(5), m.rng.IntN(5)
	}
	if day := max(0, min(50, r.day+days)); day != r.day && m.rng.IntN(2) == 0 {
		r.day, r.seq = day, m.next()
	}
	if m.rng.IntN(2) == 0 {
		if len(r.lots) > 0 {
			shares = max(shares, 1-r.lots[0].shares)
			r.lots[0].shares += shares
		}
		r.shares = max(1, r.shares+shares)
	}
	if m.rng.IntN(4) > 0 {
		r.price = m.price()
		// A share transfer cannot send shares on at $0, so give that price
		// more often to a lot that only sales took shares from.
		if m.soldAgainst(i) && !m.sentOn(i) && m.rng.IntN(2) == 0 {
			r.price = "0"
		}
	}
	return r
}

// TestEditReplay_Property makes a random history in two accounts that track
// lots and two that do not, with lots that the user chose, and edits random
// rows of it, most of them rows whose lot a later row took shares from. After
// the edits the accounts must hold what a fresh ledger with the edited history
// gives: the lots, the positions, the cash, the basis of each row and the
// realized gains. A refused edit is not in that history, so it must have
// changed nothing, and a fresh ledger must refuse it too. Every third history
// has a split after its rows; an edit can then be refused for other reasons,
// because a new row before a split cannot take shares from lots. A failure
// names its seed; run it again with -run 'TestEditReplay_Property/seed=N$'.
func TestEditReplay_Property(t *testing.T) {
	t.Parallel()
	cases, want, wantZero := 15, int64(50), int64(6)
	if testing.Short() {
		cases, want, wantZero = 5, 18, 3
	}
	// Each history has its own file, and the count is read after the last one.
	var soldAgainst, zeroCost, ran atomic.Int64
	t.Cleanup(func() {
		t.Logf("%d accepted edits of a row whose lot was sold against, %d of them from or to $0", soldAgainst.Load(), zeroCost.Load())
		if ran.Load() == int64(cases) && soldAgainst.Load() < want {
			t.Errorf("%d accepted edits of a row whose lot was sold against, want %d or more", soldAgainst.Load(), want)
		}
		if ran.Load() == int64(cases) && zeroCost.Load() < wantZero {
			t.Errorf("%d of these edits are from or to $0, want %d or more", zeroCost.Load(), wantZero)
		}
	})
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			ran.Add(1)
			env := createFullTestService(t)
			m := &histModel{rng: rand.New(rand.NewPCG(uint64(seed), 0x6172636834))}
			split := seed%3 == 2
			l := newHistLedger(t, env, fmt.Sprintf("ER%d", seed))
			for a := range 4 {
				m.hist = append(m.hist, histRow{typ: TransactionTypeBuy, acct: a, day: a, shares: 40, price: m.price(), seq: a})
				if err := l.put(a, m.hist[a]); err != nil {
					t.Fatalf("%s: error = %v", m.hist[a], err)
				}
			}
			for range 8 {
				// A row that the ledger refuses is not in the history.
				if r, ok := m.row(); ok && l.put(len(m.hist), r) == nil {
					m.hist = append(m.hist, r)
				}
			}
			if split {
				l.split(t, types.NewDate(2024, time.January, 1).AddDays(histSplitDay))
			}
			var done []string
			for n := range 8 {
				i := m.pick()
				old, r, sold := m.hist[i], m.change(i), m.soldAgainst(i)
				edited := slices.Clone(m.hist)
				edited[i] = r
				err := l.put(i, r)
				done = append(done, fmt.Sprintf("%s to %s: %v", old, r, err))
				if err == nil {
					m.hist = edited
					if sold {
						soldAgainst.Add(1)
						if old.typ != TransactionTypeTransferShares && (old.price == "0" || r.price == "0") {
							zeroCost.Add(1)
						}
					}
					continue
				}
				if split {
					continue
				}
				if _, freshErr := freshLedger(t, env, fmt.Sprintf("ER%d-%d", seed, n), edited, split); freshErr == nil {
					t.Fatalf("edit of %s to %s: error = %v, but a fresh ledger takes it", old, r, err)
				}
			}
			fresh, err := freshLedger(t, env, fmt.Sprintf("ER%d-fresh", seed), m.hist, split)
			if err != nil {
				t.Fatalf("a fresh ledger refuses the edited history: %v\nedits:\n%s", err, strings.Join(done, "\n"))
			}
			if got, want := l.state(t), fresh.state(t); got != want {
				t.Fatalf("after the edits\n%s\nthe accounts hold\n%s\nwant\n%s", strings.Join(done, "\n"), got, want)
			}
		})
	}
}

// A refused lot allocation writes nothing, also in the transaction of a caller
// that goes on after the refusal and commits.
func TestValidateAndConsumeLots_RefusedAllocationWritesNothing(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDRV")
	a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
	b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
	jan, jun := basisDay(time.January, 2), basisDay(time.June, 3)
	first, second := f.buy(t, a, jan, "10", "20.00"), f.buy(t, a, jan, "2", "20.00")
	var allocs []SellLotAllocation
	for _, row := range []*Transaction{first, second} {
		lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), row.ID)
		if err != nil {
			t.Fatal(err)
		}
		// The first lot has the shares, and the second one does not.
		allocs = append(allocs, SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("4")})
	}
	if err := f.env.db.WithTx(t.Context(), func(tx db.Queryer) error {
		svc, shares, p := f.env.svc.InTx(tx), types.MustNewQuantity("8"), types.MustNewMoney("30.00")
		for name, write := range map[string]func() error{
			"Sell": func() error {
				_, err := svc.Sell(t.Context(), a.ID, f.sec, jun, shares, nil, &p, types.ZeroMoney, "", allocs)
				return err
			},
			"FeeLiquidation": func() error {
				_, err := svc.FeeLiquidation(t.Context(), a.ID, f.sec, jun, shares, nil, &p, types.ZeroMoney, "", allocs)
				return err
			},
			"TransferShares": func() error {
				_, err := svc.TransferShares(t.Context(), a.ID, b.ID, f.sec, jun, shares, "", allocs)
				return err
			},
		} {
			if _, ok := errors.AsType[*LotInsufficientSharesError](write()); !ok {
				t.Errorf("%s() did not refuse a lot with too few shares", name)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("WithTx() error = %v", err)
	}
	f.wantRows(t, a, 2)
	f.wantRows(t, b, 0)
	f.wantOpenedLot(t, first.ID, jan, "10", "10", "20", false)
	f.wantOpenedLot(t, second.ID, jan, "2", "2", "20", false)
}

// A named lot must hold the security of the row, and be open.
func TestValidateAndConsumeLots_RefusesAnotherSecurityAndAClosedLot(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDRS")
	other := basisFixture{f.env, createSec(t, f.env.secRepo, "EDRO").ID}
	a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
	jan, jun := basisDay(time.January, 2), basisDay(time.June, 3)
	otherRow, soldRow := other.buy(t, a, jan, "10", "20.00"), f.buy(t, a, jan, "4", "20.00")
	f.sell(t, a, jun, "4")
	f.buy(t, a, jan, "10", "20.00")
	for _, tc := range []struct {
		row  *Transaction
		want string
	}{
		{otherRow, "is for a different security"},
		{soldRow, "is closed"},
	} {
		lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), tc.row.ID)
		if err != nil {
			t.Fatal(err)
		}
		p, shares := types.MustNewMoney("30.00"), types.MustNewQuantity("4")
		_, err = f.env.svc.Sell(t.Context(), a.ID, f.sec, jun, shares, nil, &p, types.ZeroMoney, "", []SellLotAllocation{{LotID: lot.ID, Shares: shares}})
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Sell() error = %v, want one that says %q", err, tc.want)
		}
	}
	other.wantOpenedLot(t, otherRow.ID, jan, "10", "10", "20", false)
	f.wantRows(t, a, 3)
}

// An edit of a share transfer into a position that no replay rebuilds takes
// the old shares out of it before the new ones go in.
func TestUpdateTransferShares_IntoAnUnreplayablePosition(t *testing.T) {
	t.Parallel()
	e := newMergerEnv(t)
	if err := e.spinOff(SpinOffParams{ShareRatio: 1, ParentAllocationPct: 80}); err != nil {
		t.Fatalf("SpinOff() error = %v", err)
	}
	legacyRowBeforeSpinOff(t, e, 2, false) // 15 @ 83.3333
	e.apply(t, dsOp{acct: 3, date: day(time.June, 1), buy: true, shares: 10, price: 50})
	from, to, date := e.accounts[3].ID, e.accounts[2].ID, day(time.June, 2)
	res, err := e.env.invSvc.TransferShares(t.Context(), from, to, e.parent, date, bq("4"), "", nil)
	if err != nil {
		t.Fatalf("TransferShares() error = %v", err)
	}
	if _, err := NewEditService(e.env.invSvc).UpdateTransferShares(t.Context(), res.SourceTransaction.ID, from, to, date, e.parent, bq("6"), "", nil); err != nil {
		t.Fatalf("UpdateTransferShares() error = %v", err)
	}
	assertPosition(t, e, "after the edit", 2, e.parent, "21", "73.8095")
	assertPosition(t, e, "after the edit", 3, e.parent, "4", "50")
}

// Shares can be bought for $0. A lot that cost $0, or that an edit gives a
// cost of $0, follows an edit as another lot does. Only a share transfer
// cannot carry a basis of $0.
func TestEditBuy_ZeroCostLotSoldAgainst(t *testing.T) {
	t.Parallel()
	jan, feb, mar, jun := basisDay(time.January, 2), basisDay(time.February, 1), basisDay(time.March, 1), basisDay(time.June, 3)
	kinds := []TransactionType{TransactionTypeBuy, TransactionTypeReinvestDividend}
	setup := func(t *testing.T, kind TransactionType, price string) (basisFixture, *account.Account, func(date types.Date, price string) (*Transaction, error)) {
		t.Helper()
		f := newBasisFixture(t, "EDRZ")
		a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
		row, err := addRow(f.env, a.ID, f.sec, rowValues{typ: kind, date: feb, shares: "10", price: price})
		if err != nil {
			t.Fatalf("%s at $%s: error = %v", kind, price, err)
		}
		return f, a, func(date types.Date, price string) (*Transaction, error) {
			return editRow(f.env, row.ID, a.ID, f.sec, rowValues{typ: kind, date: date, shares: "10", price: price})
		}
	}
	for _, kind := range kinds {
		for _, tc := range []struct {
			name     string
			from, to string
			date     types.Date
			gain     string // of 4 shares sold at $30
		}{
			{"memo", "0", "0", feb, "120"},
			{"date", "0", "0", jan, "120"},
			{"price to $0", "20", "0", feb, "120"},
			{"price from $0", "0", "20", feb, "40"},
			{"date, and price to $0", "20", "0", jan, "120"},
		} {
			t.Run(string(kind)+", "+tc.name, func(t *testing.T) {
				t.Parallel()
				f, a, edit := setup(t, kind, tc.from)
				f.sell(t, a, mar, "4")
				edited, err := edit(tc.date, tc.to)
				if err != nil {
					t.Fatalf("the edit: error = %v", err)
				}
				lot := f.wantOpenedLot(t, edited.ID, tc.date, "6", "10", tc.to, false)
				f.wantLotCost(t, lot.ID, tc.to)
				gain, _, err := f.env.valSvc.realizedGain(a.ID, f.sec, true)
				if err != nil || gain.String() != tc.gain {
					t.Errorf("realized gain = %s, %v, want %s", gain, err, tc.gain)
				}
			})
		}
	}

	t.Run("after a split", func(t *testing.T) {
		t.Parallel()
		f, a, edit := setup(t, TransactionTypeBuy, "0")
		f.sell(t, a, mar, "4")
		f.split(t, jun)
		edited, err := edit(feb, "0")
		if err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantOpenedLot(t, edited.ID, feb, "12", "20", "0", false)
	})

	t.Run("a share transfer cannot carry $0", func(t *testing.T) {
		t.Parallel()
		f, a, edit := setup(t, TransactionTypeBuy, "20")
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		c := createLotTrackingAccount(t, f.env.accountRepo, "Third")
		toB := f.transfer(t, a, b, mar, "5")
		toC := f.transfer(t, b, c, jun, "2")
		_, err := edit(feb, "0")
		wantSentBasisRefused(t, err)
		f.wantLegs(t, toB, "100")
		f.wantLegs(t, toC, "40")
		f.wantOpenedLot(t, toC.DestinationTransaction.ID, feb, "2", "2", "20", false)
	})

	// The transfer sends 5 shares of the $0 lot and 5 at $30, so it has a basis.
	mixed := func(t *testing.T, price string) (basisFixture, func(types.Date, string) (*Transaction, error), *account.Account, *ShareTransferResult) {
		t.Helper()
		f, a, edit := setup(t, TransactionTypeBuy, price)
		b := createLotTrackingAccount(t, f.env.accountRepo, "Second")
		paid := f.buy(t, a, mar, "10", "30.00")
		var allocs []SellLotAllocation
		lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, f.sec, false)
		if err != nil {
			t.Fatal(err)
		}
		for _, lot := range lots {
			allocs = append(allocs, SellLotAllocation{LotID: lot.ID, Shares: types.MustNewQuantity("5")})
		}
		if len(allocs) != 2 || paid == nil {
			t.Fatalf("the account has %d open lots, want 2", len(allocs))
		}
		return f, edit, b, f.transfer(t, a, b, mar, "10", allocs...)
	}
	received := func(t *testing.T, f basisFixture, res *ShareTransferResult, want ...string) {
		t.Helper()
		lots, err := f.env.lotRepo.ListBySourceTransaction(t.Context(), res.DestinationTransaction.ID)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, l := range lots {
			got = append(got, fmt.Sprintf("%s: %s @ %s", l.PurchaseDate, l.Shares, l.CostPerShare))
		}
		slices.Sort(got)
		if !slices.Equal(got, want) {
			t.Errorf("lots of the receiving account = %v, want %v", got, want)
		}
	}
	for _, from := range []string{"0", "20"} {
		t.Run("a share transfer with a paid lot, from $"+from, func(t *testing.T) {
			t.Parallel()
			f, edit, _, res := mixed(t, from)
			if _, err := edit(jan, "0"); err != nil {
				t.Fatalf("UpdateBuy() error = %v", err)
			}
			f.wantLegs(t, res, "150")
			received(t, f, res, fmt.Sprintf("%s: 5 @ 0", jan), fmt.Sprintf("%s: 5 @ 30", mar))
		})
	}

	// The next transfer sends shares of the $0 lot only.
	t.Run("an onward transfer cannot carry $0", func(t *testing.T) {
		t.Parallel()
		f, edit, b, res := mixed(t, "20")
		c := createLotTrackingAccount(t, f.env.accountRepo, "Third")
		onward := f.transfer(t, b, c, jun, "3") // FIFO: of the lot at $20
		_, err := edit(feb, "0")
		wantSentBasisRefused(t, err)
		f.wantLegs(t, res, "250")
		f.wantLegs(t, onward, "60")
	})
}

// A move that would leave a lot with a cost below $0 is refused, and changes
// nothing. A cost of $0 is valid.
func TestMoveLot_RefusesANegativeCost(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDRM")
	a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
	jan := basisDay(time.January, 2)
	buy := f.buy(t, a, jan, "10", "20.00")
	lot := f.wantOpenedLot(t, buy.ID, jan, "10", "10", "20", false)
	move := func(by string) error {
		return f.env.db.WithTx(t.Context(), func(tx db.Queryer) error {
			run := &sentBasisRun{s: f.env.svc.InTx(tx)}
			return run.moveLot(t.Context(), lot, lotMove{cost: types.MustNewMoney(by)}, a, func(reason string) error {
				return &LotSoldAgainstError{LotID: lot.ID.String(), Reason: reason}
			})
		})
	}
	wantSoldAgainst(t, move("-20.01"))
	f.wantLotCost(t, lot.ID, "20")
	if err := move("-20.00"); err != nil {
		t.Fatalf("moveLot(to $0) error = %v", err)
	}
	f.wantLotCost(t, lot.ID, "0")
}
