package investment

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// lotRemoval is one of the three rows that take shares out of a lot-tracking
// account by lot allocations. They share one check of the allocations
// (HIGH-12).
type lotRemoval int

const (
	removeBySell lotRemoval = iota
	removeByFeeLiquidation
	removeByTransfer
)

var lotRemovals = []lotRemoval{removeBySell, removeByFeeLiquidation, removeByTransfer}

func (r lotRemoval) String() string {
	return [...]string{"sell", "fee liquidation", "share transfer"}[r]
}

// rows is the number of rows a removal that succeeds writes.
func (r lotRemoval) rows() int {
	if r == removeByTransfer {
		return 2
	}
	return 1
}

func (r lotRemoval) run(env *testServiceEnv, src, dst, sec types.ID, date types.Date, shares types.Quantity, allocs []SellLotAllocation) error {
	price := types.MustNewMoney("25")
	var err error
	switch r {
	case removeBySell:
		_, err = env.svc.Sell(context.Background(), src, sec, date, shares, nil, &price, types.ZeroMoney, "", allocs)
	case removeByFeeLiquidation:
		_, err = env.svc.FeeLiquidation(context.Background(), src, sec, date, shares, nil, &price, types.ZeroMoney, "", allocs)
	case removeByTransfer:
		_, err = env.svc.TransferShares(context.Background(), src, dst, sec, date, shares, "", allocs)
	}
	return err
}

// lotAllocationFixture is a lot-tracking source account that holds one
// security in lots, and a lot-tracking destination for share transfers.
type lotAllocationFixture struct {
	env      *testServiceEnv
	src, dst types.ID
	sec      types.ID
	lots     []types.ID
}

// newLotAllocationFixture buys one lot of each given size, in that order, at
// $10 a share.
func newLotAllocationFixture(t *testing.T, env *testServiceEnv, ticker string, sizes ...string) *lotAllocationFixture {
	t.Helper()
	f := &lotAllocationFixture{
		env: env,
		src: createLotTrackingAccount(t, env.accountRepo, ticker+" Source").ID,
		dst: createLotTrackingAccount(t, env.accountRepo, ticker+" Dest").ID,
		sec: createSec(t, env.secRepo, ticker).ID,
	}
	price := types.MustNewMoney("10")
	for i, size := range sizes {
		date := types.NewDate(2024, time.January, 2+i)
		buy, err := env.svc.Buy(t.Context(), f.src, f.sec, date, types.MustNewQuantity(size), nil, &price, types.ZeroMoney, "")
		if err != nil {
			t.Fatalf("Buy(%s) error = %v", size, err)
		}
		lot, err := env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID)
		if err != nil {
			t.Fatalf("GetBySourceTransaction() error = %v", err)
		}
		f.lots = append(f.lots, lot.ID)
	}
	return f
}

// lotShares returns the shares of each source lot, in buy order.
func (f *lotAllocationFixture) lotShares(t *testing.T) []types.Quantity {
	t.Helper()
	out := make([]types.Quantity, len(f.lots))
	for i, id := range f.lots {
		lot, err := f.env.lotRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		out[i] = lot.Shares
	}
	return out
}

// rowCount returns the number of rows of the fixture's security.
func (f *lotAllocationFixture) rowCount(t *testing.T) int {
	t.Helper()
	rows, err := f.env.invRepo.ListBySecurity(t.Context(), f.sec)
	if err != nil {
		t.Fatalf("ListBySecurity() error = %v", err)
	}
	return len(rows)
}

// checkJunctions fails unless each source lot holds its original shares less
// the shares its junction rows took, and no lot holds fewer than zero.
func (f *lotAllocationFixture) checkJunctions(t *testing.T) {
	t.Helper()
	taken, err := f.env.transactionLotRepo.SumSharesByLot(t.Context(), f.lots)
	if err != nil {
		t.Fatalf("SumSharesByLot() error = %v", err)
	}
	for i, id := range f.lots {
		lot, err := f.env.lotRepo.GetByID(t.Context(), id)
		if err != nil {
			t.Fatalf("GetByID() error = %v", err)
		}
		if lot.Shares.IsNegative() {
			t.Errorf("lot %d holds %s shares", i, lot.Shares)
		}
		if want := lot.OriginalShares.Sub(taken[id]); lot.Shares.Cmp(want) != 0 {
			t.Errorf("lot %d holds %s shares, but its original %s less the %s its junctions took is %s",
				i, lot.Shares, lot.OriginalShares, taken[id], want)
		}
	}
}

