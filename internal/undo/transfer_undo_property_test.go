package undo_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestTransferCommands_UndoRedo_Property runs random stacks of the transfer
// commands (create, edit, delete, void, leg status) through a Manager, on
// transfers of the four shapes and on linked pairs, and then undoes and redoes
// the whole stack a random number of times. Each undo and each redo must give
// the ledger rows exactly as they were at that point of the stack, in every
// column but updated_at.
//
// MED-15: the redo of a create ran Create again, which minted a new
// transfer_id and new row IDs, so a command above it on the stack (an edit, a
// delete, a leg status change) did not find its transfer and stayed on the
// redo stack. The undo of a delete or of an edit wrote one date and one memo
// onto both legs, and the undo of a delete dropped the payee, the check number
// and the bank reference: a pair that was imported and then linked has its own
// on each leg. A leg dated before its account opened, which a link allows,
// made both undos fail.
func TestTransferCommands_UndoRedo_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(12)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runTransferUndoRedo(t, seed)
		})
	}
}

func runTransferUndoRedo(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x7472616e73666572))
	env := createScheduledTestEnv(t)
	g := transferCommandGen{t: t, rng: rng, env: env, f: newAutoPostFixture(t, env)}

	for range 1 + rng.IntN(3) {
		g.linkPair()
	}
	for round := range 4 {
		mgr := undo.NewManager()
		states := []string{transferTables(t, env.database)}
		var names []string
		// The first command of a round is a create, so each round has
		// commands that name a transfer that the stack made.
		for i := range 2 + rng.IntN(5) {
			name, cmd := "create", g.create()
			if i > 0 {
				name, cmd = g.next()
			}
			if err := mgr.Execute(t.Context(), cmd); err != nil {
				t.Fatalf("round %d, %s: Execute() error = %v", round, name, err)
			}
			names = append(names, name)
			states = append(states, transferTables(t, env.database))
		}
		for cycle := range 1 + rng.IntN(3) {
			for i := len(names); i > 0; i-- {
				when := fmt.Sprintf("round %d, cycle %d, undo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Undo(t.Context()); err != nil {
					t.Fatalf("%s: Undo() error = %v", when, err)
				}
				assertTransferTables(t, env.database, states[i-1], when)
			}
			for i := 1; i <= len(names); i++ {
				when := fmt.Sprintf("round %d, cycle %d, redo of %s (step %d of %v)", round, cycle, names[i-1], i, names)
				if _, err := mgr.Redo(t.Context()); err != nil {
					t.Fatalf("%s: Redo() error = %v", when, err)
				}
				assertTransferTables(t, env.database, states[i], when)
			}
		}
	}
}

// transferTables is ledgerTables with created_at: an undo that writes a leg
// back must not make it a newer row.
func transferTables(t *testing.T, database *db.DB) string {
	t.Helper()
	var b strings.Builder
	for _, table := range []string{"transactions", "investment_transactions"} {
		rows := tableRows(t, database, table, []string{"updated_at"})
		slices.Sort(rows)
		fmt.Fprintf(&b, "%s:\n  %s\n", table, strings.Join(rows, "\n  "))
	}
	return b.String()
}

func assertTransferTables(t *testing.T, database *db.DB, want, when string) {
	t.Helper()
	if got := transferTables(t, database); got != want {
		t.Fatalf("%s: the tables are not as expected\ngot:\n%s\nwant:\n%s", when, got, want)
	}
}

// transferCommandGen picks the next transfer command from the ledger as it is.
type transferCommandGen struct {
	t   *testing.T
	rng *rand.Rand
	env *scheduledTestEnv
	f   autoPostFixture
}

