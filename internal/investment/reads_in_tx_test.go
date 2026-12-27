package investment

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// ARCH-04: the writes of this package read what decides them before their
// transaction, so a write that ran between the two was not seen.

// A share row written while enable-lots runs must go to the lots that it
// makes. The read before the transaction still showed an account with an
// average cost: a sell wrote no junction, and a buy opened no lot.
func TestShareWrites_SeeLotsEnabledMeanwhile(t *testing.T) {
	t.Parallel()
	jun := basisDay(time.June, 3)
	q, p := types.MustNewQuantity("4"), types.MustNewMoney("30.00")
	for _, tc := range []struct {
		name  string
		write func(f basisFixture, a, b types.ID) error
		// lots and junctions that the account has after the write
		lots, junctions int
	}{
		{"buy", func(f basisFixture, a, _ types.ID) error {
			_, err := f.env.svc.Buy(t.Context(), a, f.sec, jun, q, nil, &p, types.ZeroMoney, "")
			return err
		}, 2, 0},
		{"reinvest", func(f basisFixture, a, _ types.ID) error {
			_, err := f.env.svc.ReinvestDividend(t.Context(), a, f.sec, jun, q, nil, &p, "")
			return err
		}, 2, 0},
		{"sell", func(f basisFixture, a, _ types.ID) error {
			_, err := f.env.svc.Sell(t.Context(), a, f.sec, jun, q, nil, &p, types.ZeroMoney, "", nil)
			return err
		}, 1, 1},
		{"fee liquidation", func(f basisFixture, a, _ types.ID) error {
			_, err := f.env.svc.FeeLiquidation(t.Context(), a, f.sec, jun, q, nil, &p, types.ZeroMoney, "", nil)
			return err
		}, 1, 1},
		{"share transfer", func(f basisFixture, a, b types.ID) error {
			_, err := f.env.svc.TransferShares(t.Context(), a, b, f.sec, jun, q, "", nil)
			return err
		}, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBasisFixture(t, "RITX")
			a := createInvAccount(t, f.env.accountRepo, "Account")
			b := createInvAccount(t, f.env.accountRepo, "Other")
			f.buy(t, a, basisDay(time.January, 2), "10", "20.00")
			if err := dbtest.RunBehindOpenTx(t, f.env.db, func(tx db.Queryer) error {
				_, err := f.env.svc.InTx(tx).EnableLots(t.Context(), a.ID, LotMethodFIFO, true)
				return err
			}, func() error { return tc.write(f, a.ID, b.ID) }); err != nil {
				t.Fatalf("the write: error = %v", err)
			}
			lots, err := f.env.lotRepo.ListAllByAccount(t.Context(), a.ID)
			if err != nil {
				t.Fatal(err)
			}
			junctions, err := f.env.transactionLotRepo.CountByAccount(t.Context(), a.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(lots) != tc.lots || junctions != tc.junctions {
				t.Errorf("the account has %d lots and %d junctions, want %d and %d", len(lots), junctions, tc.lots, tc.junctions)
			}
		})
	}
}

// A share transfer, new or edited, uses the lots that enable-lots makes
// meanwhile, on each side.
func TestShareTransfers_SeeLotsEnabledMeanwhile(t *testing.T) {
	t.Parallel()
	mar, two, three := basisDay(time.March, 1), types.MustNewQuantity("2"), types.MustNewQuantity("3")
	for _, tc := range []struct {
		name         string
		edit, source bool // edits the transfer; enable-lots runs on the source
	}{
		{"new, receiving side", false, false},
		{"edit, sending side", true, true},
		{"edit, receiving side", true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newBasisFixture(t, "RITE")
			a := createInvAccount(t, f.env.accountRepo, "Account")
			b := createInvAccount(t, f.env.accountRepo, "Other")
			f.buy(t, a, basisDay(time.January, 2), "10", "20.00")
			old := f.transfer(t, a, b, mar, "2")
			enabled := b
			if tc.source {
				enabled = a
			}
			var res *ShareTransferResult
			if err := dbtest.RunBehindOpenTx(t, f.env.db, func(tx db.Queryer) error {
				_, err := f.env.svc.InTx(tx).EnableLots(t.Context(), enabled.ID, LotMethodFIFO, true)
				return err
			}, func() error {
				var err error
				if tc.edit {
					res, err = f.env.editSvc.UpdateTransferShares(t.Context(), old.SourceTransaction.ID, a.ID, b.ID, mar, f.sec, three, "", nil)
				} else {
					res, err = f.env.svc.TransferShares(t.Context(), a.ID, b.ID, f.sec, mar, two, "", nil)
				}
				return err
			}); err != nil {
				t.Fatalf("the transfer: error = %v", err)
			}
			if tc.source {
				lots, err := f.env.transactionLotRepo.GetByTransaction(t.Context(), res.SourceTransaction.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(lots) != 1 || !lots[0].Shares.Equal(three) {
					t.Errorf("the transfer took %+v from the lots, want 3 shares of one", lots)
				}
				return
			}
			shares := "2"
			if tc.edit {
				shares = "3"
			}
			f.wantOpenedLot(t, res.DestinationTransaction.ID, mar, shares, shares, "20", false)
		})
	}
}

