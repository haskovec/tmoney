package undo_test

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// ledgerFixture is a file with two securities, two accounts that track lots,
// two that keep an average cost, and a checking account.
type ledgerFixture struct {
	db       *db.DB
	svc      *app.Services
	m        *undo.Manager
	accts    []*account.Account
	checking *account.Account
	secs     []*security.Security
	// corporate adds corporate actions to those of randomAction.
	corporate bool
}

func newLedgerFixture(t *testing.T) *ledgerFixture {
	t.Helper()
	database := dbtest.New(t)
	f := &ledgerFixture{db: database, svc: app.NewServices(database), m: undo.NewManager()}
	add := func(name string, typ account.Type, lots bool) *account.Account {
		acct := account.NewAccount(name, typ, "USD", types.MustNewMoney("100000"), types.MustParseDate("2023-01-01"))
		acct.TrackLots = lots
		if err := f.svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		return acct
	}
	for i, lots := range []bool{true, true, false, false} {
		f.accts = append(f.accts, add(fmt.Sprintf("Fictional Brokerage %d", i), account.TypeInvestment, lots))
	}
	f.checking = add("Fictional Checking", account.TypeChecking, false)
	for _, ticker := range []string{"FICA", "FICB"} {
		sec := security.NewSecurity(ticker, ticker+" Fictional", security.TypeStock)
		if err := f.svc.Security.Create(t.Context(), sec); err != nil {
			t.Fatal(err)
		}
		f.secs = append(f.secs, sec)
	}
	return f
}

func (f *ledgerFixture) run(t *testing.T, a ledgerAction) error {
	t.Helper()
	return f.m.Execute(t.Context(), undo.NewRecordedCommand(f.db, a.name, a.write))
}

func (f *ledgerFixture) mustRun(t *testing.T, a ledgerAction) {
	t.Helper()
	if err := f.run(t, a); err != nil {
		t.Fatalf("%s: %v", a.name, err)
	}
}

type ledgerAction struct {
	name  string
	write func(ctx context.Context) error
}

// buy buys shares of the first security.
func (f *ledgerFixture) buy(acct *account.Account, day, shares, amount string) ledgerAction {
	p := types.MustNewMoney(amount)
	return ledgerAction{"Buy", func(ctx context.Context) error {
		_, err := f.svc.Investment.Buy(ctx, acct.ID, f.secs[0].ID, types.MustParseDate(day), types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "")
		return err
	}}
}

func (f *ledgerFixture) sell(acct *account.Account, day, shares, amount string) ledgerAction {
	p := types.MustNewMoney(amount)
	return ledgerAction{"Sell", func(ctx context.Context) error {
		_, err := f.svc.Investment.Sell(ctx, acct.ID, f.secs[0].ID, types.MustParseDate(day), types.MustNewQuantity(shares), nil, &p, types.ZeroMoney, "", nil)
		return err
	}}
}

// TestRecordedCommand_Ledger_Property runs random actions on the investment
// ledger, in random date order, so an action also moves the lots, the average
// costs and the basis of the rows after it. The undo of each gives the whole
// file as it was before the action, and the redo as it was after.
func TestRecordedCommand_Ledger_Property(t *testing.T) {
	t.Parallel()
	for seed := range uint64(8) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			r := rand.New(rand.NewPCG(seed, 0x0dd))
			f := newLedgerFixture(t)
			f.corporate = seed%2 == 1
			for i := range 4 {
				f.mustRun(t, f.buy(f.accts[i], "2024-01-01", "60", "25"))
			}
			f.m.Clear()
			dumps := [][]string{dbtest.Dump(t, f.db)}
			ran := map[string]int{}
			for range 30 {
				a := f.randomAction(t, r)
				depth := f.m.UndoLen()
				err := f.run(t, a)
				now := dbtest.Dump(t, f.db)
				if f.m.UndoLen() > depth {
					dumps = append(dumps, now)
					ran[a.name]++
				} else if dbtest.DiffDumps(dumps[len(dumps)-1], now) != "" {
					t.Fatalf("%s (%v) changed the file and is not on the stack", a.name, err)
				}
			}
			t.Log(ran)
			for round := range 2 {
				for i := len(dumps) - 2; i >= 0; i-- {
					desc, err := f.m.Undo(t.Context())
					if err != nil {
						t.Fatalf("round %d: %v", round, err)
					}
					if diff := dbtest.DiffDumps(dumps[i], dbtest.Dump(t, f.db)); diff != "" {
						t.Fatalf("round %d: undo of %s:%s", round, desc, diff)
					}
				}
				for _, want := range dumps[1:] {
					desc, err := f.m.Redo(t.Context())
					if err != nil {
						t.Fatalf("round %d: %v", round, err)
					}
					if diff := dbtest.DiffDumps(want, dbtest.Dump(t, f.db)); diff != "" {
						t.Fatalf("round %d: redo of %s:%s", round, desc, diff)
					}
				}
			}
		})
	}
}