// linkPair links two bank rows as an import leaves them: each with its own
// date, memo, payee, check number and bank reference, or without. The row in
// the new account can be dated before that account opened.
func (g transferCommandGen) linkPair() {
	g.t.Helper()
	acct := account.NewAccount(fmt.Sprintf("Linked %s", types.NewID()), account.TypeSavings, "USD",
		types.ZeroMoney, types.Today().AddDays(-5))
	if err := g.env.accountRepo.Create(g.t.Context(), acct); err != nil {
		g.t.Fatalf("setup: create account: %v", err)
	}
	amount := randomOutflow(g.rng)
	repo := transaction.NewRepository(g.env.database)
	row := func(acctID types.ID, amount types.Money) types.ID {
		r := transaction.NewTransaction(acctID, types.Today().AddDays(-g.rng.IntN(12)), amount)
		if g.rng.IntN(4) > 0 {
			r.SetMemo(fmt.Sprintf("bank memo %d", g.rng.IntN(1000)))
		}
		if g.rng.IntN(4) > 0 {
			r.SetPayee(g.f.market)
		}
		if g.rng.IntN(2) == 0 {
			r.CheckNumber = types.NullableString{String: fmt.Sprint(g.rng.IntN(1000)), Valid: true}
		}
		if g.rng.IntN(4) > 0 {
			r.BankReferenceID = types.NullableString{String: r.ID.String(), Valid: true}
		}
		if err := repo.Create(g.t.Context(), r); err != nil {
			g.t.Fatalf("setup: create row to link: %v", err)
		}
		return r.ID
	}
	from, to := row(g.f.checking, amount), row(acct.ID, amount.Neg())
	if _, err := g.env.transferSvc.LinkExisting(g.t.Context(), from, to); err != nil {
		g.t.Fatalf("setup: LinkExisting: %v", err)
	}
}

func (g transferCommandGen) create() undo.Command {
	accts := []types.ID{g.f.checking, g.f.savings, g.f.brokerage, g.f.ira}
	i := g.rng.IntN(len(accts))
	j := (i + 1 + g.rng.IntN(len(accts)-1)) % len(accts)
	spec := transfer.Spec{
		FromAccountID: accts[i],
		ToAccountID:   accts[j],
		Date:          types.Today().AddDays(-g.rng.IntN(10)),
		Amount:        randomOutflow(g.rng).Neg(),
		Memo:          g.memo(),
	}
	if i < 2 || j < 2 { // one leg is on the register, which stores a category
		spec.CategoryID = g.category()
	}
	return undo.NewCreateTransferCommand(g.env.transferSvc, spec)
}

// next returns a random command that the ledger accepts now.
func (g transferCommandGen) next() (string, undo.Command) {
	live := g.live()
	if len(live) == 0 {
		return "create", g.create()
	}
	tr := pick(g.rng, live)
	svc := g.env.transferSvc
	switch g.rng.IntN(6) {
	case 0:
		return "create", g.create()
	case 1:
		return "delete", undo.NewDeleteTransferCommand(svc, tr.TransferID)
	case 2:
		if !tr.HasInvestmentLeg() {
			return "void", undo.NewVoidTransferCommand(svc, tr.TransferID)
		}
		fallthrough
	case 3:
		leg := pick(g.rng, []transfer.Leg{tr.From, tr.To})
		status := transaction.StatusCleared
		if leg.Status == status {
			status = transaction.StatusUncleared
		}
		return "leg status", undo.NewSetTransferLegStatusCommand(svc, leg.RowID, status)
	default:
		edit := transfer.Edit{
			Date:   types.Today().AddDays(-g.rng.IntN(5)),
			Amount: randomOutflow(g.rng).Neg(),
			Memo:   g.memo(),
		}
		if tr.Kind.StoresCategory() {
			edit.CategoryID = g.category()
		}
		return "edit", undo.NewEditTransferCommand(svc, tr.TransferID, edit)
	}
}

func (g transferCommandGen) memo() string {
	if g.rng.IntN(3) == 0 {
		return ""
	}
	return fmt.Sprintf("memo %d", g.rng.IntN(1000))
}

func (g transferCommandGen) category() types.NullableID {
	if g.rng.IntN(2) == 0 {
		return types.NullableID{}
	}
	return types.NullableID{ID: g.f.groceries, Valid: true}
}

// live returns the transfers that are not void.
func (g transferCommandGen) live() []*transfer.Transfer {
	t := g.t
	rows, err := g.env.database.Conn().QueryContext(g.t.Context(), `
		SELECT DISTINCT CAST(transfer_id AS VARCHAR) AS id FROM (
			SELECT transfer_id FROM transactions WHERE status <> 'void'
			UNION ALL SELECT transfer_id FROM investment_transactions
		) WHERE transfer_id IS NOT NULL ORDER BY id`)
	if err != nil {
		t.Fatalf("list transfers: %v", err)
	}
	var ids []types.ID
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatalf("scan: %v", err)
		}
		ids = append(ids, types.MustParseID(id))
	}
	if err := rows.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	var live []*transfer.Transfer
	for _, id := range ids {
		tr, err := g.env.transferSvc.Get(g.t.Context(), id)
		if err != nil {
			t.Fatalf("Get(%s): %v", id, err)
		}
		live = append(live, tr)
	}
	return live
}
