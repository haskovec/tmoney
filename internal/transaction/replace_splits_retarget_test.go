package transaction

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin CRIT-12: ReplaceSplits matched a new transfer line to an old
// one by transfer_id alone. A caller that loads the lines, moves one to another
// target and sends it back with its transfer_id kept the old counterpart, so the
// split row pointed at the new target while the counterpart stayed in the old
// one. A line now keeps its transfer_id only when its target is the same.

// counterpartsIn returns the transfer_ids of the counterparts that the split
// lines of the fixture keep in acctID, on the bank table and in the investment
// adapter.
func counterpartsIn(t *testing.T, svc *Service, adapter *fakeInvCounterpart, acctID types.ID) []types.ID {
	t.Helper()
	var ids []types.ID
	txns, err := svc.ListByAccount(t.Context(), acctID)
	if err != nil {
		t.Fatalf("ListByAccount: %v", err)
	}
	for _, txn := range txns {
		if txn.TransferID.Valid {
			ids = append(ids, txn.TransferID.ID)
		}
	}
	for _, r := range adapter.rows {
		if r.invAcctID == acctID {
			ids = append(ids, r.transferID)
		}
	}
	return ids
}

func TestReplaceSplits_RetargetWithTransferID_MovesCounterpart(t *testing.T) {
	tests := []struct {
		name       string
		fromType   account.Type
		toType     account.Type
		wantInvRow bool
	}{
		{"bank to bank", account.TypeSavings, account.TypeSavings, false},
		{"bank to investment", account.TypeSavings, account.TypeInvestment, true},
		{"investment to bank", account.TypeInvestment, account.TypeSavings, false},
		{"investment to investment", account.TypeInvestment, account.TypeHSAInvestment, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, accountRepo, adapter, categoryRepo := createTestServiceWithAdapter(t)
			checking := createTestAccount(t, accountRepo, "Checking")
			from := createTestAccountOfType(t, accountRepo, "From", tt.fromType)
			to := createTestAccountOfType(t, accountRepo, "To", tt.toType)
			food := category.NewCategory("Food", category.TypeExpense)
			if err := categoryRepo.Create(t.Context(), food); err != nil {
				t.Fatalf("create category: %v", err)
			}

			parent := NewTransaction(checking.ID, types.Today(), types.MustNewMoney("-100.00"))
			if err := svc.CreateWithSplits(t.Context(), parent, []*Split{
				NewSplit(parent.ID, food.ID, types.MustNewMoney("-60.00")),
				makeTransferLineSplit(parent.ID, from.ID, types.MustNewMoney("-40.00")),
			}); err != nil {
				t.Fatalf("CreateWithSplits: %v", err)
			}
			oldID := transferLineOf(t, svc, parent.ID).TransferID.ID

			// Edit the stored lines in place: move the transfer line to the new
			// target and keep every other field, its transfer_id included.
			lines, err := svc.GetSplits(t.Context(), parent.ID)
			if err != nil {
				t.Fatalf("GetSplits: %v", err)
			}
			for _, l := range lines {
				if l.TransferAccountID.Valid {
					l.TransferAccountID = types.NullableID{ID: to.ID, Valid: true}
				}
			}
			if err := svc.ReplaceSplits(t.Context(), parent.ID, lines); err != nil {
				t.Fatalf("ReplaceSplits: %v", err)
			}

			if got := counterpartsIn(t, svc, adapter, from.ID); len(got) != 0 {
				t.Errorf("old target still holds counterparts %v, want none", got)
			}
			line := transferLineOf(t, svc, parent.ID)
			if line.TransferAccountID.ID != to.ID {
				t.Fatalf("stored line targets %s, want %s", line.TransferAccountID.ID, to.ID)
			}
			if line.TransferID.ID == oldID {
				t.Errorf("moved line kept transfer_id %s; a line to a new target gets a new one", oldID)
			}
			got := counterpartsIn(t, svc, adapter, to.ID)
			if len(got) != 1 || got[0] != line.TransferID.ID {
				t.Fatalf("new target holds counterparts %v, want exactly [%s]", got, line.TransferID.ID)
			}
			if tt.wantInvRow {
				row := adapter.findRowByTransferID(line.TransferID.ID)
				if row == nil || !row.amount.Equal(types.MustNewMoney("40.00")) || row.otherAcctID != checking.ID {
					t.Errorf("investment counterpart %+v, want +40.00 from Checking", row)
				}
				return
			}
			cp, err := svc.findPairedByTransferID(t.Context(), line.TransferID.ID)
			if err != nil || cp == nil {
				t.Fatalf("bank counterpart missing: err=%v", err)
			}
			if !cp.Amount.Equal(types.MustNewMoney("40.00")) || cp.TransferAccountID.ID != checking.ID {
				t.Errorf("bank counterpart amount %s other %s, want 40.00 from Checking", cp.Amount, cp.TransferAccountID.ID)
			}
		})
	}
}