// randomAction returns an action on the ledger that the TUI has. The service
// can refuse it.
func (f *ledgerFixture) randomAction(t *testing.T, r *rand.Rand) ledgerAction {
	t.Helper()
	inv, edit := f.svc.Investment, f.svc.InvestmentEdit
	acct, sec := f.accts[r.IntN(len(f.accts))], f.secs[r.IntN(5)/4]
	other := f.accts[r.IntN(len(f.accts))]
	day := types.MustParseDate("2024-01-01").AddDays(r.IntN(40))
	shares := types.MustNewQuantity(fmt.Sprintf("%d.%03d", 1+r.IntN(12), r.IntN(1000)))
	amount := types.MustNewMoney(fmt.Sprintf("%d.%02d", 5+r.IntN(60), r.IntN(100)))
	fee := types.MustNewMoney(fmt.Sprint(r.IntN(3)))
	if f.corporate && r.IntN(5) == 0 {
		return f.randomCorporateAction(t, r, day)
	}

	rows, err := f.svc.InvestmentValuation.ListTransactions(t.Context(), acct.ID, investment.TransactionFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) > 0 && r.IntN(2) == 0 {
		row := rows[r.IntN(len(rows))]
		switch r.IntN(3) {
		case 0:
			return ledgerAction{"delete " + string(row.Type), func(ctx context.Context) error { return inv.DeleteTransaction(ctx, row.ID) }}
		case 1:
			return ledgerAction{"clear", func(ctx context.Context) error {
				return inv.SetClearedStatus(ctx, row.ID, row.Status == investment.TransactionStatusPending)
			}}
		}
		if r.IntN(2) == 0 {
			day = row.Date
		}
		if r.IntN(6) == 0 {
			return ledgerAction{"edit type", func(ctx context.Context) error {
				_, err := edit.UpdateDeposit(ctx, row.ID, acct.ID, day, amount, "edited")
				return err
			}}
		}
		return ledgerAction{"edit " + string(row.Type), func(ctx context.Context) (err error) {
			switch row.Type {
			case investment.TransactionTypeBuy:
				_, err = edit.UpdateBuy(ctx, row.ID, acct.ID, sec.ID, day, shares, nil, &amount, fee, "edited")
			case investment.TransactionTypeSell:
				_, err = edit.UpdateSell(ctx, row.ID, acct.ID, sec.ID, day, shares, nil, &amount, fee, "edited", nil)
			case investment.TransactionTypeReinvestDividend:
				_, err = edit.UpdateReinvestDividend(ctx, row.ID, acct.ID, sec.ID, day, shares, nil, &amount, "edited")
			case investment.TransactionTypeFeeLiquidation:
				_, err = edit.UpdateFeeLiquidation(ctx, row.ID, acct.ID, sec.ID, day, shares, nil, &amount, fee, "edited", nil)
			case investment.TransactionTypeDividend:
				_, err = edit.UpdateDividend(ctx, row.ID, acct.ID, sec.ID, day, amount, "edited")
			case investment.TransactionTypeTransferShares:
				_, err = edit.UpdateTransferShares(ctx, row.ID, acct.ID, other.ID, day, sec.ID, shares, "edited", nil)
			case investment.TransactionTypeDeposit:
				_, err = f.svc.Transfer.ReplaceWithTransfer(ctx, row.ID, transfer.Spec{
					FromAccountID: f.checking.ID, ToAccountID: acct.ID, Date: day, Amount: amount, Memo: "edited",
				})
			case investment.TransactionTypeWithdrawal:
				_, err = edit.UpdateWithdrawal(ctx, row.ID, acct.ID, day, amount, "edited")
			}
			return err
		}}
	}
	return []ledgerAction{
		{"buy", func(ctx context.Context) error {
			_, err := inv.Buy(ctx, acct.ID, sec.ID, day, shares, nil, &amount, fee, "")
			return err
		}},
		{"sell", func(ctx context.Context) error {
			_, err := inv.Sell(ctx, acct.ID, sec.ID, day, shares, nil, &amount, fee, "", nil)
			return err
		}},
		{"reinvest", func(ctx context.Context) error {
			_, err := inv.ReinvestDividend(ctx, acct.ID, sec.ID, day, shares, nil, &amount, "")
			return err
		}},
		{"fee liquidation", func(ctx context.Context) error {
			_, err := inv.FeeLiquidation(ctx, acct.ID, sec.ID, day, shares, nil, &amount, fee, "", nil)
			return err
		}},
		{"dividend", func(ctx context.Context) error {
			_, err := inv.Dividend(ctx, acct.ID, sec.ID, day, amount, "")
			return err
		}},
		{"transfer shares", func(ctx context.Context) error {
			_, err := inv.TransferShares(ctx, acct.ID, other.ID, sec.ID, day, shares, "", nil)
			return err
		}},
		{"deposit", func(ctx context.Context) error {
			_, err := inv.Deposit(ctx, acct.ID, day, amount, "")
			return err
		}},
		{"withdrawal", func(ctx context.Context) error {
			_, err := inv.Withdrawal(ctx, acct.ID, day, amount, "")
			return err
		}},
	}[r.IntN(8)]
}

