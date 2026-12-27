package investment

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/types"
)

// HIGH-18: an edit replaces a row with a new one. The new row lost the old
// row's cleared status, and an edit to a cash type deleted a buy or a sell
// without the reversal of its shares.

// rowValues are the values of a row that a test writes or edits to. A cash
// type takes shares × price as its amount.
type rowValues struct {
	typ           TransactionType
	date          types.Date
	shares, price string
	lots          []SellLotAllocation
}

func (v rowValues) amount() types.Money {
	return types.MustNewMoney(v.price).Mul(types.MustNewQuantity(v.shares).Decimal())
}

// rowTypes are the types that an edit of one row can write.
var rowTypes = []TransactionType{
	TransactionTypeBuy, TransactionTypeSell, TransactionTypeReinvestDividend, TransactionTypeFeeLiquidation,
	TransactionTypeDividend, TransactionTypeDeposit, TransactionTypeWithdrawal, TransactionTypeFee, TransactionTypeInterest,
}

func addRow(env *testServiceEnv, acct, sec types.ID, v rowValues) (*Transaction, error) {
	q, p, amount := types.MustNewQuantity(v.shares), types.MustNewMoney(v.price), v.amount()
	switch v.typ {
	case TransactionTypeBuy:
		return env.svc.Buy(context.Background(), acct, sec, v.date, q, nil, &p, types.ZeroMoney, "")
	case TransactionTypeSell:
		return env.svc.Sell(context.Background(), acct, sec, v.date, q, nil, &p, types.ZeroMoney, "", v.lots)
	case TransactionTypeReinvestDividend:
		return env.svc.ReinvestDividend(context.Background(), acct, sec, v.date, q, nil, &p, "")
	case TransactionTypeFeeLiquidation:
		return env.svc.FeeLiquidation(context.Background(), acct, sec, v.date, q, nil, &p, types.ZeroMoney, "", v.lots)
	case TransactionTypeDividend:
		return env.svc.Dividend(context.Background(), acct, sec, v.date, amount, "")
	case TransactionTypeDeposit:
		return env.svc.Deposit(context.Background(), acct, v.date, amount, "")
	case TransactionTypeWithdrawal:
		return env.svc.Withdrawal(context.Background(), acct, v.date, amount, "")
	case TransactionTypeFee:
		return env.svc.Fee(context.Background(), acct, v.date, amount, "")
	case TransactionTypeInterest:
		return env.svc.Interest(context.Background(), acct, v.date, amount, "")
	}
	return nil, fmt.Errorf("addRow: type %s", v.typ)
}

func editRow(env *testServiceEnv, old, acct, sec types.ID, v rowValues) (*Transaction, error) {
	q, p, amount := types.MustNewQuantity(v.shares), types.MustNewMoney(v.price), v.amount()
	switch v.typ {
	case TransactionTypeBuy:
		return env.editSvc.UpdateBuy(context.Background(), old, acct, sec, v.date, q, nil, &p, types.ZeroMoney, "edited")
	case TransactionTypeSell:
		return env.editSvc.UpdateSell(context.Background(), old, acct, sec, v.date, q, nil, &p, types.ZeroMoney, "edited", v.lots)
	case TransactionTypeReinvestDividend:
		return env.editSvc.UpdateReinvestDividend(context.Background(), old, acct, sec, v.date, q, nil, &p, "edited")
	case TransactionTypeFeeLiquidation:
		return env.editSvc.UpdateFeeLiquidation(context.Background(), old, acct, sec, v.date, q, nil, &p, types.ZeroMoney, "edited", v.lots)
	case TransactionTypeDividend:
		return env.editSvc.UpdateDividend(context.Background(), old, acct, sec, v.date, amount, "edited")
	case TransactionTypeDeposit:
		return env.editSvc.UpdateDeposit(context.Background(), old, acct, v.date, amount, "edited")
	case TransactionTypeWithdrawal:
		return env.editSvc.UpdateWithdrawal(context.Background(), old, acct, v.date, amount, "edited")
	case TransactionTypeFee:
		return env.editSvc.UpdateFee(context.Background(), old, acct, v.date, amount, "edited")
	case TransactionTypeInterest:
		return env.editSvc.UpdateInterest(context.Background(), old, acct, v.date, amount, "edited")
	}
	return nil, fmt.Errorf("editRow: type %s", v.typ)
}