// A move to a new target deletes the old counterpart, so a reconciled one
// refuses the move before any write. When the move kept the old transfer_id,
// nothing checked the counterpart, and the reconciled row stayed in Savings
// for a line that now pointed at Vacation.
func TestReplaceSplits_RetargetWithTransferID_ReconciledCounterpartBlocks(t *testing.T) {
	f := setupBankXfer(t)
	vacation := createTestAccount(t, f.accountRepo, "Vacation")
	cp, err := f.svc.findPairedByTransferID(t.Context(), f.transferID)
	if err != nil || cp == nil {
		t.Fatalf("counterpart missing: %v", err)
	}
	cp.SetStatus(StatusReconciled)
	if err := f.svc.txnRepo.Update(t.Context(), cp); err != nil {
		t.Fatalf("reconcile counterpart: %v", err)
	}

	lines, err := f.svc.GetSplits(t.Context(), f.parentID)
	if err != nil {
		t.Fatalf("GetSplits: %v", err)
	}
	for _, l := range lines {
		if l.TransferAccountID.Valid {
			l.TransferAccountID = types.NullableID{ID: vacation.ID, Valid: true}
		}
	}
	err = f.svc.ReplaceSplits(t.Context(), f.parentID, lines)
	if _, ok := errors.AsType[*IsReconciledError](err); !ok {
		t.Fatalf("expected IsReconciledError, got %v", err)
	}

	line := transferLineOf(t, f.svc, f.parentID)
	if line.TransferAccountID.ID != f.savingsID || line.TransferID.ID != f.transferID {
		t.Errorf("refused move changed the line: target %s id %s", line.TransferAccountID.ID, line.TransferID.ID)
	}
	if n := accountTxnCount(t, f.svc, vacation.ID); n != 0 {
		t.Errorf("Vacation holds %d rows after a refused move, want 0", n)
	}
}

// planLine builds a transfer line for the plan tests.
func planLine(target types.ID, transferID types.NullableID, amount string) *Split {
	return &Split{
		BaseModel:         types.NewBaseModel(),
		Amount:            types.MustNewMoney(amount),
		TransferAccountID: types.NullableID{ID: target, Valid: true},
		TransferID:        transferID,
	}
}

func someID(id types.ID) types.NullableID { return types.NullableID{ID: id, Valid: true} }

func TestPlanSplitReplacement_TransferIDs(t *testing.T) {
	b, c := types.NewID(), types.NewID()
	x, y := types.NewID(), types.NewID()

	t.Run("lines that swap targets keep the counterparts where they are", func(t *testing.T) {
		olds := []*Split{planLine(b, someID(x), "-10.00"), planLine(c, someID(y), "-20.00")}
		news := []*Split{planLine(c, someID(x), "-10.00"), planLine(b, someID(y), "-20.00")}
		plan := planSplitReplacement(olds, news)

		if news[0].TransferID.ID != y || news[1].TransferID.ID != x {
			t.Errorf("line to C got %s, line to B got %s; want the ids of the counterparts on those targets (%s, %s)",
				news[0].TransferID.ID, news[1].TransferID.ID, y, x)
		}
		if len(plan.removedLines) != 0 || len(plan.addedSplits) != 0 {
			t.Errorf("plan removes %d lines and adds %d, want neither", len(plan.removedLines), len(plan.addedSplits))
		}
		if len(plan.retainedChanged) != 2 {
			t.Errorf("plan re-syncs %d counterparts, want 2 (each target's amount changed)", len(plan.retainedChanged))
		}
	})

	t.Run("a moved line gets a new transfer_id", func(t *testing.T) {
		olds := []*Split{planLine(b, someID(x), "-10.00")}
		news := []*Split{planLine(c, someID(x), "-10.00")}
		plan := planSplitReplacement(olds, news)

		if len(plan.removedLines) != 1 || plan.removedLines[0] != olds[0] {
			t.Errorf("removed %v, want the old line with transfer_id %s", plan.removedLines, x)
		}
		if len(plan.addedSplits) != 1 || plan.addedSplits[0] != news[0] {
			t.Fatalf("added %v, want the moved line", plan.addedSplits)
		}
		if !news[0].TransferID.Valid || news[0].TransferID.ID == x {
			t.Errorf("moved line has transfer_id %v, want a new one", news[0].TransferID)
		}
	})

	t.Run("a line that names a counterpart keeps it before a line matched by target", func(t *testing.T) {
		olds := []*Split{planLine(c, someID(y), "-20.00")}
		news := []*Split{planLine(c, types.NullableID{}, "-5.00"), planLine(c, someID(y), "-20.00")}
		plan := planSplitReplacement(olds, news)

		if news[1].TransferID.ID != y {
			t.Errorf("the line that names %s got %s", y, news[1].TransferID.ID)
		}
		if len(plan.retainedChanged) != 0 {
			t.Errorf("plan re-syncs %d counterparts, want 0 (the named line is unchanged)", len(plan.retainedChanged))
		}
		if len(plan.addedSplits) != 1 || plan.addedSplits[0] != news[0] || news[0].TransferID.ID == y {
			t.Errorf("want the line without an id added with a new transfer_id, got %v (id %v)", plan.addedSplits, news[0].TransferID)
		}
	})

	t.Run("two added lines that name one transfer_id get two", func(t *testing.T) {
		q := types.NewID()
		news := []*Split{planLine(b, someID(q), "-10.00"), planLine(c, someID(q), "-20.00")}
		plan := planSplitReplacement(nil, news)

		if len(plan.addedSplits) != 2 {
			t.Fatalf("added %d lines, want 2", len(plan.addedSplits))
		}
		if news[0].TransferID.ID != q {
			t.Errorf("first line got %s, want its own id %s", news[0].TransferID.ID, q)
		}
		if news[1].TransferID.ID == q {
			t.Errorf("second line kept %s, which the first line holds", q)
		}
	})

	t.Run("a restore with no old lines keeps the ids it names", func(t *testing.T) {
		news := []*Split{planLine(b, someID(x), "-10.00"), planLine(c, someID(y), "-20.00")}
		plan := planSplitReplacement(nil, news)

		if news[0].TransferID.ID != x || news[1].TransferID.ID != y || len(plan.addedSplits) != 2 {
			t.Errorf("restore got ids %s, %s and %d added lines; want %s, %s and 2",
				news[0].TransferID.ID, news[1].TransferID.ID, len(plan.addedSplits), x, y)
		}
	})
}