// randomCorporateAction returns a corporate action of the first security, or
// the reversal of one that is on file.
func (f *ledgerFixture) randomCorporateAction(t *testing.T, r *rand.Rand, day types.Date) ledgerAction {
	t.Helper()
	ca, sec, target := f.svc.CorporateAction, f.secs[0].ID, f.secs[1].ID
	onFile, err := ca.ListAll(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(onFile) > 0 && r.IntN(3) == 0 {
		row := onFile[r.IntN(len(onFile))]
		return ledgerAction{"reverse " + string(row.ActionType), func(ctx context.Context) error { return ca.DeleteAction(ctx, row.ID) }}
	}
	switch r.IntN(5) {
	case 0:
		var params investment.MergerParams
		if params.ExchangeRatio, err = investment.ParseParamDecimal("0.7"); err != nil {
			t.Fatal(err)
		}
		if params.CashPerShare, err = investment.ParseParamDecimal("1.5"); err != nil {
			t.Fatal(err)
		}
		return ledgerAction{"merger", func(ctx context.Context) error {
			_, err := ca.Merger(ctx, sec, target, day, params)
			return err
		}}
	case 1, 2:
		return ledgerAction{"spin-off", func(ctx context.Context) error {
			_, err := ca.SpinOff(ctx, sec, target, day, investment.SpinOffParams{ShareRatio: 0.3, ParentAllocationPct: 75}, types.MustNewMoney("4"))
			return err
		}}
	}
	ratio := []investment.SplitParams{{Numerator: 3, Denominator: 1}, {Numerator: 1, Denominator: 4}}[r.IntN(2)]
	return ledgerAction{"split", func(ctx context.Context) error {
		_, err := ca.Split(ctx, sec, day, ratio)
		return err
	}}
}

// TestRecordedCommand_SplitPrices: a price that is written after a split, on or
// before its date, is in the units after the split. The undo of the split is
// refused, because the price would then have the wrong units. A price after the
// date has no part in the split.
func TestRecordedCommand_SplitPrices(t *testing.T) {
	for _, tc := range []struct {
		name, day string
		refused   bool
	}{
		{"a new price of a price that the split changed", "2024-01-10", true},
		{"a price on another date before the split", "2024-01-12", true},
		{"a price after the split", "2024-02-02", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLedgerFixture(t)
			f.mustRun(t, f.buy(f.accts[0], "2024-01-10", "10", "250"))
			f.mustRun(t, ledgerAction{"Split", func(ctx context.Context) error {
				_, err := f.svc.CorporateAction.Split(ctx, f.secs[0].ID, types.MustParseDate("2024-02-01"), investment.SplitParams{Numerator: 2, Denominator: 1})
				return err
			}})
			later := price.NewPrice(f.secs[0].ID, types.MustParseDate(tc.day), types.MustNewMoney("13"), price.SourceImport)
			if _, err := f.svc.Price.BulkImport(t.Context(), []*price.Price{later}, true); err != nil {
				t.Fatal(err)
			}
			before := dbtest.Dump(t, f.db)
			_, err := f.m.Undo(t.Context())
			if _, ok := errors.AsType[*undo.ChangedSinceError](err); ok != tc.refused || (err != nil) != tc.refused {
				t.Fatalf("error = %v; want a refusal: %v", err, tc.refused)
			}
			if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); (diff == "") != tc.refused {
				t.Errorf("the undo changed the file: %v, want %v", diff != "", !tc.refused)
			}
		})
	}
}

