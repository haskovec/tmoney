package investment_test

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// createInvestmentTransferTestDB creates a test database with two
// investment accounts ("Source IRA" and "Dest 401k"), an AAPL security,
// and 10 shares purchased in the source account at $150. Returns the
// dbPath. The database is closed after setup.
func createInvestmentTransferTestDB(t *testing.T) string {
	t.Helper()
	database, dbPath := dbtest.NewFile(t, "transfer.tdb")

	acctRepo := account.NewRepository(database)
	src := account.NewAccount("Source IRA", account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := acctRepo.Create(t.Context(), src); err != nil {
		t.Fatalf("failed to create source account: %v", err)
	}
	dst := account.NewAccount("Dest 401k", account.TypeInvestment, "USD", types.ZeroMoney, types.NewDate(2000, time.January, 1))
	if err := acctRepo.Create(t.Context(), dst); err != nil {
		t.Fatalf("failed to create dest account: %v", err)
	}

	secRepo := security.NewRepository(database)
	sec := security.NewSecurity("AAPL", "Apple Inc.", security.TypeStock)
	if err := secRepo.Create(t.Context(), sec); err != nil {
		t.Fatalf("failed to create security: %v", err)
	}

	// Bought before every transfer date the tests use: a transfer out dated
	// before the shares arrived is refused (the ledger replay would be short).
	held := types.NewDate(2025, time.January, 2)
	svc := app.NewServices(database)
	if _, err := svc.Investment.Deposit(t.Context(), src.ID, held, types.MustNewMoney("50000"), ""); err != nil {
		t.Fatalf("failed to deposit: %v", err)
	}
	pps := types.MustNewMoney("150")
	if _, err := svc.Investment.Buy(t.Context(), src.ID, sec.ID, held, types.MustNewQuantity("10"), nil, &pps, types.ZeroMoney, ""); err != nil {
		t.Fatalf("failed to buy: %v", err)
	}

	database.Close()
	return dbPath
}

func TestInvestmentTransfer_MissingFile(t *testing.T) {
	t.Parallel()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "5",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(investment transfer) without --file should return error")
	}
	if !strings.Contains(err.Error(), "--file") {
		t.Errorf("expected error to mention --file, got: %v", err)
	}
}

func TestInvestmentTransfer_MissingFrom(t *testing.T) {
	t.Parallel()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", "/fake.tdb",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "5",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(investment transfer) without --from should return error")
	}
	if !strings.Contains(err.Error(), "required flag") || !strings.Contains(err.Error(), "from") {
		t.Errorf("expected Cobra required-flag error mentioning from, got: %v", err)
	}
}

func TestInvestmentTransfer_MissingTo(t *testing.T) {
	t.Parallel()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", "/fake.tdb",
		"--from", "Source IRA",
		"--ticker", "AAPL",
		"--shares", "5",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(investment transfer) without --to should return error")
	}
	if !strings.Contains(err.Error(), "required flag") || !strings.Contains(err.Error(), "to") {
		t.Errorf("expected Cobra required-flag error mentioning to, got: %v", err)
	}
}

func TestInvestmentTransfer_NoSelector(t *testing.T) {
	t.Parallel()
	dbPath := clitest.CreateInvestmentTestDB(t, false)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Brokerage",
		"--to", "Brokerage",
		"--shares", "5",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(investment transfer) without a security selector should return error")
	}
	if !strings.Contains(err.Error(), "ticker") {
		t.Errorf("expected error to mention ticker selector, got: %v", err)
	}
}

func TestInvestmentTransfer_MissingShares(t *testing.T) {
	t.Parallel()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", "/fake.tdb",
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(investment transfer) without --shares should return error")
	}
	if !strings.Contains(err.Error(), "required flag") || !strings.Contains(err.Error(), "shares") {
		t.Errorf("expected Cobra required-flag error mentioning shares, got: %v", err)
	}
}

func TestInvestmentTransfer_Basic(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	stdout := &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "5",
	}, stdout, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("cli.ExecuteWith(investment transfer) returned error: %v", err)
	}

	output := stdout.String()
	if !strings.Contains(output, "Share transfer created successfully") {
		t.Error("output should confirm transfer creation")
	}
	if !strings.Contains(output, "AAPL") {
		t.Error("output should contain ticker")
	}
	if !strings.Contains(output, "Source IRA") {
		t.Error("output should contain source account")
	}
	if !strings.Contains(output, "Dest 401k") {
		t.Error("output should contain dest account")
	}
}

func TestInvestmentTransfer_WithDate(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	stdout := &bytes.Buffer{}
	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "3",
		"--date", "2025-04-15",
		"--memo", "rollover",
	}, stdout, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("cli.ExecuteWith(investment transfer with date) returned error: %v", err)
	}

	if !strings.Contains(stdout.String(), "2025-04-15") {
		t.Error("output should contain the specified date")
	}
}

func TestInvestmentTransfer_SourceAccountNotFound(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "NonExistent",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "5",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "source account") {
		t.Errorf("expected source account not found error, got: %v", err)
	}
}

func TestInvestmentTransfer_DestAccountNotFound(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Source IRA",
		"--to", "NonExistent",
		"--ticker", "AAPL",
		"--shares", "5",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "destination account") {
		t.Errorf("expected destination account not found error, got: %v", err)
	}
}

func TestInvestmentTransfer_SecurityNotFound(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "ZZZZ",
		"--shares", "5",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "security") {
		t.Errorf("expected security not found error, got: %v", err)
	}
}

func TestInvestmentTransfer_InvalidShares(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "not-a-number",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "invalid --shares") {
		t.Errorf("expected invalid --shares error, got: %v", err)
	}
}

func TestInvestmentTransfer_InvalidDate(t *testing.T) {
	t.Parallel()
	dbPath := createInvestmentTransferTestDB(t)

	err := cli.ExecuteWith([]string{
		"investment", "transfer",
		"--file", dbPath,
		"--from", "Source IRA",
		"--to", "Dest 401k",
		"--ticker", "AAPL",
		"--shares", "5",
		"--date", "not-a-date",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "invalid --date") {
		t.Errorf("expected invalid --date error, got: %v", err)
	}
}

func TestInvestmentTransfer_Help(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"investment", "transfer", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(investment transfer --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "transfer") {
		t.Errorf("expected `investment transfer --help` to describe the command; got:\n%s", stdout.String())
	}
}

func TestInvestmentCmd_HelpListsTransfer(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"investment", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(investment --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "transfer") {
		t.Errorf("expected `investment --help` to list `transfer`; got:\n%s", stdout.String())
	}
}
