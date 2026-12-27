package report

import (
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/types"
)

// A closed account that was still open on the as-of date must count toward net
// worth on that date. Filtering on `active` alone dropped it from every
// historical report, understating net worth for the whole period it was open.
func TestService_NetWorthAsOf_AccountClosedAfterAsOfDate(t *testing.T) {
	svc, accountRepo, txnRepo := createTestReportService(t)

	opened := types.NewDate(2024, time.January, 1)
	acct := account.NewAccount("Old Savings", account.TypeSavings, "USD", types.MustNewMoney("1000.00"), opened)
	// Emptied on May 31 and closed on Jun 1.
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	txnRepo.createTransaction(t, acct.ID, types.NewDate(2024, time.May, 31), types.MustNewMoney("-1000.00"))
	acct.Close(types.NewDate(2024, time.June, 1))
	if err := accountRepo.Update(t.Context(), acct); err != nil {
		t.Fatalf("close account: %v", err)
	}

	// As of March 1 the account was open with 1000.
	rpt, err := svc.NetWorthAsOf(t.Context(), types.NewDate(2024, time.March, 1))
	if err != nil {
		t.Fatalf("NetWorthAsOf(March) error = %v", err)
	}
	if len(rpt.Assets) != 1 {
		t.Fatalf("March: expected the then-open account, got %d assets", len(rpt.Assets))
	}
	if want := types.MustNewMoney("1000.00"); !onlyTotal(t, rpt).Assets.Equal(want) {
		t.Errorf("March total assets = %s, want %s", onlyTotal(t, rpt).Assets, want)
	}

	// As of July 1 it was closed and is excluded.
	rpt, err = svc.NetWorthAsOf(t.Context(), types.NewDate(2024, time.July, 1))
	if err != nil {
		t.Fatalf("NetWorthAsOf(July) error = %v", err)
	}
	if len(rpt.Assets) != 0 {
		t.Errorf("July: expected the closed account to be excluded, got %d assets", len(rpt.Assets))
	}
}

// An account closed on the as-of day is excluded from that day's report.
// closed_date holds the local calendar day (types.Today). The API took a
// time.Time, which bound as a UTC instant, so a timestamp comparison put a
// just-closed account back on the report after local midnight in zones ahead
// of UTC; it now takes the calendar day (HIGH-28).
func TestService_NetWorthAsOf_ClosedOnTheDayIsExcluded(t *testing.T) {
	svc, accountRepo, _ := createTestReportService(t)

	closeDay := types.NewDate(2024, time.March, 15)
	acct := account.NewAccount("Closed Today", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	acct.Close(closeDay)
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}

	rpt, err := svc.NetWorthAsOf(t.Context(), closeDay)
	if err != nil {
		t.Fatalf("NetWorthAsOf() error = %v", err)
	}
	if len(rpt.Assets) != 0 {
		t.Errorf("an account closed on the as-of day must be excluded, got %d assets", len(rpt.Assets))
	}
}

// Transactions dated the as-of day count: the same DATE-vs-timestamp mismatch
// dropped today's rows from an early-morning report in zones ahead of UTC,
// before the API took a calendar day.
func TestService_NetWorthAsOf_IncludesTransactionsDatedAsOfDay(t *testing.T) {
	svc, accountRepo, txnRepo := createTestReportService(t)

	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	txnRepo.createTransaction(t, acct.ID, types.NewDate(2024, time.March, 15), types.MustNewMoney("250.00"))

	rpt, err := svc.NetWorthAsOf(t.Context(), types.NewDate(2024, time.March, 15))
	if err != nil {
		t.Fatalf("NetWorthAsOf() error = %v", err)
	}
	if want := types.MustNewMoney("250.00"); !onlyTotal(t, rpt).Assets.Equal(want) {
		t.Errorf("total assets = %s, want %s (the as-of day's transaction must count)", onlyTotal(t, rpt).Assets, want)
	}
}

// An account closed before migration 025 has no closed_date. Its close date is
// unknown, so it stays excluded from every dated report rather than being
// guessed into one.
func TestService_NetWorthAsOf_ClosedWithoutDateStaysExcluded(t *testing.T) {
	svc, accountRepo, _ := createTestReportService(t)

	acct := account.NewAccount("Legacy Closed", account.TypeChecking, "USD", types.MustNewMoney("500.00"), types.NewDate(2020, time.January, 1))
	acct.Active = false // closed, date unknown
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}

	rpt, err := svc.NetWorthAsOf(t.Context(), types.NewDate(2021, time.January, 1))
	if err != nil {
		t.Fatalf("NetWorthAsOf() error = %v", err)
	}
	if len(rpt.Assets) != 0 {
		t.Errorf("expected a closed account with no closed_date to be excluded, got %d assets", len(rpt.Assets))
	}
}
