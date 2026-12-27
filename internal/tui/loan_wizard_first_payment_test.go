package tui

import (
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// TestLoanWizard_FirstPaymentNotBeforeOpening checks the wizard's rule on the
// Next Payment Date. A payment writes a row in the funding account and, for
// its principal line, in the loan account, and a row cannot be dated before
// its account's opening date. So the wizard puts a field error on a first
// payment before either opening date, stays open and writes nothing: such a
// payment could never post. A first payment on the opening date is saved, and
// it posts. The loan account opens today for a loan that is not new, and on
// the Open Date for a new one.
func TestLoanWizard_FirstPaymentNotBeforeOpening(t *testing.T) {
	today := types.Today()
	openDate := today.AddDays(-40)
	lateOpening := today.AddDays(10)
	midLife := func(env *loanWizardEnv) {
		env.set(loanFieldCurrentBalance, "32000")
		env.set(loanFieldPayment, "617.16")
	}
	newLoan := func(env *loanWizardEnv) {
		env.set(loanFieldCurrentBalance, "32000") // == original principal: a new loan
		env.set(loanFieldOrigPrincipal, "32000")
		env.set(loanFieldOpenDate, formatLoanDate(openDate))
		env.set(loanFieldTermMonths, "60")
	}

	tests := []struct {
		name    string
		terms   func(env *loanWizardEnv)
		from    string
		next    types.Date
		wantErr string // "": the loan is saved
	}{
		{"not new, day before today", midLife, "Checking", today.AddDays(-1),
			"Must be on or after " + formatLoanDate(today) + ", when the loan account opens"},
		{"not new, today", midLife, "Checking", today, ""},
		{"new, day before the Open Date", newLoan, "Checking", openDate.AddDays(-1),
			"Must be on or after " + formatLoanDate(openDate) + ", when the loan account opens"},
		{"new, on the Open Date", newLoan, "Checking", openDate, ""},
		{"funding account, day before it opens", midLife, "Late Checking", lateOpening.AddDays(-1),
			"Must be on or after " + formatLoanDate(lateOpening) + ", when Late Checking opened"},
		{"funding account, the day it opens", midLife, "Late Checking", lateOpening, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newLoanWizardEnv(t)
			env.addFundingAccount(t, "Late Checking", lateOpening)
			env.set(loanFieldName, "Car Loan")
			env.set(loanFieldAPR, "5.9")
			tt.terms(env)
			env.set(loanFieldNextPaymentDate, formatLoanDate(tt.next))
			env.selectOption(t, loanFieldFromAccount, tt.from)

			msg := env.submit(t)
			if tt.wantErr != "" {
				if msg != nil {
					t.Fatalf("submit msg = %T, want nil: the wizard stays open", msg)
				}
				if got := env.app.loan.dlg.Fields()[loanFieldNextPaymentDate].Error; got != tt.wantErr {
					t.Errorf("Next Payment Date error = %q, want %q", got, tt.wantErr)
				}
				if _, err := env.accountSvc.GetByName(t.Context(), "Car Loan"); err == nil {
					t.Error("the refused save created the loan account")
				}
				if all, _ := env.schedSvc.List(t.Context()); len(all) != 0 {
					t.Errorf("the refused save created %d schedules", len(all))
				}
				return
			}
			if _, ok := msg.(loanWizardSavedMsg); !ok {
				t.Fatalf("submit msg = %T (%v), want loanWizardSavedMsg", msg, msg)
			}

			// The first payment posts: its rows are not dated before an
			// account's opening date.
			st := env.findLoanSchedule(t)
			if _, err := env.schedSvc.Post(t.Context(), st.ID, nil); err != nil {
				t.Fatalf("Post of the first payment: %v", err)
			}
			loanAcct, err := env.accountSvc.GetByName(t.Context(), "Car Loan")
			if err != nil {
				t.Fatalf("loan account: %v", err)
			}
			rows, err := env.app.services.Transaction.ListByAccount(t.Context(), loanAcct.ID)
			if err != nil || len(rows) != 1 {
				t.Fatalf("loan account rows = %d, %v; want 1 (the principal line's counterpart)", len(rows), err)
			}
			if !rows[0].Date.Equal(tt.next) {
				t.Errorf("principal row date = %s, want %s", rows[0].Date, tt.next)
			}
		})
	}
}

// addFundingAccount adds a checking account named name that opens on opening,
// and opens the wizard again so that its From Account picker offers it.
func (env *loanWizardEnv) addFundingAccount(t *testing.T, name string, opening types.Date) {
	t.Helper()
	acct := account.NewAccount(name, account.TypeChecking, "USD", types.MustNewMoney("50000"), opening)
	if err := account.NewRepository(env.database).Create(t.Context(), acct); err != nil {
		t.Fatalf("create %s: %v", name, err)
	}
	accounts, err := env.accountSvc.List(t.Context(), true)
	if err != nil {
		t.Fatalf("list accounts: %v", err)
	}
	cats, err := env.categorySvc.List(t.Context())
	if err != nil {
		t.Fatalf("list categories: %v", err)
	}
	env.app.loan = newLoanSurface(buildNewLoanWizard(accounts, cats))
	if !strings.Contains(strings.Join(env.app.loan.dlg.Fields()[loanFieldFromAccount].Options, ","), name) {
		t.Fatalf("the From Account picker does not offer %s", name)
	}
}

// TestLoanWizard_InvalidBalance_NoFalseFirstPaymentError covers a point from
// the review. The loan account's opening date depends on the Current Balance
// (a new loan opens on its Open Date only when the balance equals the original
// principal; see loanOpeningDate). With no valid balance that date is not
// known, so the wizard does not check the first payment against it: the
// Current Balance error is the only one. The funding account's opening date
// does not depend on the balance, so it is still checked.
func TestLoanWizard_InvalidBalance_NoFalseFirstPaymentError(t *testing.T) {
	today := types.Today()
	lateOpening := today.AddDays(10)
	tests := []struct {
		name    string
		from    string
		next    types.Date
		wantErr string // the Next Payment Date error
	}{
		{"new loan with an earlier Open Date", "Checking", today.AddDays(-30), ""},
		{"funding account, day before it opens", "Late Checking", lateOpening.AddDays(-1),
			"Must be on or after " + formatLoanDate(lateOpening) + ", when Late Checking opened"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env := newLoanWizardEnv(t)
			env.addFundingAccount(t, "Late Checking", lateOpening)
			env.set(loanFieldName, "Car Loan")
			env.set(loanFieldAPR, "5.9")
			env.set(loanFieldCurrentBalance, "") // not filled in yet
			env.set(loanFieldOrigPrincipal, "32000")
			env.set(loanFieldOpenDate, formatLoanDate(today.AddDays(-40)))
			env.set(loanFieldTermMonths, "60")
			env.set(loanFieldNextPaymentDate, formatLoanDate(tt.next))
			env.selectOption(t, loanFieldFromAccount, tt.from)

			if msg := env.submit(t); msg != nil {
				t.Fatalf("submit msg = %T, want nil: the wizard stays open", msg)
			}
			fields := env.app.loan.dlg.Fields()
			if fields[loanFieldCurrentBalance].Error == "" {
				t.Error("Current Balance has no error")
			}
			if got := fields[loanFieldNextPaymentDate].Error; got != tt.wantErr {
				t.Errorf("Next Payment Date error = %q, want %q", got, tt.wantErr)
			}
		})
	}
}
