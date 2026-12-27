package transaction

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/alpacahq/alpacadecimal"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/types"
)

// TestReplaceSplits_LineKindChanges_Property edits one split parent many times
// through ReplaceSplits, the only verb that changes a split set. Each edit is a
// random set of categorized lines, bank transfer lines and investment transfer
// lines. So a line changes from categorized to transfer and back, moves from one
// target to another (bank or investment), and changes its amount and category.
//
// Half of the edits are sent as the TUI split dialog sends them (no
// transfer_id). The other half give some transfer lines a transfer_id, as a
// caller that edits the stored lines in place sends them: the id of a stored
// line, whatever its target, the id of an earlier line of the same edit, or a
// new id.
//
// UpdateSplit, the old per-line verb, lost the counterpart when a line changed
// kind (CRIT-11), and ReplaceSplits kept the old counterpart of a line that
// moved to a new target with its transfer_id (CRIT-12). This test checks that
// ReplaceSplits keeps the ledger whole after every edit:
//   - the stored lines are the lines sent;
//   - no two lines share a transfer_id;
//   - each transfer line has exactly one counterpart, in its target, for the
//     negated amount (and, on a bank target, with the line's category);
//   - no target holds a counterpart that no line owns;
//   - a target that has one line before and after the edit keeps that line's
//     transfer_id, so an edit in place does not replace the counterpart.
func TestReplaceSplits_LineKindChanges_Property(t *testing.T) {
	seeds := uint64(12)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			runReplaceSplitsModel(t, seed)
		})
	}
}

// splitLineSpec is one line of a generated split set. target is unset on a
// categorized line; category is types.NilID on a transfer line without one.
type splitLineSpec struct {
	target   types.NullableID
	category types.ID
	amount   types.Money
}

func (l splitLineSpec) key() string {
	return fmt.Sprintf("%v|%s|%s", l.target, l.category, l.amount)
}

func (l splitLineSpec) split(parentID types.ID) *Split {
	return &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     parentID,
		CategoryID:        l.category,
		Amount:            l.amount,
		TransferAccountID: l.target,
	}
}

// carryTransferIDs gives some transfer lines of splits a transfer_id, as a
// caller that edits the stored lines in place sends them: most get the id of a
// random stored line (whatever its target), some the id that an earlier line of
// this edit got, and the rest a new id.
func carryTransferIDs(rng *rand.Rand, stored, splits []*Split) {
	var storedIDs, given []types.NullableID
	for _, s := range stored {
		if s.TransferID.Valid {
			storedIDs = append(storedIDs, s.TransferID)
		}
	}
	for _, s := range splits {
		if !s.TransferAccountID.Valid || rng.IntN(4) == 0 {
			continue
		}
		switch r := rng.IntN(6); {
		case r < 4 && len(storedIDs) > 0:
			s.TransferID = storedIDs[rng.IntN(len(storedIDs))]
		case r == 4 && len(given) > 0:
			s.TransferID = given[rng.IntN(len(given))]
		default:
			s.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
		}
		given = append(given, s.TransferID)
	}
}

