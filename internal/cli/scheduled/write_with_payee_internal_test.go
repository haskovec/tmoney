package scheduled

import (
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	scheduleddom "github.com/haskovec/tmoney/internal/scheduled"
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
	st := scheduleddom.NewTransactionWithAmount(acct.ID, scheduleddom.FrequencyMonthly, types.NewDate(2024, 2, 1), types.MustNewMoney("-5"))
	write := func(b *scheduleddom.Service) error { return b.Create(t.Context(), st) }
	noPayees, noSchedules := *svc, *svc
	noPayees.Payee, noSchedules.Scheduled = nil, nil

	for _, tc := range []struct {
		name, want string
		database   *db.DB
		svc        *app.Services
		st         *scheduleddom.Transaction
		write      func(*scheduleddom.Service) error
	}{
		{"database", "nil database", nil, svc, st, write},
		{"services", "nil services", database, nil, st, write},
		{"schedule", "nil schedule", database, svc, nil, write},
		{"write", "nil write", database, svc, st, nil},
		{"payee service", "nil payee service", database, &noPayees, st, write},
		{"scheduled service", "nil scheduled service", database, &noSchedules, st, write},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := writeWithPayee(t.Context(), tc.database, tc.svc, "Tailspin Toys", tc.st, tc.write)
			if err == nil || !strings.Contains(err.Error(), "writeWithPayee: "+tc.want) {
				t.Fatalf("writeWithPayee() = %v, want an error with %q", err, tc.want)
			}
			var payees, schedules int
			if err := database.Conn().QueryRowContext(t.Context(), `SELECT (SELECT count(*) FROM payees), (SELECT count(*) FROM scheduled_transactions)`).Scan(&payees, &schedules); err != nil {
				t.Fatalf("count: %v", err)
			}
			if payees != 0 || schedules != 0 {
				t.Fatalf("a refused write wrote %d payees and %d schedules", payees, schedules)
			}
		})
	}
}
