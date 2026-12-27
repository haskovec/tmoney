package account

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

func newDeleteFixture(t *testing.T) (*db.DB, *Service, *Account) {
	t.Helper()
	database := createTestDB(t)
	svc := NewService(NewRepository(database), database)
	a := NewAccount("Maple Checking", TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 10))
	if err := svc.Create(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	return database, svc, a
}

// TestService_Delete_JoinsTheCallersTransaction: a bound copy deletes the
// account in the caller's transaction, so a rollback of it keeps the account.
func TestService_Delete_JoinsTheCallersTransaction(t *testing.T) {
	database, svc, a := newDeleteFixture(t)
	rollback := errors.New("fictional fault")
	for _, want := range []error{rollback, nil} {
		err := database.WithTx(t.Context(), func(tx db.Queryer) error {
			if err := svc.InTx(tx).Delete(t.Context(), a.ID); err != nil {
				return err
			}
			return want
		})
		if !errors.Is(err, want) {
			t.Fatalf("delete in a transaction = %v, want %v", err, want)
		}
		_, err = svc.GetByID(t.Context(), a.ID)
		if _, gone := errors.AsType[*dberrors.NotFoundError](err); gone != (want == nil) {
			t.Fatalf("GetByID after the transaction ended with %v = %v", want, err)
		}
	}
}

// TestService_Delete_InTxRefusesCompletedSessions: DuckDB cannot delete an
// account in the transaction that deleted its reconciliation sessions, so a
// bound copy refuses such an account before it writes. The caller's
// transaction is then still good. An unbound delete removes both.
func TestService_Delete_InTxRefusesCompletedSessions(t *testing.T) {
	database, svc, a := newDeleteFixture(t)
	if _, err := database.Conn().ExecContext(t.Context(), `INSERT INTO reconciliation_sessions
		(id, account_id, statement_date, statement_balance, status) VALUES (?, ?, ?, 0, 'completed')`,
		types.NewID(), a.ID, types.NewDate(2024, time.February, 1)); err != nil {
		t.Fatal(err)
	}

	if err := database.WithTx(t.Context(), func(tx db.Queryer) error {
		if err := svc.InTx(tx).Delete(t.Context(), a.ID); !errors.Is(err, errBoundDelete) {
			t.Errorf("Delete() on a bound copy = %v, want %v", err, errBoundDelete)
		}
		return nil
	}); err != nil {
		t.Fatalf("the refusal spoiled the caller's transaction: %v", err)
	}
	if n, err := svc.repo.CountCompletedSessions(t.Context(), a.ID); err != nil || n != 1 {
		t.Fatalf("CountCompletedSessions() = %d, %v; want 1", n, err)
	}
	if err := svc.Delete(t.Context(), a.ID); err != nil {
		t.Fatalf("Delete() = %v", err)
	}
	if n, err := svc.repo.CountCompletedSessions(t.Context(), a.ID); err != nil || n != 0 {
		t.Fatalf("CountCompletedSessions() after the delete = %d, %v; want 0", n, err)
	}
}

// TestService_Create_ReadsAndWritesInOneTransaction: the name check of Create
// sees an account that another transaction created while Create ran.
func TestService_Create_ReadsAndWritesInOneTransaction(t *testing.T) {
	database, svc, _ := newDeleteFixture(t)
	newAcct := func() *Account {
		return NewAccount("Birch Savings", TypeSavings, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 10))
	}
	err := dbtest.RunBehindOpenTx(t, database, func(tx db.Queryer) error {
		return svc.InTx(tx).Create(t.Context(), newAcct())
	}, func() error { return svc.Create(t.Context(), newAcct()) })
	if _, ok := errors.AsType[*dberrors.DuplicateError](err); !ok {
		t.Fatalf("Create() = %v (%T), want *dberrors.DuplicateError", err, err)
	}
}