func wantStored(t *testing.T, env *testServiceEnv, txn *Transaction) *Transaction {
	t.Helper()
	stored, err := env.invRepo.GetByID(t.Context(), txn.ID)
	if err != nil {
		t.Fatalf("GetByID() error = %v", err)
	}
	if stored.Status != txn.Status {
		t.Errorf("the edit returned status %s, the row has %s", txn.Status, stored.Status)
	}
	return stored
}

// An edit of a row keeps its status and, with the date, its place among the
// rows of the date.
func TestEdit_KeepsStatusAndPlace(t *testing.T) {
	t.Parallel()
	for _, typ := range rowTypes {
		t.Run(string(typ), func(t *testing.T) {
			f := newBasisFixture(t, "EDKS")
			a := createInvAccount(t, f.env.accountRepo, "Account")
			f.buy(t, a, basisDay(time.January, 2), "50", "10.00")
			v := rowValues{typ: typ, date: basisDay(time.June, 3), shares: "5", price: "12.00"}
			for _, cleared := range []bool{true, false} {
				old, err := addRow(f.env, a.ID, f.sec, v)
				if err != nil {
					t.Fatalf("addRow() error = %v", err)
				}
				want := TransactionStatusPending
				if cleared {
					want = TransactionStatusCleared
					if err := f.env.svc.SetClearedStatus(t.Context(), old.ID, true); err != nil {
						t.Fatalf("SetClearedStatus() error = %v", err)
					}
				}
				stored, err := f.env.invRepo.GetByID(t.Context(), old.ID)
				if err != nil {
					t.Fatalf("GetByID() error = %v", err)
				}

				edited, err := editRow(f.env, old.ID, a.ID, f.sec, v)
				if err != nil {
					t.Fatalf("editRow() error = %v", err)
				}
				got := wantStored(t, f.env, edited)
				if got.Status != want {
					t.Errorf("status after the edit = %s, want %s", got.Status, want)
				}
				if !got.CreatedAt.Time().Equal(stored.CreatedAt.Time()) {
					t.Errorf("created_at after the edit = %s, want %s", got.CreatedAt.Time(), stored.CreatedAt.Time())
				}
			}
		})
	}
}

// An account clears its rows against its own statement.
func TestEdit_RowMovedToAnotherAccountStartsPending(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDMV")
	a := createInvAccount(t, f.env.accountRepo, "From")
	b := createInvAccount(t, f.env.accountRepo, "To")
	old := f.buy(t, a, basisDay(time.January, 2), "5", "10.00")
	if err := f.env.svc.SetClearedStatus(t.Context(), old.ID, true); err != nil {
		t.Fatalf("SetClearedStatus() error = %v", err)
	}
	edited, err := editRow(f.env, old.ID, b.ID, f.sec, rowValues{typ: TransactionTypeBuy, date: old.Date, shares: "5", price: "10.00"})
	if err != nil {
		t.Fatalf("editRow() error = %v", err)
	}
	if got := wantStored(t, f.env, edited); got.Status != TransactionStatusPending {
		t.Errorf("status in the new account = %s, want pending", got.Status)
	}
	f.wantPosition(t, b, "5", "10")
	f.wantRows(t, a, 0)
}

