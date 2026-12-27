package investment

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// Regression: an account with lots and a position row for the parent must not
// have the spin-off applied twice, once for each. Since HIGH-15 an account that
// tracks lots has no position row, but an enable-lots that failed part way
// before HIGH-13 left both.
func TestSpinOff_LotTrackedAccount_DoesNotDoubleCountPosition(t *testing.T) {
	t.Parallel()
	env := createCATestEnv(t)
	acct := createLotTrackingAccount(t, env.accountRepo, "Northwind IRA")
	parent := createSec(t, env.secRepo, "ETHE")
	child := createSec(t, env.secRepo, "ETH")
	spinDate := types.NewDate(2024, time.July, 23)

	// Buy 10 ETHE @ $100 → one parent lot.
	price100 := types.MustNewMoney("100.00")
	if _, err := env.invSvc.Buy(t.Context(), acct.ID, parent.ID, types.NewDate(2024, time.January, 2), types.MustNewQuantity("10"), nil, &price100, types.ZeroMoney, ""); err != nil {
		t.Fatalf("Buy: %v", err)
	}
	// Simulate the leftover position.
	stale := NewPositionWithShares(acct.ID, parent.ID, types.MustNewQuantity("10"), types.MustNewMoney("100"))
	if err := env.positionRepo.CreateOrUpdate(t.Context(), &stale); err != nil {
		t.Fatalf("seed stale position: %v", err)
	}

	params := SpinOffParams{ShareRatio: 1.0, ParentAllocationPct: 80}
	if _, err := env.caSvc.SpinOff(t.Context(), parent.ID, child.ID, spinDate, params, types.MustNewMoney("5.00")); err != nil {
		t.Fatalf("SpinOff: %v", err)
	}

	// Exactly one ETH exchange transaction (from the single parent lot), not two.
	if childTxns, _ := env.invRepo.ListBySecurity(t.Context(), child.ID); len(childTxns) != 1 {
		t.Errorf("child exchange transactions = %d, want 1 (no position double-count)", len(childTxns))
	}
	// One child lot, totaling 10 shares.
	childLots, _ := env.lotRepo.ListByAccountAndSecurity(t.Context(), acct.ID, child.ID, true)
	total := types.ZeroQuantity
	for _, l := range childLots {
		total = total.Add(l.Shares)
	}
	if total.String() != "10" {
		t.Errorf("child lot shares total = %s, want 10", total.String())
	}
	// No child position row (the position path was skipped for the lot-tracked account).
	if childPositions, _ := env.positionRepo.GetPositionsBySecurity(t.Context(), child.ID); len(childPositions) != 0 {
		t.Errorf("child positions = %d, want 0 (position path skipped for lot-tracked account)", len(childPositions))
	}
}
