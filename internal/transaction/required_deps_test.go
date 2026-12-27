package transaction

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/wiring/wiringtest"
)

// HIGH-11: a Service built with a nil accountRepo panicked in
// validateTransaction, the first step of every create and edit, and skipped
// the closed-account, currency and investment-routing guards on the other
// paths, which treated the nil as "not wired" and let the write through. A nil
// payeeRepo skipped the payee's default category. NewService now refuses
// every nil dependency but the investment-counterpart adapter when the
// service is built.

// TestNewService_RequiresEachDependency builds a Service with each required
// dependency nil in turn: NewService must panic and name it. With every one
// set and no investment-counterpart adapter ("all set"), it must not panic.
func TestNewService_RequiresEachDependency(t *testing.T) {
	database := createTestDB(t)
	build := func(omit string) {
		txnRepo := NewRepository(database)
		splitRepo := NewSplitRepository(database)
		payeeRepo := payee.NewRepository(database)
		accountRepo := account.NewRepository(database)
		db := database
		switch omit {
		case "txnRepo":
			txnRepo = nil
		case "splitRepo":
			splitRepo = nil
		case "payeeRepo":
			payeeRepo = nil
		case "accountRepo":
			accountRepo = nil
		case "database":
			db = nil
		}
		NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, db)
	}

	wiringtest.AssertRequires(t, "transaction.NewService",
		[]string{"txnRepo", "splitRepo", "payeeRepo", "accountRepo", "database"}, build)
}

// portFixture is a split transaction in Checking with a categorized line and a
// transfer line to target, made by a Service with the fake investment adapter.
// bare is a second Service over the same database with no adapter.
type portFixture struct {
	wired, bare *Service
	adapter     *fakeInvCounterpart
	checking    *account.Account
	target      *account.Account
	parent      *Transaction
}

func newPortFixture(t *testing.T, targetType account.Type) portFixture {
	t.Helper()
	database := createTestDB(t)
	txnRepo := NewRepository(database)
	splitRepo := NewSplitRepository(database)
	payeeRepo := payee.NewRepository(database)
	accountRepo := account.NewRepository(database)
	categoryRepo := category.NewRepository(database)
	adapter := newFakeInvCounterpart()

	f := portFixture{
		wired:    NewService(txnRepo, splitRepo, payeeRepo, accountRepo, adapter, database),
		bare:     NewService(txnRepo, splitRepo, payeeRepo, accountRepo, nil, database),
		adapter:  adapter,
		checking: createTestAccount(t, accountRepo, "Checking"),
		target:   createTestAccountOfType(t, accountRepo, "Target", targetType),
	}

	salary := category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), salary); err != nil {
		t.Fatalf("Create category: %v", err)
	}
	f.parent = NewTransaction(f.checking.ID, types.Today().AddDays(-5), types.MustNewMoney("800.00"))
	salaryLine := NewSplit(f.parent.ID, salary.ID, types.MustNewMoney("1000.00"))
	xferLine := &Split{
		BaseModel:         types.NewBaseModel(),
		TransactionID:     f.parent.ID,
		Amount:            types.MustNewMoney("-200.00"),
		TransferAccountID: types.NullableID{ID: f.target.ID, Valid: true},
	}
	if err := f.wired.CreateWithSplits(t.Context(), f.parent, []*Split{salaryLine, xferLine}); err != nil {
		t.Fatalf("CreateWithSplits: %v", err)
	}
	return f
}

// snapshot renders the rows of both accounts, the parent's date and splits,
// and the fake adapter's rows, so a test can show that a refused call wrote
// nothing.
func (f portFixture) snapshot(t *testing.T) string {
	t.Helper()
	var b strings.Builder
	b.WriteString(splitLedgerSnapshot(t, f.wired, f.parent.ID, f.checking.ID, f.target.ID))
	parent, err := f.wired.GetByID(t.Context(), f.parent.ID)
	if err != nil {
		fmt.Fprintf(&b, "parent: %v\n", err)
	} else {
		fmt.Fprintf(&b, "parent date=%s\n", parent.Date)
	}
	var rows []string
	for _, r := range f.adapter.rows {
		rows = append(rows, fmt.Sprintf("inv %s acct=%s amount=%s date=%s transfer=%s\n",
			r.id, r.invAcctID, r.amount.String(), r.date, r.transferID))
	}
	slices.Sort(rows)
	b.WriteString(strings.Join(rows, ""))
	return b.String()
}