// outsideTx reports each statement of a repository that no transaction binds.
type outsideTx struct {
	t *testing.T
	db.Queryer
}

func (q outsideTx) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.t.Errorf("read outside the transaction: %s", query)
	return q.Queryer.QueryContext(ctx, query, args...)
}

func (q outsideTx) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	q.t.Errorf("read outside the transaction: %s", query)
	return q.Queryer.QueryRowContext(ctx, query, args...)
}

// The lots and the positions decide the cost and the shares of a row, so each
// write reads them in its transaction only. The heal before the write waits
// for the writer lock, so a write behind an open transaction cannot show a
// read between the two.
func TestShareWrites_ReadLotsAndPositionsInTheirTransaction(t *testing.T) {
	t.Parallel()
	for _, trackLots := range []bool{true, false} {
		t.Run(fmt.Sprintf("track lots=%t", trackLots), func(t *testing.T) {
			t.Parallel()
			f := newBasisFixture(t, "RITL")
			create := createInvAccount
			if trackLots {
				create = createLotTrackingAccount
			}
			a := create(t, f.env.accountRepo, "Account").ID
			b := create(t, f.env.accountRepo, "Other").ID
			svc := *f.env.svc
			svc.lotRepo = svc.lotRepo.WithTx(outsideTx{t, f.env.db.Conn()})
			svc.positionRepo = svc.positionRepo.WithTx(outsideTx{t, f.env.db.Conn()})
			edit := NewEditService(&svc)
			jan, jun := basisDay(time.January, 2), basisDay(time.June, 3)
			ten, two, p := types.MustNewQuantity("10"), types.MustNewQuantity("2"), types.MustNewMoney("20.00")

			buy, err := svc.Buy(t.Context(), a, f.sec, jan, ten, nil, &p, types.ZeroMoney, "")
			if err != nil {
				t.Fatalf("Buy() error = %v", err)
			}
			if _, err := svc.ReinvestDividend(t.Context(), a, f.sec, jan, two, nil, &p, ""); err != nil {
				t.Fatalf("ReinvestDividend() error = %v", err)
			}
			if _, err := svc.Sell(t.Context(), a, f.sec, jun, two, nil, &p, types.ZeroMoney, "", nil); err != nil {
				t.Fatalf("Sell() error = %v", err)
			}
			if _, err := svc.FeeLiquidation(t.Context(), a, f.sec, jun, two, nil, &p, types.ZeroMoney, "", nil); err != nil {
				t.Fatalf("FeeLiquidation() error = %v", err)
			}
			res, err := svc.TransferShares(t.Context(), a, b, f.sec, jun, two, "", nil)
			if err != nil {
				t.Fatalf("TransferShares() error = %v", err)
			}
			if _, err := edit.UpdateBuy(t.Context(), buy.ID, a, f.sec, jan, types.MustNewQuantity("11"), nil, &p, types.ZeroMoney, ""); err != nil {
				t.Fatalf("UpdateBuy() error = %v", err)
			}
			res, err = edit.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a, b, jun, f.sec, types.MustNewQuantity("3"), "", nil)
			if err != nil {
				t.Fatalf("UpdateTransferShares() error = %v", err)
			}
			if err := svc.DeleteTransaction(t.Context(), res.SourceTransaction.ID); err != nil {
				t.Fatalf("DeleteTransaction() error = %v", err)
			}
		})
	}
}

// A cash row is refused when its account is closed meanwhile.
func TestDeposit_SeesAnAccountClosedMeanwhile(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	a := createInvAccount(t, env.accountRepo, "Account")
	err := dbtest.RunBehindOpenTx(t, env.db, func(tx db.Queryer) error {
		closed := *a
		closed.Close(basisDay(time.February, 1))
		return env.accountRepo.WithTx(tx).Update(t.Context(), &closed)
	}, func() error {
		_, err := env.svc.Deposit(t.Context(), a.ID, basisDay(time.January, 2), types.MustNewMoney("5"), "")
		return err
	})
	if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
		t.Fatalf("Deposit() error = %v (%T), want an AccountClosedError", err, err)
	}
}