// TestRecordedCommand_LaterLedgerRow: a row that came after a trade, and that
// is not in undo, refuses the undo of the trade, in an account of each kind.
// So does the redo of it.
func TestRecordedCommand_LaterLedgerRow(t *testing.T) {
	later := func(f *ledgerFixture, a ledgerAction) func(t *testing.T) {
		return func(t *testing.T) {
			t.Helper()
			if err := a.write(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, tc := range []struct {
		name string
		acct int
		redo bool
		row  func(f *ledgerFixture) ledgerAction
	}{
		{"a sale of the lot", 0, false, func(f *ledgerFixture) ledgerAction { return f.sell(f.accts[0], "2024-02-01", "3", "30") }},
		{"a sale at the average", 2, false, func(f *ledgerFixture) ledgerAction { return f.sell(f.accts[2], "2024-02-01", "3", "30") }},
		{"a buy in another account", 0, false, func(f *ledgerFixture) ledgerAction { return f.buy(f.accts[1], "2024-02-01", "3", "30") }},
		{"a merger into the security", 0, false, func(f *ledgerFixture) ledgerAction {
			return ledgerAction{"Merger", func(ctx context.Context) error {
				ratio, err := investment.ParseParamDecimal("2")
				if err != nil {
					return err
				}
				_, err = f.svc.CorporateAction.Merger(ctx, f.secs[1].ID, f.secs[0].ID, types.MustParseDate("2024-02-01"), investment.MergerParams{ExchangeRatio: ratio})
				return err
			}}
		}},
		{"a buy before the redo", 2, true, func(f *ledgerFixture) ledgerAction { return f.buy(f.accts[2], "2024-01-15", "3", "30") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newLedgerFixture(t)
			f.mustRun(t, f.buy(f.accts[tc.acct], "2024-01-10", "10", "25"))
			step := f.m.Undo
			if tc.redo {
				if _, err := f.m.Undo(t.Context()); err != nil {
					t.Fatal(err)
				}
				step = f.m.Redo
			}
			later(f, tc.row(f))(t)
			before := dbtest.Dump(t, f.db)
			_, err := step(t.Context())
			if _, ok := errors.AsType[*undo.ChangedSinceError](err); !ok {
				t.Errorf("error = %v, want a ChangedSinceError", err)
			}
			if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); diff != "" {
				t.Errorf("the refused step changed the file:%s", diff)
			}
		})
	}
}

// TestRecordedCommand_ClosedAccount: the undo of a sale would give shares back
// to an account that is closed now. In the order of the undo stack, the undo
// of the close comes first.
func TestRecordedCommand_ClosedAccount(t *testing.T) {
	f := newLedgerFixture(t)
	f.mustRun(t, ledgerAction{"Withdrawal", func(ctx context.Context) error {
		_, err := f.svc.Investment.Withdrawal(ctx, f.accts[2].ID, types.MustParseDate("2024-01-05"), types.MustNewMoney("100000"), "")
		return err
	}})
	if err := f.svc.Account.Close(t.Context(), f.accts[2].ID, types.MustParseDate("2024-03-01")); err != nil {
		t.Fatal(err)
	}
	before := dbtest.Dump(t, f.db)
	_, err := f.m.Undo(t.Context())
	if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
		t.Errorf("error = %v, want an AccountClosedError", err)
	}
	if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); diff != "" {
		t.Errorf("the refused undo changed the file:%s", diff)
	}
}

// TestRecordedCommand_KeepsALaterPrice: a buy stores a price for its date, and
// a price refresh, which is not in undo, writes a newer one. The undo of the
// buy keeps the newer price, and so does the redo.
func TestRecordedCommand_KeepsALaterPrice(t *testing.T) {
	f := newLedgerFixture(t)
	day := types.MustParseDate("2024-01-10")
	f.mustRun(t, f.buy(f.accts[0], "2024-01-10", "10", "25"))
	refreshed := price.NewPrice(f.secs[0].ID, day, types.MustNewMoney("26.5"), price.SourceImport)
	if _, err := f.svc.Price.BulkImport(t.Context(), []*price.Price{refreshed}, true); err != nil {
		t.Fatal(err)
	}
	for _, step := range []func(context.Context) (string, error){f.m.Undo, f.m.Redo, f.m.Undo} {
		if desc, err := step(t.Context()); err != nil {
			t.Fatalf("%s: %v", desc, err)
		}
		got, err := f.svc.Price.GetBySecurityAndDate(t.Context(), f.secs[0].ID, day)
		if err != nil || !got.Price.Equal(refreshed.Price) {
			t.Fatalf("the price is %v, %v; want the later one", got, err)
		}
	}
	if rows, err := f.svc.InvestmentValuation.ListTransactions(t.Context(), f.accts[0].ID, investment.TransactionFilter{}); err != nil || len(rows) != 0 {
		t.Errorf("the account has %d rows, %v; want none", len(rows), err)
	}
}