// Each side of a share transfer clears on its own.
func TestUpdateTransferShares_EachLegKeepsItsStatus(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDTS")
	a := createInvAccount(t, f.env.accountRepo, "From")
	b := createInvAccount(t, f.env.accountRepo, "To")
	c := createInvAccount(t, f.env.accountRepo, "Other")
	f.buy(t, a, basisDay(time.January, 2), "20", "10.00")
	day := basisDay(time.June, 3)
	res := f.transfer(t, a, b, day, "5")

	edit := func(res *ShareTransferResult, dst *account.Account) *ShareTransferResult {
		t.Helper()
		out, err := f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, dst.ID, day, f.sec, types.MustNewQuantity("5"), "edited", nil)
		if err != nil {
			t.Fatalf("UpdateTransferShares() error = %v", err)
		}
		return out
	}
	want := func(res *ShareTransferResult, src, dst TransactionStatus) {
		t.Helper()
		if got := wantStored(t, f.env, res.SourceTransaction).Status; got != src {
			t.Errorf("status of the sending leg = %s, want %s", got, src)
		}
		if got := wantStored(t, f.env, res.DestinationTransaction).Status; got != dst {
			t.Errorf("status of the receiving leg = %s, want %s", got, dst)
		}
	}

	if err := f.env.svc.SetClearedStatus(t.Context(), res.DestinationTransaction.ID, true); err != nil {
		t.Fatalf("SetClearedStatus() error = %v", err)
	}
	res = edit(res, b)
	want(res, TransactionStatusPending, TransactionStatusCleared)

	if err := f.env.svc.SetClearedStatus(t.Context(), res.SourceTransaction.ID, true); err != nil {
		t.Fatalf("SetClearedStatus() error = %v", err)
	}
	res = edit(res, b)
	want(res, TransactionStatusCleared, TransactionStatusCleared)

	// The receiving leg goes to an account that never cleared it.
	res = edit(res, c)
	want(res, TransactionStatusCleared, TransactionStatusPending)
}

// The TUI's type selector can change a row's type in an edit. The edit must
// take back what the old row did, whatever the new type is.
func TestEdit_TypeChangeReversesTheOldRow(t *testing.T) {
	t.Parallel()
	day := basisDay(time.June, 3)
	for _, lots := range []bool{false, true} {
		for _, from := range []TransactionType{TransactionTypeBuy, TransactionTypeReinvestDividend, TransactionTypeSell, TransactionTypeFeeLiquidation} {
			// One type with a security and one without; the property test
			// covers the others.
			for _, to := range []TransactionType{TransactionTypeDividend, TransactionTypeDeposit} {
				t.Run(fmt.Sprintf("lots=%v/%s to %s", lots, from, to), func(t *testing.T) {
					f := newBasisFixture(t, "EDTC")
					a := createInvAccount(t, f.env.accountRepo, "Average")
					if lots {
						a = createLotTrackingAccount(t, f.env.accountRepo, "Lots")
					}
					first := f.buy(t, a, basisDay(time.January, 2), "20", "10.00")
					v := rowValues{typ: from, date: day, shares: "5", price: "12.00"}
					if lots && (from == TransactionTypeSell || from == TransactionTypeFeeLiquidation) {
						lot := openedLot(t, f.env, first)
						v.lots = []SellLotAllocation{{LotID: lot.ID, Shares: types.MustNewQuantity("5")}}
					}
					old, err := addRow(f.env, a.ID, f.sec, v)
					if err != nil {
						t.Fatalf("addRow() error = %v", err)
					}

					v.typ = to
					edited, err := editRow(f.env, old.ID, a.ID, f.sec, v)
					if err != nil {
						t.Fatalf("editRow() error = %v", err)
					}
					if edited.Type != to {
						t.Errorf("type after the edit = %s, want %s", edited.Type, to)
					}

					// Only the first buy is left to hold shares.
					if lots {
						open, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, f.sec, true)
						if err != nil {
							t.Fatalf("ListByAccountAndSecurity() error = %v", err)
						}
						if len(open) != 1 || open[0].SourceTransactionID != first.ID || open[0].Shares.String() != "20" {
							t.Errorf("lots after the edit = %+v, want the 20 shares of the first buy", open)
						}
					} else {
						f.wantPosition(t, a, "20", "10")
					}
					if _, err := f.env.priceRepo.GetBySecurityAndDate(t.Context(), f.sec, day); !isNotFound(err) {
						t.Errorf("the price that the %s seeded is still there (error = %v)", from, err)
					}
				})
			}
		}
	}
}

func isNotFound(err error) bool {
	_, ok := errors.AsType[*dberrors.NotFoundError](err)
	return ok
}

func TestEdit_TypeChangeIsRefusedWhenALaterSellNeedsTheShares(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDTR")
	a := createInvAccount(t, f.env.accountRepo, "Account")
	buy := f.buy(t, a, basisDay(time.January, 2), "20", "10.00")
	if _, err := addRow(f.env, a.ID, f.sec, rowValues{typ: TransactionTypeSell, date: basisDay(time.June, 3), shares: "5", price: "12.00"}); err != nil {
		t.Fatalf("addRow() error = %v", err)
	}
	_, err := f.env.editSvc.UpdateDeposit(t.Context(), buy.ID, a.ID, buy.Date, types.MustNewMoney("200"), "")
	if _, ok := errors.AsType[*LedgerShortOfSharesError](err); !ok {
		t.Fatalf("UpdateDeposit(a buy that a sell needs) error = %v, want a LedgerShortOfSharesError", err)
	}
	f.wantPosition(t, a, "15", "10")
	f.wantRows(t, a, 2)
}

