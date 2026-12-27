package transaction_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	transactiondom "github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// `transaction search` finds a split by the memo or the category of a line,
// lists it once when its payee matches too, and lists payee matches and memo
// matches together, newest first.
func TestTransactionSearch_SplitLinesAndOrder(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	food := category.NewCategory("Food", category.TypeExpense)
	if err := category.NewRepository(database).Create(t.Context(), food); err != nil {
		t.Fatalf("create category: %v", err)
	}
	shop := payee.NewPayee("Bread Shop")
	if err := payee.NewRepository(database).Create(t.Context(), shop); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	txns := transactiondom.NewRepository(database)
	add := func(day int, withPayee, withLines bool, memo string) {
		t.Helper()
		txn := transactiondom.NewTransaction(acct.ID, types.NewDate(2024, 1, day), types.MustNewMoney("-20.00"))
		if withPayee {
			txn.SetPayee(shop.ID)
		}
		if memo != "" {
			txn.SetMemo(memo)
		}
		if err := txns.Create(t.Context(), txn); err != nil {
			t.Fatalf("create transaction: %v", err)
		}
		if withLines {
			for range 2 {
				line := transactiondom.NewSplitWithMemo(txn.ID, food.ID, types.MustNewMoney("-10.00"), "rye bread")
				if err := transactiondom.NewSplitRepository(database).Create(t.Context(), line); err != nil {
					t.Fatalf("create split line: %v", err)
				}
			}
		}
	}
	add(10, true, false, "")       // payee
	add(11, false, true, "")       // memo and category of its lines
	add(12, false, false, "bread") // memo
	add(13, true, true, "")        // payee and lines
	database.Close()

	for _, tc := range []struct {
		args []string
		want []string // dates, in the order of the list
	}{
		{nil, []string{"2024-01-13", "2024-01-12", "2024-01-11", "2024-01-10"}},
		{[]string{"--category", "food"}, []string{"2024-01-13", "2024-01-11"}},
	} {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		args := append([]string{"transaction", "search", "bread", "--file", dbPath}, tc.args...)
		if err := cli.ExecuteWith(args, stdout, stderr); err != nil {
			t.Fatalf("transaction search %v: %v\nstderr=%s", tc.args, err, stderr)
		}
		var got []string
		for field := range strings.FieldsSeq(stdout.String()) {
			if strings.HasPrefix(field, "2024-") {
				got = append(got, field)
			}
		}
		if strings.Join(got, " ") != strings.Join(tc.want, " ") {
			t.Errorf("search %v listed %v, want %v\n%s", tc.args, got, tc.want, stdout)
		}
	}
}