// A delete and an edit are refused when their row is reconciled meanwhile, and
// an edit keeps a status that the row got meanwhile.
func TestRowChanges_SeeAStatusSetMeanwhile(t *testing.T) {
	t.Parallel()
	setup := func(t *testing.T) (basisFixture, *account.Account, *account.Account, *Transaction, *ShareTransferResult) {
		t.Helper()
		f := newBasisFixture(t, "RITS")
		a := createLotTrackingAccount(t, f.env.accountRepo, "Account")
		b := createLotTrackingAccount(t, f.env.accountRepo, "Other")
		buy := f.buy(t, a, basisDay(time.January, 2), "10", "20.00")
		return f, a, b, buy, f.transfer(t, a, b, basisDay(time.March, 1), "4")
	}
	behind := func(t *testing.T, f basisFixture, row types.ID, status TransactionStatus, op func() error) error {
		t.Helper()
		return dbtest.RunBehindOpenTx(t, f.env.db, func(tx db.Queryer) error {
			return f.env.invRepo.WithTx(tx).UpdateStatus(t.Context(), row, status)
		}, op)
	}
	wantReconciled := func(t *testing.T, err error) {
		t.Helper()
		if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
			t.Fatalf("error = %v (%T), want a ReconciledRowError", err, err)
		}
	}

	t.Run("delete", func(t *testing.T) {
		t.Parallel()
		f, _, _, _, res := setup(t)
		wantReconciled(t, behind(t, f, res.SourceTransaction.ID, TransactionStatusReconciled, func() error {
			return f.env.svc.DeleteTransaction(t.Context(), res.SourceTransaction.ID)
		}))
	})
	t.Run("edit of a buy", func(t *testing.T) {
		t.Parallel()
		f, a, _, buy, _ := setup(t)
		wantReconciled(t, behind(t, f, buy.ID, TransactionStatusReconciled, func() error {
			_, err := f.editBuy(buy.ID, a, buy.Date, "11", "20.00")
			return err
		}))
	})
	for _, tc := range []struct {
		status   TransactionStatus
		receiver bool
	}{
		{TransactionStatusReconciled, false},
		{TransactionStatusCleared, false},
		{TransactionStatusReconciled, true},
		{TransactionStatusCleared, true},
	} {
		t.Run(fmt.Sprintf("edit of a transfer, %s, receiving leg=%t", tc.status, tc.receiver), func(t *testing.T) {
			t.Parallel()
			f, a, b, _, res := setup(t)
			leg := func(r *ShareTransferResult) *Transaction {
				if tc.receiver {
					return r.DestinationTransaction
				}
				return r.SourceTransaction
			}
			var edited *ShareTransferResult
			err := behind(t, f, leg(res).ID, tc.status, func() error {
				var err error
				edited, err = f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, b.ID, basisDay(time.March, 1), f.sec, types.MustNewQuantity("5"), "", nil)
				return err
			})
			if tc.status == TransactionStatusReconciled {
				wantReconciled(t, err)
				return
			}
			if err != nil {
				t.Fatalf("UpdateTransferShares() error = %v", err)
			}
			if got := wantStored(t, f.env, leg(edited)).Status; got != tc.status {
				t.Errorf("the edited leg is %s, want %s", got, tc.status)
			}
		})
	}
}

// A lot that is sold against meanwhile cannot be split alone.
func TestSplitLot_SeesASaleMeanwhile(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "RITP")
	a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
	f.split(t, basisDay(time.January, 1))
	buy := f.buy(t, a, basisDay(time.January, 2), "10", "20.00")
	lot, err := f.env.lotRepo.GetBySourceTransaction(t.Context(), buy.ID)
	if err != nil {
		t.Fatal(err)
	}
	err = dbtest.RunBehindOpenTx(t, f.env.db, func(tx db.Queryer) error {
		p := types.MustNewMoney("30.00")
		_, err := f.env.svc.InTx(tx).Sell(t.Context(), a.ID, f.sec, basisDay(time.June, 3), types.MustNewQuantity("4"), nil, &p, types.ZeroMoney, "", nil)
		return err
	}, func() error {
		_, err := newCASvc(f.env).SplitLot(t.Context(), lot.ID, SplitParams{Numerator: 2, Denominator: 1})
		return err
	})
	if err == nil {
		t.Fatal("SplitLot() split a lot that was sold against")
	}
	f.wantOpenedLot(t, buy.ID, buy.Date, "6", "10", "20", false)
}

// A merger and a spin-off are refused when their target is deleted meanwhile.
func TestActions_SeeASecurityDeletedMeanwhile(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"merger", "spin-off"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newBasisFixture(t, "RITM")
			target := createSec(t, f.env.secRepo, "RITN").ID
			date, ca := basisDay(time.June, 3), newCASvc(f.env)
			err := dbtest.RunBehindOpenTx(t, f.env.db, func(tx db.Queryer) error {
				return f.env.secRepo.WithTx(tx).Delete(t.Context(), target)
			}, func() error {
				if name == "merger" {
					_, err := ca.Merger(t.Context(), f.sec, target, date, MergerParams{ExchangeRatio: paramDec("1")})
					return err
				}
				_, err := ca.SpinOff(t.Context(), f.sec, target, date, SpinOffParams{ParentAllocationPct: 80, ShareRatio: 1}, types.MustNewMoney("5"))
				return err
			})
			if err == nil {
				t.Fatal("the action was recorded for a security that is not on file")
			}
		})
	}
}
