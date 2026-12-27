package imexport

import (
	"bytes"
	"context"
	"encoding/csv"
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// errDiskRead is a failed read that is not a NotFoundError, as a database
// read that fails gives.
var errDiskRead = errors.New("disk read failed")

// The failing providers wrap the export mocks and fail the read of one ID with
// errDiskRead.
type failingAccounts struct {
	*mockAccountProvider
	fail types.ID
}

func (f *failingAccounts) GetByID(ctx context.Context, id types.ID) (*account.Account, error) {
	if id == f.fail {
		return nil, errDiskRead
	}
	return f.mockAccountProvider.GetByID(ctx, id)
}

type failingPayees struct {
	*mockPayeeProvider
	fail types.ID
}

func (f *failingPayees) GetByID(ctx context.Context, id types.ID) (*payee.Payee, error) {
	if id == f.fail {
		return nil, errDiskRead
	}
	return f.mockPayeeProvider.GetByID(ctx, id)
}

type failingCategories struct {
	*mockCategoryProvider
	fail types.ID
}

func (f *failingCategories) GetWithParent(ctx context.Context, id types.ID) (*category.Category, *category.Category, error) {
	if id == f.fail {
		return nil, nil, errDiskRead
	}
	return f.mockCategoryProvider.GetWithParent(ctx, id)
}

// TestExport_LookupErrors: an export writes the name of the payee, the
// category (of a row and of a split line) and the transfer account (of a row
// and of a split line, since HIGH-31) of each row. A row that is not on file gives an empty field, as before. Any other
// failed read fails the export, which then writes nothing: it used to write
// the field as empty, so the file lost the payee or the category with no
// error (found in the review of HIGH-29).
func TestExport_LookupErrors(t *testing.T) {
	checking := makeAccount("Checking", account.TypeChecking)
	savings := makeAccount("Savings", account.TypeSavings)
	coffee := payee.NewPayee("Fourth Coffee")
	dining := category.NewCategory("Dining", category.TypeExpense)

	type fixture struct {
		txn    *transaction.Transaction
		splits []*transaction.Split
		failID types.ID // the ID whose read fails, or that is not on file
		column int      // the CSV column of the name, on the row that has it
		row    int      // the CSV row that has the name
		want   string   // the name when it is on file
	}
	cases := map[string]func() fixture{
		"payee": func() fixture {
			txn := transaction.NewTransaction(checking.ID, makeDate("2024-01-15"), makeMoney("-5.00"))
			txn.SetPayee(coffee.ID)
			return fixture{txn: txn, failID: coffee.ID, column: 2, row: 1, want: coffee.Name}
		},
		"category": func() fixture {
			txn := transaction.NewTransaction(checking.ID, makeDate("2024-01-15"), makeMoney("-5.00"))
			txn.SetCategory(dining.ID)
			return fixture{txn: txn, failID: dining.ID, column: 3, row: 1, want: dining.Name}
		},
		"split category": func() fixture {
			txn := transaction.NewTransaction(checking.ID, makeDate("2024-01-15"), makeMoney("-5.00"))
			return fixture{
				txn:    txn,
				splits: []*transaction.Split{transaction.NewSplit(txn.ID, dining.ID, makeMoney("-5.00"))},
				failID: dining.ID, column: 3, row: 2, want: dining.Name,
			}
		},
		"split transfer account": func() fixture {
			txn := transaction.NewTransaction(checking.ID, makeDate("2024-01-15"), makeMoney("-5.00"))
			line := transaction.NewSplit(txn.ID, types.ID{}, makeMoney("-5.00"))
			line.TransferAccountID = types.NullableID{ID: savings.ID, Valid: true}
			return fixture{
				txn:    txn,
				splits: []*transaction.Split{line},
				failID: savings.ID, column: 8, row: 2, want: savings.Name,
			}
		},
		"transfer account": func() fixture {
			txn := transaction.NewTransaction(checking.ID, makeDate("2024-01-15"), makeMoney("-5.00"))
			txn.SetTransfer(types.NewID(), savings.ID)
			return fixture{txn: txn, failID: savings.ID, column: 8, row: 1, want: savings.Name}
		},
	}

	for name, build := range cases {
		for _, state := range []string{"on file", "not on file", "read fails"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				f := build()
				accounts := &mockAccountProvider{accounts: []*account.Account{checking, savings}}
				payees := &mockPayeeProvider{payees: map[string]*payee.Payee{coffee.ID.String(): coffee}}
				categories := &mockCategoryProvider{categories: map[string]*category.Category{dining.ID.String(): dining}}
				switch state {
				case "not on file":
					accounts.accounts = []*account.Account{checking}
					payees.payees = map[string]*payee.Payee{}
					categories.categories = map[string]*category.Category{}
				}
				var (
					acctProvider AccountProvider  = accounts
					payeeProv    PayeeProvider    = payees
					catProvider  CategoryProvider = categories
				)
				if state == "read fails" {
					acctProvider = &failingAccounts{accounts, f.failID}
					payeeProv = &failingPayees{payees, f.failID}
					catProvider = &failingCategories{categories, f.failID}
				}
				svc := NewExportService(
					acctProvider,
					&mockTransactionProvider{transactions: map[string][]*transaction.Transaction{checking.ID.String(): {f.txn}}},
					&mockSplitProvider{splits: map[string][]*transaction.Split{f.txn.ID.String(): f.splits}},
					payeeProv,
					catProvider,
				)

				var buf bytes.Buffer
				_, err := svc.Export(t.Context(), &buf, ExportOptions{Format: FormatCSV, AccountID: &checking.ID})
				if state == "read fails" {
					if !errors.Is(err, errDiskRead) {
						t.Fatalf("Export() error = %v, want the failed read", err)
					}
					if buf.Len() != 0 {
						t.Errorf("a failed export wrote %q", buf.String())
					}
					return
				}
				if err != nil {
					t.Fatalf("Export() error = %v", err)
				}
				rows, err := csv.NewReader(&buf).ReadAll()
				if err != nil {
					t.Fatalf("read CSV: %v", err)
				}
				want := f.want
				if state == "not on file" {
					want = ""
				}
				if got := rows[f.row][f.column]; got != want {
					t.Errorf("column %d of row %d = %q, want %q", f.column, f.row, got, want)
				}
			})
		}
	}
}
