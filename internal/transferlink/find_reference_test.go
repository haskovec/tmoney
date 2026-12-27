package transferlink

import (
	"fmt"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// referenceCandidates is the rule of FindUnlinked in its simplest form: it
// counts the splits of each row on its own and compares every pair of rows.
func referenceCandidates(t *testing.T, env *linkTestEnv, maxDays int) (clean, ambiguous []*Candidate, scanned int) {
	t.Helper()
	txns, err := env.txnRepo.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	accounts, err := env.accountRepo.List(t.Context(), false)
	if err != nil {
		t.Fatal(err)
	}
	byID := make(map[types.ID]*account.Account)
	for _, a := range accounts {
		byID[a.ID] = a
	}
	var rows []*transaction.Transaction
	for _, txn := range txns {
		splits, err := env.splitRepo.CountByTransaction(t.Context(), txn.ID)
		if err != nil {
			t.Fatal(err)
		}
		a := byID[txn.AccountID]
		if splits > 0 || txn.IsVoid() || txn.IsTransfer() || txn.Amount.IsZero() ||
			a == nil || !a.Active || a.Type.IsInvestmentType() {
			continue
		}
		rows = append(rows, txn)
	}
	var all []*Candidate
	seen := make(map[types.ID]int)
	for _, from := range rows {
		for _, to := range rows {
			days := int(to.Date.Time().Sub(from.Date.Time()) / (24 * time.Hour))
			if days < 0 {
				days = -days
			}
			if !from.Amount.IsNegative() || !from.Amount.Add(to.Amount).IsZero() || days > maxDays ||
				from.AccountID == to.AccountID || byID[from.AccountID].Currency != byID[to.AccountID].Currency {
				continue
			}
			all = append(all, &Candidate{
				From: from, To: to, DateDiffDays: days,
				FromAccount: byID[from.AccountID].Name, ToAccount: byID[to.AccountID].Name,
			})
			seen[from.ID]++
			seen[to.ID]++
		}
	}
	for _, c := range all {
		if seen[c.From.ID] == 1 && seen[c.To.ID] == 1 {
			clean = append(clean, c)
		} else {
			ambiguous = append(ambiguous, c)
		}
	}
	sortCandidates(clean)
	sortCandidates(ambiguous)
	return clean, ambiguous, len(rows)
}

// TestFindUnlinked_Reference_Property gives random ledgers to FindUnlinked and
// to referenceCandidates, which must agree on every candidate, its group and
// its place. The amounts and dates come from small sets, so that rows collide:
// one amount in many rows, a pair at each edge of the date window, both rows in
// one account, and accounts in two currencies. Some rows are void, split or
// already linked, and one account is closed.
func TestFindUnlinked_Reference_Property(t *testing.T) {
	t.Parallel()
	for seed := range uint64(12) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			rng := rand.New(rand.NewPCG(seed, 0xa2c402))
			env := newLinkTestEnv(t)
			euro := account.NewAccount("Euro", account.TypeChecking, "EUR", types.ZeroMoney, types.NewDate(2000, time.January, 1))
			euro2 := account.NewAccount("Euro Savings", account.TypeSavings, "EUR", types.ZeroMoney, types.NewDate(2000, time.January, 1))
			for _, a := range []*account.Account{euro, euro2} {
				if err := env.accountRepo.Create(t.Context(), a); err != nil {
					t.Fatal(err)
				}
			}
			closed := env.newAccount(t, "Closed", account.TypeChecking)
			accounts := []*account.Account{env.checking, env.savings, euro, euro2, closed}
			food := env.newCategory(t, "Food")

			amounts := []string{"10", "10.0001", "25.5", "100", "0"}
			var rows []*transaction.Transaction
			for range 70 {
				amount := types.MustNewMoney(amounts[rng.IntN(len(amounts))])
				if rng.IntN(2) == 0 {
					amount = amount.Neg()
				}
				txn := transaction.NewTransaction(accounts[rng.IntN(len(accounts))].ID,
					types.NewDate(2024, time.February, 20).AddDays(rng.IntN(40)), amount)
				if err := env.txnRepo.Create(t.Context(), txn); err != nil {
					t.Fatal(err)
				}
				rows = append(rows, txn)
				switch rng.IntN(12) {
				case 0:
					if err := env.txnRepo.UpdateStatus(t.Context(), txn.ID, transaction.StatusVoid); err != nil {
						t.Fatal(err)
					}
				case 1:
					if err := env.splitRepo.Create(t.Context(), transaction.NewSplit(txn.ID, food.ID, amount)); err != nil {
						t.Fatal(err)
					}
				}
			}
			closed.Active = false
			if err := env.accountRepo.Update(t.Context(), closed); err != nil {
				t.Fatal(err)
			}

			for _, days := range []int{0, 1, DefaultMaxDateDiffDays, 1000} {
				clean, ambiguous, scanned := referenceCandidates(t, env, days)
				got, err := env.svc.FindUnlinked(t.Context(), days)
				if err != nil {
					t.Fatal(err)
				}
				if got.Scanned != scanned || scanned == 0 || scanned == len(rows) {
					t.Errorf("days=%d: Scanned = %d, want %d of %d rows", days, got.Scanned, scanned, len(rows))
				}
				requireSameCandidates(t, fmt.Sprintf("days=%d clean", days), got.Clean, clean)
				requireSameCandidates(t, fmt.Sprintf("days=%d ambiguous", days), got.Ambiguous, ambiguous)
				if days == 1000 && len(ambiguous) == 0 {
					t.Error("the ledger gave no candidate, so the test compares nothing")
				}
			}
		})
	}
}

func requireSameCandidates(t *testing.T, what string, got, want []*Candidate) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s: %d candidates, want %d", what, len(got), len(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.From.ID != w.From.ID || g.To.ID != w.To.ID || g.DateDiffDays != w.DateDiffDays ||
			g.FromAccount != w.FromAccount || g.ToAccount != w.ToAccount {
			t.Fatalf("%s: candidate %d = %s -> %s (%d days), want %s -> %s (%d days)", what, i,
				g.From.ID, g.To.ID, g.DateDiffDays, w.From.ID, w.To.ID, w.DateDiffDays)
		}
	}
}