func TestEdit_RefusesRowsItCannotReplace(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDRF")
	a := createInvAccount(t, f.env.accountRepo, "Account")
	f.buy(t, a, basisDay(time.January, 2), "50", "10.00")
	day := basisDay(time.June, 3)

	exchange := NewTransactionWithSecurity(a.ID, day, TransactionTypeExchange, types.MustNewMoney("60"), f.sec, types.MustNewQuantity("5"))
	exchange.SetPricePerShare(types.MustNewMoney("12"))
	reconciled := NewTransaction(a.ID, day, TransactionTypeDeposit, types.MustNewMoney("60"))
	reconciled.Reconcile()
	for _, txn := range []*Transaction{exchange, reconciled} {
		if err := f.env.invRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("Create() error = %v", err)
		}
	}

	for _, typ := range rowTypes {
		v := rowValues{typ: typ, date: day, shares: "5", price: "12.00"}
		_, err := editRow(f.env, exchange.ID, a.ID, f.sec, v)
		if _, ok := errors.AsType[*IsExchangeRowError](err); !ok {
			t.Errorf("edit of an exchange row to %s: error = %v, want an IsExchangeRowError", typ, err)
		}
		_, err = editRow(f.env, reconciled.ID, a.ID, f.sec, v)
		if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
			t.Errorf("edit of a reconciled row to %s: error = %v, want a ReconciledRowError", typ, err)
		}
	}
	for _, txn := range []*Transaction{exchange, reconciled} {
		if _, err := f.env.invRepo.GetByID(t.Context(), txn.ID); err != nil {
			t.Errorf("the refused edits removed the %s row: %v", txn.Type, err)
		}
	}
}

func TestUpdateTransferShares_RefusesAReconciledLeg(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDRT")
	a := createInvAccount(t, f.env.accountRepo, "From")
	b := createInvAccount(t, f.env.accountRepo, "To")
	f.buy(t, a, basisDay(time.January, 2), "20", "10.00")
	res := f.transfer(t, a, b, basisDay(time.June, 3), "5")
	if err := f.env.invRepo.UpdateStatus(t.Context(), res.DestinationTransaction.ID, TransactionStatusReconciled); err != nil {
		t.Fatalf("UpdateStatus() error = %v", err)
	}
	_, err := f.env.editSvc.UpdateTransferShares(t.Context(), res.SourceTransaction.ID, a.ID, b.ID, basisDay(time.June, 3), f.sec, types.MustNewQuantity("6"), "", nil)
	if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
		t.Fatalf("UpdateTransferShares() error = %v, want a ReconciledRowError", err)
	}
	f.wantLegs(t, res, "50")
}

// A delete and a status change refuse a reconciled row, as an edit does, and
// write nothing.
func TestReconciledRow_IsLocked(t *testing.T) {
	t.Parallel()
	for _, trackLots := range []bool{false, true} {
		t.Run(fmt.Sprintf("lots=%v", trackLots), func(t *testing.T) {
			f := newBasisFixture(t, "RCLK")
			a := createInvAccount(t, f.env.accountRepo, "Account")
			if trackLots {
				a = createLotTrackingAccount(t, f.env.accountRepo, "Lot account")
			}
			buy := f.buy(t, a, basisDay(time.January, 2), "10", "10.00")
			deposit, err := f.env.svc.Deposit(t.Context(), a.ID, basisDay(time.January, 3), types.MustNewMoney("60"), "")
			if err != nil {
				t.Fatalf("Deposit() error = %v", err)
			}
			for _, txn := range []*Transaction{buy, deposit} {
				if err := f.env.invRepo.UpdateStatus(t.Context(), txn.ID, TransactionStatusReconciled); err != nil {
					t.Fatalf("UpdateStatus() error = %v", err)
				}
				err := f.env.svc.DeleteTransaction(t.Context(), txn.ID)
				if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
					t.Errorf("DeleteTransaction(%s) error = %v, want a ReconciledRowError", txn.Type, err)
				}
				for _, cleared := range []bool{true, false} {
					err := f.env.svc.SetClearedStatus(t.Context(), txn.ID, cleared)
					if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
						t.Errorf("SetClearedStatus(%s, %v) error = %v, want a ReconciledRowError", txn.Type, cleared, err)
					}
				}
				stored, err := f.env.invRepo.GetByID(t.Context(), txn.ID)
				if err != nil {
					t.Fatalf("the %s is gone: %v", txn.Type, err)
				}
				if !stored.IsReconciled() {
					t.Errorf("status of the %s = %s, want reconciled", txn.Type, stored.Status)
				}
			}
			total, err := totalShares(f.env.svc, f.sec)
			if err != nil || total.String() != "10" {
				t.Errorf("totalShares() = %s, %v; want 10", total, err)
			}
		})
	}
}

