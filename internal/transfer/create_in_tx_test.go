package transfer

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// TestCreate_ReadsAndWritesInOneTransaction: Create refuses an account that
// another transaction closed while Create ran (ARCH-03). Its guards read the
// accounts before its transaction, so it wrote a leg in the closed account.
func TestCreate_ReadsAndWritesInOneTransaction(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	err := dbtest.RunBehindOpenTx(t, h.db, func(tx db.Queryer) error {
		repo := h.accountRepo.WithTx(tx)
		acct, err := repo.GetByID(t.Context(), h.savings.ID)
		if err != nil {
			return err
		}
		acct.Close(types.Today())
		return repo.Update(t.Context(), acct)
	}, func() error {
		_, err := h.svc.Create(t.Context(), Spec{
			FromAccountID: h.checking.ID, ToAccountID: h.savings.ID,
			Date: testDate(), Amount: types.MustNewMoney("25.00"),
		})
		return err
	})
	if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
		t.Fatalf("Create() = %v (%T), want *account.AccountClosedError", err, err)
	}
	for _, a := range []*account.Account{h.checking, h.savings} {
		rows, err := h.txnRepo.ListByAccount(t.Context(), a.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != 0 {
			t.Errorf("%s has %d rows after the refusal, want 0", a.Name, len(rows))
		}
	}
}