// TestRecordedCommand_NewUpdatedAt: the undo of another command can give a row
// back with a new updated_at only. That is no later change.
func TestRecordedCommand_NewUpdatedAt(t *testing.T) {
	f := newLedgerFixture(t)
	f.mustRun(t, f.buy(f.accts[0], "2024-01-10", "10", "25"))
	for _, table := range []string{"investment_transactions", "investment_lots"} {
		if _, err := f.db.Conn().ExecContext(t.Context(), `UPDATE `+table+` SET updated_at = updated_at + INTERVAL 1 HOUR`); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.m.Undo(t.Context()); err != nil {
		t.Fatal(err)
	}
}

// TestRecordedCommand_Repair: a trade repairs the stored position in a
// transaction of its own before it runs. The undo takes back both. When the
// trade then fails, the repair is on the stack by itself.
func TestRecordedCommand_Repair(t *testing.T) {
	for _, tc := range []struct {
		shares, description string
	}{
		{"3", "Sell"},
		{"50", "Sell (the part that was saved)"},
	} {
		t.Run(tc.shares+" shares", func(t *testing.T) {
			f := newLedgerFixture(t)
			f.mustRun(t, f.buy(f.accts[2], "2024-01-10", "10", "25"))
			f.m.Clear()
			if _, err := f.db.Conn().ExecContext(t.Context(), `UPDATE investment_positions SET shares = 4`); err != nil {
				t.Fatal(err)
			}
			before := dbtest.Dump(t, f.db)
			if err := f.run(t, f.sell(f.accts[2], "2024-02-01", tc.shares, "30")); (err != nil) != (tc.shares == "50") {
				t.Fatalf("error = %v", err)
			}
			after := dbtest.Dump(t, f.db)
			if got := f.m.UndoDescription(); got != tc.description {
				t.Fatalf("description = %q, want %q", got, tc.description)
			}
			for _, step := range []struct {
				run  func(context.Context) (string, error)
				want []string
			}{{f.m.Undo, before}, {f.m.Redo, after}, {f.m.Undo, before}} {
				if _, err := step.run(t.Context()); err != nil {
					t.Fatal(err)
				}
				if diff := dbtest.DiffDumps(step.want, dbtest.Dump(t, f.db)); diff != "" {
					t.Errorf("the file is not as it was:%s", diff)
				}
			}
		})
	}
}

// TestRecordedCommand_RedoKeepsAPriceOfItsDate: a refresh stored a price for
// the date of a trade after the undo of the trade. The redo keeps that price.
func TestRecordedCommand_RedoKeepsAPriceOfItsDate(t *testing.T) {
	f := newLedgerFixture(t)
	day := types.MustParseDate("2024-01-10")
	f.mustRun(t, f.buy(f.accts[0], "2024-01-10", "10", "25"))
	if _, err := f.m.Undo(t.Context()); err != nil {
		t.Fatal(err)
	}
	refreshed := price.NewPrice(f.secs[0].ID, day, types.MustNewMoney("26.5"), price.SourceImport)
	if _, err := f.svc.Price.BulkImport(t.Context(), []*price.Price{refreshed}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := f.m.Redo(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got, err := f.svc.Price.GetBySecurityAndDate(t.Context(), f.secs[0].ID, day); err != nil || !got.Price.Equal(refreshed.Price) {
		t.Errorf("the price is %v, %v; want the later one", got, err)
	}
}

// TestRecordedCommand_AccountClosedBefore: tmoney closes no account that holds
// shares, but an old file can have one. A split changes its lots, so the undo
// of the split does the same.
func TestRecordedCommand_AccountClosedBefore(t *testing.T) {
	f := newLedgerFixture(t)
	f.mustRun(t, f.buy(f.accts[0], "2024-01-10", "10", "25"))
	if _, err := f.db.Conn().ExecContext(t.Context(), `UPDATE accounts SET active = false, closed_date = DATE '2024-01-25' WHERE id = CAST(? AS UUID)`,
		f.accts[0].ID.String()); err != nil {
		t.Fatal(err)
	}
	before := dbtest.Dump(t, f.db)
	f.mustRun(t, ledgerAction{"Split", func(ctx context.Context) error {
		_, err := f.svc.CorporateAction.Split(ctx, f.secs[0].ID, types.MustParseDate("2024-02-01"), investment.SplitParams{Numerator: 2, Denominator: 1})
		return err
	}})
	if _, err := f.m.Undo(t.Context()); err != nil {
		t.Fatal(err)
	}
	if diff := dbtest.DiffDumps(before, dbtest.Dump(t, f.db)); diff != "" {
		t.Errorf("the undo did not give the file back:%s", diff)
	}
}

// TestRecordedCommand_CashRowToSecurityRow: an edit makes a trade of a row that
// has no security, and the other way round. Undo and redo go through, twice.
func TestRecordedCommand_CashRowToSecurityRow(t *testing.T) {
	t.Parallel()
	f := newLedgerFixture(t)
	acct, day, amount := f.accts[0], types.MustParseDate("2024-02-01"), types.MustNewMoney("50")
	cash, err := f.svc.Investment.Deposit(t.Context(), acct.ID, day, amount, "")
	if err != nil {
		t.Fatal(err)
	}
	f.mustRun(t, ledgerAction{"deposit to buy", func(ctx context.Context) error {
		row, err := f.svc.InvestmentEdit.UpdateBuy(ctx, cash.ID, acct.ID, f.secs[0].ID, day, types.MustNewQuantity("2"), nil, &amount, types.ZeroMoney, "")
		if err == nil {
			cash = row
		}
		return err
	}})
	f.mustRun(t, ledgerAction{"buy to deposit", func(ctx context.Context) error {
		_, err := f.svc.InvestmentEdit.UpdateDeposit(ctx, cash.ID, acct.ID, day, amount, "")
		return err
	}})
	f.undoAndRedoAll(t)
}

// undoAndRedoAll undoes and redoes each action on the stack, twice.
func (f *ledgerFixture) undoAndRedoAll(t *testing.T) {
	t.Helper()
	want := dbtest.Dump(t, f.db)
	for round := range 2 {
		n := f.m.UndoLen()
		for range n {
			if desc, err := f.m.Undo(t.Context()); err != nil {
				t.Fatalf("round %d: undo of %s: %v", round, desc, err)
			}
		}
		for range n {
			if desc, err := f.m.Redo(t.Context()); err != nil {
				t.Fatalf("round %d: redo of %s: %v", round, desc, err)
			}
		}
		if diff := dbtest.DiffDumps(want, dbtest.Dump(t, f.db)); diff != "" {
			t.Fatalf("round %d:%s", round, diff)
		}
	}
}

// TestRecordedCommand_ReverseOldSpinOff: a spin-off that an old version wrote
// paid the fraction of a share as a deposit, which has no security. The reversal
// deletes that deposit too, and its undo and redo go through.
func TestRecordedCommand_ReverseOldSpinOff(t *testing.T) {
	t.Parallel()
	f := newLedgerFixture(t)
	day := types.MustParseDate("2024-02-01")
	f.mustRun(t, f.buy(f.accts[0], "2024-01-10", "10", "25"))
	action, err := f.svc.CorporateAction.SpinOff(t.Context(), f.secs[0].ID, f.secs[1].ID, day,
		investment.SpinOffParams{ShareRatio: 0.5, ParentAllocationPct: 80}, types.MustNewMoney("4"))
	if err != nil {
		t.Fatal(err)
	}
	cash, err := f.svc.Investment.Deposit(t.Context(), f.accts[0].ID, day, types.MustNewMoney("2"), investment.MemoSpinOffCashInLieu)
	if err != nil {
		t.Fatal(err)
	}
	f.m.Clear()
	f.mustRun(t, ledgerAction{"reverse", func(ctx context.Context) error {
		return f.svc.CorporateAction.DeleteAction(ctx, action.ID)
	}})
	if _, err := f.svc.InvestmentValuation.GetTransaction(t.Context(), cash.ID); err == nil {
		t.Fatal("the reversal kept the deposit of the spin-off")
	}
	f.undoAndRedoAll(t)
}