// A delete of one leg of a share transfer deletes the other leg too, so a
// reconciled leg on either side refuses it.
func TestDeleteShareTransfer_RefusesAReconciledLeg(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "RCST")
	a := createInvAccount(t, f.env.accountRepo, "From")
	b := createLotTrackingAccount(t, f.env.accountRepo, "To")
	f.buy(t, a, basisDay(time.January, 2), "20", "10.00")
	res := f.transfer(t, a, b, basisDay(time.June, 3), "5")
	legs := []*Transaction{res.SourceTransaction, res.DestinationTransaction}
	for _, reconciled := range legs {
		if err := f.env.invRepo.UpdateStatus(t.Context(), reconciled.ID, TransactionStatusReconciled); err != nil {
			t.Fatalf("UpdateStatus() error = %v", err)
		}
		for _, leg := range legs {
			err := f.env.svc.DeleteTransaction(t.Context(), leg.ID)
			if _, ok := errors.AsType[*ReconciledRowError](err); !ok {
				t.Errorf("DeleteTransaction() error = %v, want a ReconciledRowError", err)
			}
		}
		if err := f.env.invRepo.UpdateStatus(t.Context(), reconciled.ID, TransactionStatusPending); err != nil {
			t.Fatalf("UpdateStatus() error = %v", err)
		}
	}
	f.wantLegs(t, res, "50")
	f.wantPosition(t, a, "15", "10")
	lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), b.ID, f.sec, false)
	if err != nil || len(lots) != 1 || lots[0].Shares.String() != "5" {
		t.Errorf("lots of the receiving account = %+v, %v; want one of 5 shares", lots, err)
	}
}

// shortLedger writes a sell of more shares than the account holds, as an older
// version could, after a share transfer.
func shortLedger(t *testing.T, ticker string) (f basisFixture, a, b *account.Account, buy, bad *Transaction, sent *ShareTransferResult) {
	t.Helper()
	f = newBasisFixture(t, ticker)
	a = createInvAccount(t, f.env.accountRepo, "Short")
	b = createInvAccount(t, f.env.accountRepo, "Receiver")
	buy = f.buy(t, a, basisDay(time.January, 2), "10", "75.00")
	sent = f.transfer(t, a, b, basisDay(time.February, 1), "4")
	bad = NewTransactionWithSecurity(a.ID, basisDay(time.March, 1), TransactionTypeSell, types.MustNewMoney("720"), f.sec, types.MustNewQuantity("8"))
	bad.SetPricePerShare(types.MustNewMoney("90"))
	if err := f.env.invRepo.Create(t.Context(), bad); err != nil {
		t.Fatalf("Create() error = %v", err)
	}
	return f, a, b, buy, bad, sent
}