func quantities(qs []types.Quantity) string {
	s := make([]string, len(qs))
	for i, q := range qs {
		s[i] = q.String()
	}
	return strings.Join(s, ",")
}

// TestLotAllocation_DuplicateLotRefused is HIGH-12: each allocation was
// checked against a fresh copy of its lot, so two allocations of 8 shares on
// one 10-share lot both passed, and 16 shares left a lot that held 10.
func TestLotAllocation_DuplicateLotRefused(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	for _, r := range lotRemovals {
		t.Run(r.String(), func(t *testing.T) {
			f := newLotAllocationFixture(t, env, fmt.Sprintf("DUP%d", r), "10")
			date := types.NewDate(2024, time.March, 1)
			for _, tc := range []struct {
				name  string
				each  string
				total string
			}{
				{"more than the lot holds", "8", "16"},
				{"within the lot", "4", "8"},
			} {
				allocs := []SellLotAllocation{
					{LotID: f.lots[0], Shares: types.MustNewQuantity(tc.each)},
					{LotID: f.lots[0], Shares: types.MustNewQuantity(tc.each)},
				}
				err := r.run(env, f.src, f.dst, f.sec, date, types.MustNewQuantity(tc.total), allocs)
				var dup *DuplicateLotAllocationError
				if !errors.As(err, &dup) {
					t.Fatalf("%s: error = %v, want DuplicateLotAllocationError", tc.name, err)
				}
				if dup.LotID != f.lots[0].String() {
					t.Errorf("%s: LotID = %s, want %s", tc.name, dup.LotID, f.lots[0])
				}
				if got := quantities(f.lotShares(t)); got != "10" {
					t.Errorf("%s: lot shares = %s, want 10", tc.name, got)
				}
				if got := f.rowCount(t); got != 1 {
					t.Errorf("%s: rows = %d, want only the buy", tc.name, got)
				}
			}
		})
	}
}

// TestLotAllocation_NonPositiveRefused shows that an allocation of zero or
// fewer shares is refused before anything is written, also when the other
// allocations make up the total.
func TestLotAllocation_NonPositiveRefused(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	for _, r := range lotRemovals {
		t.Run(r.String(), func(t *testing.T) {
			f := newLotAllocationFixture(t, env, fmt.Sprintf("NEG%d", r), "12", "5")
			date := types.NewDate(2024, time.March, 1)
			for _, bad := range []string{"0", "-2"} {
				allocs := []SellLotAllocation{
					{LotID: f.lots[0], Shares: types.MustNewQuantity("10").Sub(types.MustNewQuantity(bad))},
					{LotID: f.lots[1], Shares: types.MustNewQuantity(bad)},
				}
				err := r.run(env, f.src, f.dst, f.sec, date, types.MustNewQuantity("10"), allocs)
				if err == nil || !strings.Contains(err.Error(), "must be positive") {
					t.Fatalf("allocation of %s: error = %v, want a refusal that it must be positive", bad, err)
				}
				if got := quantities(f.lotShares(t)); got != "12,5" {
					t.Errorf("allocation of %s: lot shares = %s, want 12,5", bad, got)
				}
				if got := f.rowCount(t); got != 2 {
					t.Errorf("allocation of %s: rows = %d, want only the buys", bad, got)
				}
			}
		})
	}
}

