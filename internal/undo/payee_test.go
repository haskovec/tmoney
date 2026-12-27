package undo_test

import (
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// The undo and redo of sets and clears work on a payee that a transaction
// refers to, in each order.
func TestSetPayeeDefaultCategoryCommand_UndoRedo(t *testing.T) {
	t.Parallel()
	env := createScheduledTestEnv(t)
	svc := payee.NewService(env.payeeRepo, env.database)
	garden := category.NewCategory("Garden", category.TypeExpense)
	books := category.NewCategory("Books", category.TypeExpense)
	for _, c := range []*category.Category{garden, books} {
		if err := env.categoryRepo.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	p, _, err := svc.GetOrCreate(t.Context(), "Corner Market")
	if err != nil {
		t.Fatal(err)
	}
	acct := createScheduledTestAccount(t, env.accountRepo, "Contoso Checking")
	row := transaction.NewTransaction(acct.ID, types.Today(), types.MustNewMoney("-4"))
	row.PayeeID = types.NullableID{ID: p.ID, Valid: true}
	if err := env.txnSvc.Create(t.Context(), row); err != nil {
		t.Fatal(err)
	}

	states := []types.NullableID{{}, {ID: garden.ID, Valid: true}, {ID: books.ID, Valid: true}, {}}
	check := func(when string, want types.NullableID) {
		t.Helper()
		got, err := svc.GetByID(t.Context(), p.ID)
		if err != nil {
			t.Fatal(err)
		}
		if got.DefaultCategoryID != want {
			t.Errorf("%s: default = %v, want %v", when, got.DefaultCategoryID, want)
		}
	}
	m := undo.NewManager()
	for _, s := range states[1:] {
		if err := m.Execute(t.Context(), undo.NewSetPayeeDefaultCategoryCommand(svc, p.ID, s)); err != nil {
			t.Fatal(err)
		}
		check("execute", s)
	}
	for i := len(states) - 2; i >= 0; i-- {
		if _, err := m.Undo(t.Context()); err != nil {
			t.Fatal(err)
		}
		check("undo", states[i])
	}
	for _, s := range states[1:] {
		if _, err := m.Redo(t.Context()); err != nil {
			t.Fatal(err)
		}
		check("redo", s)
	}
}