// A delete or an edit must be able to repair a ledger that is short of shares.
// Since HIGH-46 the replay before the change refused both.
func TestShortLedger_CanBeRepaired(t *testing.T) {
	t.Parallel()
	t.Run("delete of the sell", func(t *testing.T) {
		f, a, _, _, bad, sent := shortLedger(t, "SHDS")
		if err := f.env.svc.DeleteTransaction(t.Context(), bad.ID); err != nil {
			t.Fatalf("DeleteTransaction() error = %v", err)
		}
		f.wantLegs(t, sent, "300")
		f.wantPosition(t, a, "6", "75")
	})

	t.Run("edit of the sell", func(t *testing.T) {
		f, a, _, _, bad, _ := shortLedger(t, "SHES")
		if _, err := editRow(f.env, bad.ID, a.ID, f.sec, rowValues{typ: TransactionTypeSell, date: bad.Date, shares: "6", price: "90.00"}); err != nil {
			t.Fatalf("UpdateSell() error = %v", err)
		}
		f.wantRows(t, a, 3)
		assertPositionMatchesReplay(t, f.env, a.ID, f.sec)
	})

	t.Run("edit of the buy moves the transfer before the sell", func(t *testing.T) {
		f, a, b, buy, _, sent := shortLedger(t, "SHEB")
		if _, err := editRow(f.env, buy.ID, a.ID, f.sec, rowValues{typ: TransactionTypeBuy, date: buy.Date, shares: "20", price: "80.00"}); err != nil {
			t.Fatalf("UpdateBuy() error = %v", err)
		}
		f.wantLegs(t, sent, "320")
		f.wantPosition(t, a, "8", "80")
		f.wantPosition(t, b, "4", "80")
	})

	t.Run("an edit that leaves it short is refused", func(t *testing.T) {
		f, a, _, _, bad, sent := shortLedger(t, "SHER")
		_, err := editRow(f.env, bad.ID, a.ID, f.sec, rowValues{typ: TransactionTypeSell, date: bad.Date, shares: "7", price: "90.00"})
		if !refusedAtRandom(err) {
			t.Fatalf("UpdateSell() error = %v, want a refusal for shares", err)
		}
		f.wantLegs(t, sent, "300")
		if _, err := f.env.invRepo.GetByID(t.Context(), bad.ID); err != nil {
			t.Errorf("the refused edit removed the row: %v", err)
		}
	})
}

// An edit that moves a row to another security reverses it in the old one, so
// that one's lots must heal first. The buy's lot says that 3 of its shares are
// sold, and no junction took them.
func TestEdit_MovedRowHealsTheLotsItLeaves(t *testing.T) {
	t.Parallel()
	f := newBasisFixture(t, "EDHL")
	other := createSec(t, f.env.secRepo, "EDHM").ID
	a := createLotTrackingAccount(t, f.env.accountRepo, "Lots")
	buy := f.buy(t, a, basisDay(time.January, 2), "10", "75.00")
	lot := openedLot(t, f.env, buy)
	if err := f.env.lotRepo.UpdateSharesAndClosed(t.Context(), lot.ID, types.MustNewQuantity("7"), false); err != nil {
		t.Fatalf("UpdateSharesAndClosed() error = %v", err)
	}
	if _, err := editRow(f.env, buy.ID, a.ID, other, rowValues{typ: TransactionTypeBuy, date: buy.Date, shares: "10", price: "75.00"}); err != nil {
		t.Fatalf("UpdateBuy(to another security) error = %v", err)
	}
	for sec, want := range map[types.ID]int{f.sec: 0, other: 1} {
		lots, err := f.env.lotRepo.ListByAccountAndSecurity(t.Context(), a.ID, sec, true)
		if err != nil {
			t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		if len(lots) != want {
			t.Errorf("%d lots in security %s, want %d", len(lots), sec, want)
		}
	}
}

// TestEdit_Property writes random rows in an account with lots and in one
// without, clears some, and edits and deletes random ones. An edit can give a
// row any other type. After every change, accepted or refused, the rows must be
// the ones a model expects, with their status and their place on the date; the
// shares must come from these rows alone; and each price that a trade seeded
// must have a trade on its date. A failure names its seed; run it again with
// -run 'TestEdit_Property/seed=N$'.
func TestEdit_Property(t *testing.T) {
	t.Parallel()
	env := createFullTestService(t)
	accts := []*account.Account{
		createInvAccount(t, env.accountRepo, "Edit Average"),
		createLotTrackingAccount(t, env.accountRepo, "Edit Lots"),
	}
	cases := uint64(8)
	if testing.Short() {
		cases = 3
	}
	for seed := range cases {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			m := &editModel{
				t:    t,
				env:  env,
				acct: accts[seed%2],
				sec:  createSec(t, env.secRepo, fmt.Sprintf("EDP%03d", seed)).ID,
				rng:  rand.New(rand.NewPCG(seed, 0x65646974)),
				rows: make(map[types.ID]*Transaction),
			}
			for range 24 {
				m.step()
			}
		})
	}
}