// TestLotAllocation_Property sends random lot allocations to a sell, a fee
// liquidation or a share transfer. An allocation can name a lot that another
// allocation names, be for zero or fewer shares, take more than its lot
// holds, or not make up the total. A model of the lots says whether the
// allocations are good: if they are, the row must be written and each lot
// must lose the shares its allocation takes; if not, the row must be refused
// and no lot may change. After each row, every lot must hold its original
// shares less the shares its junction rows took.
//
// A failure names its seed; run it again with -run 'TestLotAllocation_Property/seed=N$'.
func TestLotAllocation_Property(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	cases := uint64(24)
	if testing.Short() {
		cases = 6
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runLotAllocation(t, env, seed)
		})
	}
}

func runLotAllocation(t *testing.T, env *testServiceEnv, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x4849474831320a))
	sizes := make([]string, 2+rng.IntN(3))
	for i := range sizes {
		sizes[i] = fmt.Sprintf("%d", 1+rng.IntN(15))
	}
	f := newLotAllocationFixture(t, env, fmt.Sprintf("PAL%03d", seed), sizes...)
	model := f.lotShares(t)
	rows := f.rowCount(t)

	for step := range 12 {
		r := lotRemovals[rng.IntN(len(lotRemovals))]
		allocs := make([]SellLotAllocation, 1+rng.IntN(4))
		total := types.ZeroQuantity
		for i := range allocs {
			var shares types.Quantity
			switch rng.IntN(10) {
			case 0:
				shares = types.ZeroQuantity
			case 1:
				shares = types.MustNewQuantity("-1")
			case 2:
				shares = types.MustNewQuantity(fmt.Sprintf("%d.5", rng.IntN(6)))
			default:
				shares = types.MustNewQuantity(fmt.Sprintf("%d", 1+rng.IntN(8)))
			}
			allocs[i] = SellLotAllocation{LotID: f.lots[rng.IntN(len(f.lots))], Shares: shares}
			total = total.Add(shares)
		}
		if rng.IntN(8) == 0 {
			total = total.Add(types.MustNewQuantity("1"))
		}

		// The model: the allocations are good when they make up the total,
		// each is for a positive number of shares, no two name one lot, and
		// each fits in its lot.
		good := total.IsPositive()
		sum := types.ZeroQuantity
		named := make(map[types.ID]bool)
		want := append([]types.Quantity(nil), model...)
		for _, a := range allocs {
			sum = sum.Add(a.Shares)
			idx := indexOfLot(f.lots, a.LotID)
			if !a.Shares.IsPositive() || named[a.LotID] || want[idx].Cmp(a.Shares) < 0 {
				good = false
				continue
			}
			named[a.LotID] = true
			want[idx] = want[idx].Sub(a.Shares)
		}
		if sum.Cmp(total) != 0 {
			good = false
		}

		desc := fmt.Sprintf("step %d: %s of %s from lots %s by %s", step, r, total, quantities(model), describeAllocs(f.lots, allocs))
		date := types.NewDate(2024, time.March, 1).AddDays(step)
		err := r.run(env, f.src, f.dst, f.sec, date, total, allocs)
		switch {
		case good && err != nil:
			t.Fatalf("%s: error = %v, want it written", desc, err)
		case !good && err == nil:
			t.Fatalf("%s: written, want it refused", desc)
		case good:
			model = want
			rows += r.rows()
		}
		if got := quantities(f.lotShares(t)); got != quantities(model) {
			t.Fatalf("%s: lot shares = %s, want %s", desc, got, quantities(model))
		}
		if got := f.rowCount(t); got != rows {
			t.Fatalf("%s: rows = %d, want %d", desc, got, rows)
		}
		f.checkJunctions(t)
	}
}

func indexOfLot(lots []types.ID, id types.ID) int {
	for i, l := range lots {
		if l == id {
			return i
		}
	}
	panic("lot not in fixture")
}

func describeAllocs(lots []types.ID, allocs []SellLotAllocation) string {
	s := make([]string, len(allocs))
	for i, a := range allocs {
		s[i] = fmt.Sprintf("lot%d:%s", indexOfLot(lots, a.LotID), a.Shares)
	}
	return "[" + strings.Join(s, " ") + "]"
}
