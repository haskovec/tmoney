package transaction

import (
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	transactiondom "github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestWriteWithPayee_RefusesNilInputs: writeWithPayee returns an error that
// names a nil input, not a panic, and writes nothing.
func TestWriteWithPayee_RefusesNilInputs(t *testing.T) {
	database := dbtest.New(t)
	svc := app.NewServices(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1))
	if err := svc.Account.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	row := transactiondom.NewTransaction(acct.ID, types.NewDate(2024, 2, 1), types.MustNewMoney("-5"))
	write := func(b *transactiondom.Service) error { return b.Create(t.Context(), row) }
	noPayees, noTxns := *svc, *svc
	noPayees.Payee, noTxns.Transaction = nil, nil

	for _, tc := range []struct {
		name, want string
		database   *db.DB
		svc        *app.Services
		txn        *transactiondom.Transaction
		write      func(*transactiondom.Service) error
	}{
		{"database", "nil database", nil, svc, row, write},
		{"services", "nil services", database, nil, row, write},
		{"row", "nil row", database, svc, nil, write},
		{"write", "nil write", database, svc, row, nil},
		{"payee service", "nil payee service", database, &noPayees, row, write},
		{"transaction service", "nil transaction service", database, &noTxns, row, write},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, _, err := writeWithPayee(t.Context(), tc.database, tc.svc, "Tailspin Toys", tc.txn, tc.write)
			if err == nil || !strings.Contains(err.Error(), "writeWithPayee: "+tc.want) {
				t.Fatalf("writeWithPayee() = %v, want an error with %q", err, tc.want)
			}
			var payees, rows int
			if err := database.Conn().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM payees), (SELECT count(*) FROM transactions)`).Scan(&payees, &rows); err != nil {
				t.Fatalf("count: %v", err)
			}
			if payees != 0 || rows != 0 {
				t.Fatalf("a refused write wrote %d payees and %d rows", payees, rows)
			}
		})
	}
}