func runReplaceSplitsModel(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x6372697431310a))
	svc, accountRepo, adapter, categoryRepo := createTestServiceWithAdapter(t)

	checking := createTestAccount(t, accountRepo, "Checking")
	bankTargets := []types.ID{
		createTestAccount(t, accountRepo, "Savings").ID,
		createTestAccount(t, accountRepo, "Vacation").ID,
	}
	invTargets := []types.ID{
		createTestAccountOfType(t, accountRepo, "Rollover IRA", account.TypeInvestment).ID,
		createTestAccountOfType(t, accountRepo, "HSA Invest", account.TypeHSAInvestment).ID,
	}
	var categories []types.ID
	for _, name := range []string{"Food", "Rent", "Bills"} {
		c := category.NewCategory(name, category.TypeExpense)
		if err := categoryRepo.Create(t.Context(), c); err != nil {
			t.Fatalf("create category %s: %v", name, err)
		}
		categories = append(categories, c.ID)
	}
	isInv := map[types.ID]bool{invTargets[0]: true, invTargets[1]: true}

	parentAmount := types.MustNewMoney("-300.00")
	cents := func(c int64) types.Money { return types.NewMoneyFromDecimal(alpacadecimal.New(c, -2)) }

	// genLines makes 1 to 4 lines that sum to the parent amount. A transfer
	// line has a category half of the time.
	genLines := func() []splitLineSpec {
		for {
			n := 1 + rng.IntN(4)
			lines := make([]splitLineSpec, n)
			sum := types.ZeroMoney
			for i := range lines {
				var l splitLineSpec
				switch rng.IntN(3) {
				case 0:
					l.category = categories[rng.IntN(len(categories))]
				case 1:
					l.target = types.NullableID{ID: bankTargets[rng.IntN(len(bankTargets))], Valid: true}
				default:
					l.target = types.NullableID{ID: invTargets[rng.IntN(len(invTargets))], Valid: true}
				}
				if l.target.Valid && rng.IntN(2) == 0 {
					l.category = categories[rng.IntN(len(categories))]
				}
				if i < n-1 {
					c := 1 + rng.Int64N(20_000)
					if rng.IntN(3) == 0 {
						c = -c
					}
					l.amount = cents(-c)
					sum = sum.Add(l.amount)
				} else {
					l.amount = parentAmount.Sub(sum)
				}
				lines[i] = l
			}
			if !lines[n-1].amount.IsZero() {
				return lines
			}
		}
	}

	// soleLineTransferIDs maps each target that has exactly one line to that
	// line's transfer_id.
	soleLineTransferIDs := func(stored []*Split) map[types.ID]types.ID {
		count := map[types.ID]int{}
		ids := map[types.ID]types.ID{}
		for _, s := range stored {
			if s.TransferAccountID.Valid {
				count[s.TransferAccountID.ID]++
				ids[s.TransferAccountID.ID] = s.TransferID.ID
			}
		}
		for target, n := range count {
			if n != 1 {
				delete(ids, target)
			}
		}
		return ids
	}

	check := func(step int, parentID types.ID, sent []splitLineSpec, before map[types.ID]types.ID) {
		t.Helper()
		desc := fmt.Sprintf("seed %d step %d", seed, step)

		stored, err := svc.GetSplits(t.Context(), parentID)
		if err != nil {
			t.Fatalf("%s: GetSplits: %v", desc, err)
		}

		// The stored lines are the lines sent.
		var want, got []string
		for _, l := range sent {
			want = append(want, l.key())
		}
		for _, s := range stored {
			got = append(got, splitLineSpec{target: s.TransferAccountID, category: s.CategoryID, amount: s.Amount}.key())
		}
		slices.Sort(want)
		slices.Sort(got)
		if !slices.Equal(want, got) {
			t.Fatalf("%s: stored lines\n  %v\nwant\n  %v", desc, got, want)
		}

		// Each transfer line has exactly one counterpart in its target.
		linesPerTarget := map[types.ID]int{}
		lineTransferIDs := map[types.ID]bool{}
		for _, s := range stored {
			if !s.TransferAccountID.Valid {
				continue
			}
			target := s.TransferAccountID.ID
			linesPerTarget[target]++
			if !s.TransferID.Valid {
				t.Fatalf("%s: transfer line to %s has no transfer_id", desc, target)
			}
			if lineTransferIDs[s.TransferID.ID] {
				t.Fatalf("%s: two lines share transfer_id %s", desc, s.TransferID.ID)
			}
			lineTransferIDs[s.TransferID.ID] = true
			bankRows, err := svc.txnRepo.ListByTransferID(t.Context(), s.TransferID.ID)
			if err != nil {
				t.Fatalf("%s: ListByTransferID: %v", desc, err)
			}
			var invRows []*fakeInvRow
			for _, r := range adapter.rows {
				if r.transferID == s.TransferID.ID {
					invRows = append(invRows, r)
				}
			}
			if isInv[target] {
				if len(bankRows) != 0 || len(invRows) != 1 {
					t.Fatalf("%s: investment line to %s has %d bank and %d investment counterparts, want 0 and 1",
						desc, target, len(bankRows), len(invRows))
				}
				r := invRows[0]
				if r.invAcctID != target || r.otherAcctID != checking.ID || !r.amount.Equal(s.Amount.Neg()) {
					t.Fatalf("%s: investment counterpart %+v, want account %s, other %s, amount %s",
						desc, r, target, checking.ID, s.Amount.Neg())
				}
				continue
			}
			if len(bankRows) != 1 || len(invRows) != 0 {
				t.Fatalf("%s: bank line to %s has %d bank and %d investment counterparts, want 1 and 0",
					desc, target, len(bankRows), len(invRows))
			}
			cp := bankRows[0]
			if cp.AccountID != target || !cp.Amount.Equal(s.Amount.Neg()) ||
				cp.TransferAccountID != (types.NullableID{ID: checking.ID, Valid: true}) ||
				cp.CategoryID != s.NullableCategoryID() {
				t.Fatalf("%s: bank counterpart account %s amount %s other %v category %v; want %s, %s, %s, %v",
					desc, cp.AccountID, cp.Amount, cp.TransferAccountID, cp.CategoryID,
					target, s.Amount.Neg(), checking.ID, s.NullableCategoryID())
			}
		}

		// No target holds a counterpart that no line owns.
		for _, target := range bankTargets {
			txns, err := svc.ListByAccount(t.Context(), target)
			if err != nil {
				t.Fatalf("%s: ListByAccount: %v", desc, err)
			}
			if len(txns) != linesPerTarget[target] {
				t.Fatalf("%s: bank target %s holds %d rows, want %d (one per line)",
					desc, target, len(txns), linesPerTarget[target])
			}
		}
		for _, r := range adapter.rows {
			if !lineTransferIDs[r.transferID] {
				t.Fatalf("%s: orphan investment counterpart %+v", desc, r)
			}
		}
		if n := len(adapter.rows); n != linesPerTarget[invTargets[0]]+linesPerTarget[invTargets[1]] {
			t.Fatalf("%s: %d investment counterparts, want one per investment line", desc, n)
		}

		// A target with one line before and after keeps that line's transfer_id.
		after := soleLineTransferIDs(stored)
		for target, id := range before {
			if afterID, ok := after[target]; ok && afterID != id {
				t.Fatalf("%s: the line to %s got a new transfer_id (%s -> %s); its counterpart was replaced",
					desc, target, id, afterID)
			}
		}
	}

	lines := genLines()
	parent := NewTransaction(checking.ID, types.Today(), parentAmount)
	splits := make([]*Split, len(lines))
	for i, l := range lines {
		splits[i] = l.split(parent.ID)
	}
	if err := svc.CreateWithSplits(t.Context(), parent, splits); err != nil {
		t.Fatalf("seed %d: CreateWithSplits: %v", seed, err)
	}
	check(0, parent.ID, lines, nil)

	for step := 1; step <= 10; step++ {
		old, err := svc.GetSplits(t.Context(), parent.ID)
		if err != nil {
			t.Fatalf("seed %d step %d: GetSplits: %v", seed, step, err)
		}
		before := soleLineTransferIDs(old)

		lines = genLines()
		splits = make([]*Split, len(lines))
		for i, l := range lines {
			splits[i] = l.split(parent.ID)
		}
		if rng.IntN(2) == 0 {
			carryTransferIDs(rng, old, splits)
		}
		if err := svc.ReplaceSplits(t.Context(), parent.ID, splits); err != nil {
			t.Fatalf("seed %d step %d: ReplaceSplits(%v): %v", seed, step, lines, err)
		}
		check(step, parent.ID, lines, before)
	}
}