// TestNoInvestmentAdapter_RefusesInvestmentLines_Property runs each verb that
// reads or writes a transfer line's counterpart through a Service with no
// investment-counterpart adapter, on a split whose transfer line goes to a
// bank account and to an investment account.
//
// The bank line's counterpart is on the transactions table, so each verb works
// as on a wired service. The investment line's counterpart can only be reached
// through the adapter: each verb must refuse with NoInvestmentCounterpartError
// and write nothing. Before the fix, Delete and VoidTransaction removed the
// parent and its lines and left the counterpart behind, the edits left it on
// its old date or amount, and TransferLineCounterparts left it out, so an
// undo made it again under a new row ID.
func TestNoInvestmentAdapter_RefusesInvestmentLines_Property(t *testing.T) {
	verbs := []struct {
		name string
		run  func(t *testing.T, f portFixture) error
	}{
		{"Delete", func(t *testing.T, f portFixture) error { return f.bare.Delete(t.Context(), f.parent.ID) }},
		{"VoidTransaction", func(t *testing.T, f portFixture) error { return f.bare.VoidTransaction(t.Context(), f.parent.ID) }},
		{"Update date", func(t *testing.T, f portFixture) error {
			parent, err := f.bare.GetByID(t.Context(), f.parent.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			parent.Date = parent.Date.AddDays(1)
			return f.bare.Update(t.Context(), parent)
		}},
		{"UpdateWithSplits date", func(t *testing.T, f portFixture) error {
			parent, err := f.bare.GetByID(t.Context(), f.parent.ID)
			if err != nil {
				t.Fatalf("GetByID: %v", err)
			}
			splits, err := f.bare.GetSplits(t.Context(), f.parent.ID)
			if err != nil {
				t.Fatalf("GetSplits: %v", err)
			}
			parent.Date = parent.Date.AddDays(1)
			return f.bare.UpdateWithSplits(t.Context(), parent, splits)
		}},
		{"ReplaceSplits amount", func(t *testing.T, f portFixture) error {
			splits, err := f.bare.GetSplits(t.Context(), f.parent.ID)
			if err != nil {
				t.Fatalf("GetSplits: %v", err)
			}
			for _, s := range splits {
				if s.TransferAccountID.Valid {
					s.Amount = types.MustNewMoney("-300.00")
				} else {
					s.Amount = types.MustNewMoney("1100.00")
				}
			}
			return f.bare.ReplaceSplits(t.Context(), f.parent.ID, splits)
		}},
		{"TransferLineCounterparts", func(t *testing.T, f portFixture) error {
			splits, err := f.bare.GetSplits(t.Context(), f.parent.ID)
			if err != nil {
				t.Fatalf("GetSplits: %v", err)
			}
			saved, err := f.bare.TransferLineCounterparts(t.Context(), splits)
			if err == nil && len(saved) != 1 {
				t.Errorf("TransferLineCounterparts kept %d counterparts, want 1", len(saved))
			}
			return err
		}},
	}

	for _, targetType := range []account.Type{account.TypeSavings, account.TypeInvestment, account.TypeHSAInvestment} {
		for _, verb := range verbs {
			t.Run(fmt.Sprintf("%s/%s", targetType, verb.name), func(t *testing.T) {
				f := newPortFixture(t, targetType)
				before := f.snapshot(t)
				err := verb.run(t, f)

				if !targetType.IsInvestmentType() {
					if err != nil {
						t.Fatalf("%s on a bank line with no investment adapter: %v", verb.name, err)
					}
					return
				}
				var noPort *NoInvestmentCounterpartError
				if !errors.As(err, &noPort) {
					t.Fatalf("%s error = %v, want *NoInvestmentCounterpartError", verb.name, err)
				}
				if noPort.AccountID != f.target.ID.String() {
					t.Errorf("error names account %s, want %s", noPort.AccountID, f.target.ID)
				}
				if after := f.snapshot(t); after != before {
					t.Errorf("a refused %s wrote:\nbefore:\n%s\nafter:\n%s", verb.name, before, after)
				}
			})
		}
	}
}
