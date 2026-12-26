package account

import (
	"reflect"
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// TestRepository_ReadOnce compares each answer of a ReadOnce copy with the one
// of the repository, for accounts that are on file and that are not. The copy
// must then keep its answers when the file changes, and WithTx must not.
func TestRepository_ReadOnce(t *testing.T) {
	database := createTestDB(t)
	repo := NewRepository(database)
	opened := types.NewDate(2024, 1, 1)
	for _, name := range []string{"Checking", "checking", " Checking", "Brokerage"} {
		if err := repo.Create(NewAccount(name, TypeChecking, "USD", types.ZeroMoney, opened)); err != nil {
			t.Fatal(err)
		}
	}
	closed := NewAccount("Closed", TypeSavings, "EUR", types.MustNewMoney("12.34"), opened)
	closed.Active = false
	if err := repo.Create(closed); err != nil {
		t.Fatal(err)
	}

	once := repo.ReadOnce()
	same := func(what string, got, want *Account, gotErr, wantErr error) {
		t.Helper()
		if !reflect.DeepEqual(got, want) || !reflect.DeepEqual(gotErr, wantErr) {
			t.Errorf("%s: ReadOnce gives %+v, %v; the repository gives %+v, %v", what, got, gotErr, want, wantErr)
		}
	}
	ids := []types.ID{types.NilID, types.NewID()}
	for _, name := range []string{"Checking", "checking", " Checking", "Brokerage", "Closed", "", "Nowhere"} {
		want, wantErr := repo.GetByName(name)
		got, gotErr := once.GetByName(name)
		same("name "+name, got, want, gotErr, wantErr)
		if want != nil {
			ids = append(ids, want.ID)
		}
	}
	for _, id := range ids {
		want, wantErr := repo.GetByID(id)
		got, gotErr := once.GetByID(id)
		same("ID "+id.String(), got, want, gotErr, wantErr)
	}

	// A caller that changes its account does not change the next answer.
	mine, err := once.GetByID(closed.ID)
	if err != nil {
		t.Fatal(err)
	}
	mine.Name = "Changed"
	if again, _ := once.GetByID(closed.ID); again.Name != "Closed" {
		t.Errorf("a caller changed the account of the list: %q", again.Name)
	}

	added := NewAccount("Added", TypeSavings, "USD", types.ZeroMoney, opened)
	if err := repo.Create(added); err != nil {
		t.Fatal(err)
	}
	if _, err := once.GetByID(added.ID); err == nil {
		t.Error("the ReadOnce copy read the accounts a second time")
	}
	if _, err := once.WithTx(database.Conn()).GetByID(added.ID); err != nil {
		t.Errorf("WithTx of a ReadOnce copy must read the database: %v", err)
	}
	if _, err := repo.ReadOnce().GetByID(added.ID); err != nil {
		t.Errorf("a new ReadOnce copy must read again: %v", err)
	}
}
