package investment

import (
	"errors"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// TestLedgerState_CloseInACallersTransaction pins that account.Service.Close
// on a copy bound to a caller's transaction reads the investment ledger in
// that transaction. It read the ledger on the connection, so it did not see
// the rows that the caller had written in the transaction: it closed an
// account with a deposit of the same transaction, and refused one whose cash
// a withdrawal of the same transaction had taken to zero (PR #241 review).
func TestLedgerState_CloseInACallersTransaction(t *testing.T) {
	t.Parallel()
	date := types.NewDate(2024, time.February, 1)
	cases := []struct {
		name      string
		committed string // cash deposited before the transaction; "" for none
		inTx      func(svc *Service, id types.ID) error
		wantClose bool
	}{
		{"a deposit in the transaction keeps it open", "", func(svc *Service, id types.ID) error {
			_, err := svc.Deposit(t.Context(), id, date, types.MustNewMoney("40.00"), "same-transaction deposit")
			return err
		}, false},
		{"a withdrawal of all cash in the transaction lets it close", "40.00", func(svc *Service, id types.ID) error {
			_, err := svc.Withdrawal(t.Context(), id, date, types.MustNewMoney("40.00"), "same-transaction withdrawal")
			return err
		}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			env := createFullTestService(t)
			acct := account.NewAccount("Maple Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 10))
			if err := env.accountRepo.Create(t.Context(), acct); err != nil {
				t.Fatal(err)
			}
			if tc.committed != "" {
				if _, err := env.svc.Deposit(t.Context(), acct.ID, date, types.MustNewMoney(tc.committed), "opening deposit"); err != nil {
					t.Fatal(err)
				}
			}
			accounts := account.NewService(env.accountRepo, env.db, account.WithInvestmentLedger(env.valSvc))

			var closeErr error
			err := env.db.WithTx(t.Context(), func(tx db.Queryer) error {
				if err := tc.inTx(env.svc.InTx(tx), acct.ID); err != nil {
					return err
				}
				closeErr = accounts.InTx(tx).Close(t.Context(), acct.ID, types.Today())
				return nil
			})
			if err != nil {
				t.Fatalf("transaction: %v", err)
			}

			got, err := env.accountRepo.GetByID(t.Context(), acct.ID)
			if err != nil {
				t.Fatal(err)
			}
			if tc.wantClose {
				if closeErr != nil || got.Active {
					t.Fatalf("Close error = %v, active = %v; want the account closed", closeErr, got.Active)
				}
				return
			}
			if _, ok := errors.AsType[*account.HasBalanceError](closeErr); !ok {
				t.Fatalf("Close error = %v (%T), want HasBalanceError", closeErr, closeErr)
			}
			if !got.Active {
				t.Error("the account was closed with cash in it")
			}
		})
	}
}
