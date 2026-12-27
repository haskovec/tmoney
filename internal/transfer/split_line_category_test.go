package transfer

import (
	"fmt"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// seedSplitLineTo creates a two-line split in Checking: an income line, and a
// transfer line of lineAmount to target with the category lineCat (NilID for an
// uncategorized line). It returns the transfer_id of the transfer line and the
// row ID of the counterpart leg that the transaction service mints in target.
func (h *harness) seedSplitLineTo(target *account.Account, lineAmount string, lineCat, salaryID types.ID) (transferID, counterpartID types.ID) {
	h.t.Helper()

	earnings := types.MustNewMoney("1200.00")
	line := types.MustNewMoney(lineAmount)
	parent := transaction.NewTransaction(h.checking.ID, testDate(), earnings.Add(line))
	xfer := transaction.NewSplit(parent.ID, lineCat, line)
	xfer.TransferAccountID = types.NullableID{ID: target.ID, Valid: true}

	splits := []*transaction.Split{transaction.NewSplit(parent.ID, salaryID, earnings), xfer}
	if err := h.txnSvc.CreateWithSplits(h.t.Context(), parent, splits); err != nil {
		h.t.Fatalf("setup: create split with a transfer line to %s: %v", target.Name, err)
	}

	saved, err := h.txnSvc.GetSplits(h.t.Context(), parent.ID)
	if err != nil {
		h.t.Fatalf("setup: read back splits: %v", err)
	}
	for _, s := range saved {
		if s.ID != xfer.ID {
			continue
		}
		if !s.TransferID.Valid {
			h.t.Fatalf("setup: transfer line %s has no transfer_id", xfer.ID)
		}
		return s.TransferID.ID, h.counterpartOf(target, s.TransferID.ID)
	}
	h.t.Fatalf("setup: transfer line %s not found among %d splits", xfer.ID, len(saved))
	return types.NilID, types.NilID
}

// counterpartOf returns the row ID of the one leg of transferID in target's
// ledger.
func (h *harness) counterpartOf(target *account.Account, transferID types.ID) types.ID {
	h.t.Helper()
	var ids []types.ID
	if target.Type.IsInvestmentType() {
		rows, err := h.invRepo.ListByTransferID(h.t.Context(), transferID)
		if err != nil {
			h.t.Fatalf("setup: list investment counterpart: %v", err)
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
	} else {
		rows, err := h.txnRepo.ListByTransferID(h.t.Context(), transferID)
		if err != nil {
			h.t.Fatalf("setup: list counterpart: %v", err)
		}
		for _, r := range rows {
			ids = append(ids, r.ID)
		}
	}
	if len(ids) != 1 {
		h.t.Fatalf("setup: transfer %s has %d counterpart legs in %s, want 1", transferID, len(ids), target.Name)
	}
	return ids[0]
}

// TestSplitLine_Category_Property checks the category of a transfer LINE in a
// multi-line split, as Get and Resolve read it (HIGH-03). The test walks the
// whole space: a categorized and an uncategorized line, a bank and an
// investment target, money out of and into the split's account.
//
// For each read:
//   - Transfer.CategoryID is the line's category, and is not valid when the
//     line has no category. An uncategorized line was read as valid with the
//     nil ID, a category that does not exist.
//   - The split leg carries the same category as the transfer.
//   - A bank counterpart carries the same category too, because the
//     transaction service copies the line's category onto it. An investment
//     counterpart carries none: investment_transactions has no category_id.
//   - No category on the transfer or on a leg is valid with the nil ID.
func TestSplitLine_Category_Property(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	salary := h.newCategory("Salary", category.TypeIncome)
	transferCat := h.newCategory("Savings Contribution", category.TypeExpense)

	targets := []*account.Account{h.savings, h.brokerage}
	amounts := map[string]string{"out": "-200.00", "in": "200.00"}

	for _, categorized := range []bool{false, true} {
		for _, target := range targets {
			for direction, amount := range amounts {
				name := fmt.Sprintf("categorized=%t/%s/%s", categorized, target.Name, direction)
				t.Run(name, func(t *testing.T) {
					defer h.bind(t)()

					lineCat, want := types.NilID, types.NullableID{}
					if categorized {
						lineCat = transferCat.ID
						want = types.NullableID{ID: transferCat.ID, Valid: true}
					}
					transferID, counterpartID := h.seedSplitLineTo(target, amount, lineCat, salary.ID)

					reads := map[string]func() (*Transfer, error){
						"Get":     func() (*Transfer, error) { return h.svc.Get(t.Context(), transferID) },
						"Resolve": func() (*Transfer, error) { return h.svc.Resolve(t.Context(), counterpartID) },
					}
					for readName, read := range reads {
						got, err := read()
						if err != nil {
							t.Fatalf("%s: %v", readName, err)
						}
						if got.Shape != ShapeSplitLine {
							t.Fatalf("%s: Shape = %v, want ShapeSplitLine", readName, got.Shape)
						}
						checkSplitLineCategory(t, readName, got, counterpartID, target, want)
					}
				})
			}
		}
	}
}

// checkSplitLineCategory checks the properties of TestSplitLine_Category_Property
// on one read of a split-line transfer.
func checkSplitLineCategory(t *testing.T, readName string, got *Transfer, counterpartID types.ID, target *account.Account, want types.NullableID) {
	t.Helper()

	if got.CategoryID != want {
		t.Errorf("%s: Transfer.CategoryID = %+v, want %+v", readName, got.CategoryID, want)
	}
	if got.CategoryID.Valid && got.CategoryID.ID.IsNil() {
		t.Errorf("%s: Transfer.CategoryID is valid with the nil ID", readName)
	}

	var sawSplit, sawCounterpart bool
	for _, leg := range got.Legs() {
		if leg.CategoryID.Valid && leg.CategoryID.ID.IsNil() {
			t.Errorf("%s: %s leg %s: CategoryID is valid with the nil ID", readName, leg.Ledger, leg.RowID)
		}
		switch {
		case leg.Ledger == LedgerSplit:
			sawSplit = true
			if leg.CategoryID != want {
				t.Errorf("%s: split leg CategoryID = %+v, want %+v", readName, leg.CategoryID, want)
			}
		case leg.RowID == counterpartID:
			sawCounterpart = true
			wantCounterpart := want
			if target.Type.IsInvestmentType() {
				wantCounterpart = types.NullableID{}
			}
			if leg.CategoryID != wantCounterpart {
				t.Errorf("%s: counterpart leg in %s: CategoryID = %+v, want %+v",
					readName, target.Name, leg.CategoryID, wantCounterpart)
			}
		}
	}
	if !sawSplit || !sawCounterpart {
		t.Errorf("%s: legs = %+v; want the split leg and counterpart %s", readName, got.Legs(), counterpartID)
	}
}