type editModel struct {
	t    *testing.T
	env  *testServiceEnv
	acct *account.Account
	sec  types.ID
	rng  *rand.Rand
	// rows are the expected rows. The ones of other seeds are not in it.
	rows map[types.ID]*Transaction
}

func (m *editModel) values() rowValues {
	v := rowValues{
		typ:    rowTypes[m.rng.IntN(len(rowTypes))],
		date:   basisDay(time.January, 1+m.rng.IntN(25)),
		shares: fmt.Sprint(1 + m.rng.IntN(12)),
		price:  fmt.Sprintf("%d.%02d", 5+m.rng.IntN(90), m.rng.IntN(100)),
	}
	// About half of the rows add shares, so that the removals have some to take.
	if m.rng.IntN(3) == 0 {
		v.typ = TransactionTypeBuy
	}
	if m.acct.TrackLots && (v.typ == TransactionTypeSell || v.typ == TransactionTypeFeeLiquidation) {
		open, err := m.env.lotRepo.ListByAccountAndSecurity(m.t.Context(), m.acct.ID, m.sec, false)
		if err != nil {
			m.t.Fatalf("ListByAccountAndSecurity() error = %v", err)
		}
		v.lots, _ = fifoLotAllocations(m.sec, open, types.MustNewQuantity(v.shares))
	}
	return v
}

// pick returns a random expected row, and nil when there is none.
func (m *editModel) pick() *Transaction {
	ids := make([]string, 0, len(m.rows))
	for id := range m.rows {
		ids = append(ids, id.String())
	}
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	id, err := types.ParseID(ids[m.rng.IntN(len(ids))])
	if err != nil {
		m.t.Fatalf("ParseID() error = %v", err)
	}
	return m.rows[id]
}

func (m *editModel) step() {
	m.t.Helper()
	old := m.pick()
	var what string
	var err error
	switch k := m.rng.IntN(10); {
	case k < 4 || old == nil:
		v := m.values()
		what = fmt.Sprintf("add %s %s @ %s on %s", v.typ, v.shares, v.price, v.date)
		var txn *Transaction
		if txn, err = addRow(m.env, m.acct.ID, m.sec, v); err == nil {
			m.rows[txn.ID] = txn
		}
	case k < 5:
		cleared := old.Status != TransactionStatusCleared
		what = fmt.Sprintf("set cleared=%v on the %s of %s", cleared, old.Type, old.Date)
		if err = m.env.svc.SetClearedStatus(m.t.Context(), old.ID, cleared); err == nil {
			old.Status = TransactionStatusPending
			if cleared {
				old.Status = TransactionStatusCleared
			}
		}
	case k < 9:
		v := m.values()
		what = fmt.Sprintf("edit the %s of %s to %s %s @ %s on %s", old.Type, old.Date, v.typ, v.shares, v.price, v.date)
		var txn *Transaction
		if txn, err = editRow(m.env, old.ID, m.acct.ID, m.sec, v); err == nil {
			want := *txn
			want.Type, want.Status = v.typ, old.Status
			if v.date.Equal(old.Date) {
				want.CreatedAt = old.CreatedAt
			}
			delete(m.rows, old.ID)
			m.rows[txn.ID] = &want
		}
	default:
		what = fmt.Sprintf("delete the %s of %s", old.Type, old.Date)
		if err = m.env.svc.DeleteTransaction(m.t.Context(), old.ID); err == nil {
			delete(m.rows, old.ID)
		}
	}
	if err != nil && !refusedAtRandom(err) && !strings.Contains(err.Error(), "lot") {
		m.t.Fatalf("%s: error = %v", what, err)
	}
	m.check(what)
}

