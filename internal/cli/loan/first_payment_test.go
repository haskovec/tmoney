package loan_test

import (
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

// TestLoanAdd_FirstPaymentNotBeforeOpening checks the rule on the first
// payment date. A payment writes a row in the funding account and, for its
// principal line, in the loan account, and a row cannot be dated before its
// account's opening date. So `loan add` refuses a first payment before either
// opening date, and writes nothing: such a payment could never post. A first
// payment on the opening date is accepted, and it posts. The loan account
// opens today for a loan that is not new, and on --open-date for a new one.
func TestLoanAdd_FirstPaymentNotBeforeOpening(t *testing.T) {
	today := types.Today()
	openDate := today.AddDays(-40)
	lateOpening := today.AddDays(10)
	midLife := []string{"--current-balance", "32000", "--payment", "617.16"}
	newLoan := []string{"--principal", "32000", "--term-months", "60", "--open-date", openDate.String()}

	tests := []struct {
		name    string
		terms   []string
		from    string
		next    types.Date
		wantErr []string // nil: the loan is accepted
	}{
		{"not new, day before today", midLife, "Checking", today.AddDays(-1),
			[]string{"before the loan account's opening date " + today.String(), "a loan that is not new opens today"}},
		{"not new, today", midLife, "Checking", today, nil},
		{"new, day before --open-date", newLoan, "Checking", openDate.AddDays(-1),
			[]string{"before the loan account's opening date " + openDate.String()}},
		{"new, on --open-date", newLoan, "Checking", openDate, nil},
		{"funding account, day before it opens", midLife, "Late Checking", lateOpening.AddDays(-1),
			[]string{`before funding account "Late Checking"'s opening date ` + lateOpening.String()}},
		{"funding account, the day it opens", midLife, "Late Checking", lateOpening, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dbPath := setupFirstPaymentDB(t, lateOpening)
			args := append([]string{"loan", "add", "--file", dbPath, "--name", "Car Loan", "--rate", "5.9",
				"--next-payment-date", tt.next.String(), "--from-account", tt.from}, tt.terms...)
			_, err := runLoan(t, args...)

			svc := clitest.OpenSvc(t, dbPath)
			funding, ferr := svc.Account.GetByName(t.Context(), tt.from)
			if ferr != nil {
				t.Fatalf("GetByName(%s): %v", tt.from, ferr)
			}
			if tt.wantErr != nil {
				if err == nil {
					t.Fatalf("loan add with a first payment on %s: no error, want one", tt.next)
				}
				for _, want := range tt.wantErr {
					if !strings.Contains(err.Error(), want) {
						t.Errorf("error = %q, want it to contain %q", err, want)
					}
				}
				if _, gerr := svc.Account.GetByName(t.Context(), "Car Loan"); gerr == nil {
					t.Error("the refused loan add created the loan account")
				}
				if scheds, _ := svc.Scheduled.ListByAccount(t.Context(), funding.ID); len(scheds) != 0 {
					t.Errorf("the refused loan add created %d schedules", len(scheds))
				}
				return
			}
			if err != nil {
				t.Fatalf("loan add with a first payment on %s: %v", tt.next, err)
			}

			// The first payment posts: its rows are not dated before an
			// account's opening date.
			scheds, err := svc.Scheduled.ListByAccount(t.Context(), funding.ID)
			if err != nil || len(scheds) != 1 {
				t.Fatalf("ListByAccount = %d schedules, %v; want 1", len(scheds), err)
			}
			if _, err := runLoan(t, "scheduled", "post", "--file", dbPath, scheds[0].ID.String()); err != nil {
				t.Fatalf("scheduled post of the first payment: %v", err)
			}
			svc = clitest.OpenSvc(t, dbPath)
			loanAcct, err := svc.Account.GetByName(t.Context(), "Car Loan")
			if err != nil {
				t.Fatalf("GetByName(Car Loan): %v", err)
			}
			rows, err := svc.Transaction.ListByAccount(t.Context(), loanAcct.ID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("loan account rows = %d, %v; want 1 (the principal line's counterpart)", len(rows), err)
			}
			if !rows[0].Date.Equal(tt.next) {
				t.Errorf("principal row date = %s, want %s", rows[0].Date, tt.next)
			}
		})
	}
}

// setupFirstPaymentDB creates a DB file with two funding accounts: Checking,
// open since 2000, and Late Checking, which opens on lateOpening.
func setupFirstPaymentDB(t *testing.T, lateOpening types.Date) string {
	t.Helper()
	database, dbPath := dbtest.NewFile(t, "loan.tdb")
	repo := account.NewRepository(database)
	for _, acct := range []*account.Account{
		account.NewAccount("Checking", account.TypeChecking, "USD",
			types.MustNewMoney("50000.00"), types.NewDate(2000, time.January, 1)),
		account.NewAccount("Late Checking", account.TypeChecking, "USD",
			types.MustNewMoney("50000.00"), lateOpening),
	} {
		if err := repo.Create(t.Context(), acct); err != nil {
			t.Fatalf("setup: create %s: %v", acct.Name, err)
		}
	}
	if err := database.Close(); err != nil {
		t.Fatalf("setup: db.Close: %v", err)
	}
	return dbPath
}