func (m *editModel) check(what string) {
	m.t.Helper()
	stored, err := m.env.invRepo.ListByAccount(m.t.Context(), m.acct.ID, TransactionFilter{})
	if err != nil {
		m.t.Fatalf("ListByAccount() error = %v", err)
	}
	found := 0
	for _, txn := range stored {
		want, ok := m.rows[txn.ID]
		if !ok {
			if txn.SecurityID.Valid && txn.SecurityID.ID == m.sec {
				m.t.Fatalf("%s: there is a %s on %s that no change wrote", what, txn.Type, txn.Date)
			}
			continue
		}
		found++
		if txn.Type != want.Type || txn.Status != want.Status || !txn.Date.Equal(want.Date) {
			m.t.Fatalf("%s: a row is a %s %s on %s, want a %s %s on %s", what, txn.Status, txn.Type, txn.Date, want.Status, want.Type, want.Date)
		}
		if d := txn.CreatedAt.Time().Sub(want.CreatedAt.Time()).Abs(); d > time.Millisecond {
			m.t.Fatalf("%s: the %s on %s was created at %s, want %s", what, txn.Type, txn.Date, txn.CreatedAt.Time(), want.CreatedAt.Time())
		}
	}
	if found != len(m.rows) {
		m.t.Fatalf("%s: %d of the %d expected rows are there", what, found, len(m.rows))
	}

	if m.acct.TrackLots {
		m.checkLots(what)
	} else {
		assertPositionMatchesReplay(m.t, m.env, m.acct.ID, m.sec)
	}
	m.checkPrices(what)
}

// checkLots checks that each row that adds shares has one lot, that no other
// lot is there, and that the junctions of the rows that remove shares give the
// shares left in each lot.
func (m *editModel) checkLots(what string) {
	m.t.Helper()
	lots, err := m.env.lotRepo.ListByAccountAndSecurity(m.t.Context(), m.acct.ID, m.sec, true)
	if err != nil {
		m.t.Fatalf("ListByAccountAndSecurity() error = %v", err)
	}
	opened := make(map[types.ID]*Lot)
	taken := make(map[types.ID]types.Quantity)
	for _, lot := range lots {
		opened[lot.SourceTransactionID] = lot
	}
	adds := 0
	for _, row := range m.rows {
		switch row.Type {
		case TransactionTypeBuy, TransactionTypeReinvestDividend:
			adds++
			lot := opened[row.ID]
			if lot == nil || lot.OriginalShares.Cmp(row.Shares.Quantity) != 0 {
				m.t.Fatalf("%s: the %s of %s shares on %s has the lot %+v", what, row.Type, row.Shares.Quantity, row.Date, lot)
			}
		case TransactionTypeSell, TransactionTypeFeeLiquidation:
			junctions, err := m.env.transactionLotRepo.GetByTransaction(m.t.Context(), row.ID)
			if err != nil {
				m.t.Fatalf("GetByTransaction() error = %v", err)
			}
			sum := types.ZeroQuantity
			for _, j := range junctions {
				sum = sum.Add(j.Shares)
				taken[j.LotID] = taken[j.LotID].Add(j.Shares)
			}
			if sum.Cmp(row.Shares.Quantity) != 0 {
				m.t.Fatalf("%s: the %s of %s shares on %s took %s shares from lots", what, row.Type, row.Shares.Quantity, row.Date, sum)
			}
		}
	}
	if len(lots) != adds {
		m.t.Fatalf("%s: there are %d lots for %d rows that add shares", what, len(lots), adds)
	}
	for _, lot := range lots {
		if left := lot.OriginalShares.Sub(taken[lot.ID]); lot.Shares.Cmp(left) != 0 {
			m.t.Fatalf("%s: a lot has %s of %s shares, its junctions leave %s", what, lot.Shares, lot.OriginalShares, left)
		}
	}
}

func (m *editModel) checkPrices(what string) {
	m.t.Helper()
	trades := make(map[string]bool)
	for _, row := range m.rows {
		if row.Type.CreatesAutoPrice() {
			trades[row.Date.String()] = true
		}
	}
	for d := range 25 {
		day := basisDay(time.January, 1+d)
		p, err := m.env.priceRepo.GetBySecurityAndDate(m.t.Context(), m.sec, day)
		if isNotFound(err) {
			continue
		}
		if err != nil {
			m.t.Fatalf("GetBySecurityAndDate() error = %v", err)
		}
		if p.Source == price.SourceTransaction && !trades[day.String()] {
			m.t.Fatalf("%s: the price of %s has no trade on that date", what, day)
		}
	}
}
