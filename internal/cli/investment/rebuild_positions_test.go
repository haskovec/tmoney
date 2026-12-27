package investment_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

func TestInvestmentRebuildPositions_MissingFile(t *testing.T) {
	t.Parallel()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"investment", "rebuild-positions"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(rebuild-positions) without --file should return error")
	}
	if !strings.Contains(err.Error(), "--file") {
		t.Errorf("expected error to mention --file, got: %v", err)
	}
}

func TestInvestmentRebuildPositions_NoInvestmentAccounts(t *testing.T) {
	t.Parallel()
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	acctRepo := account.NewRepository(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.Today())
	if err := acctRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create account: %v", err)
	}
	database.Close()

	stdout := &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"investment", "rebuild-positions", "--file", dbPath}, stdout, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("rebuild-positions error = %v", err)
	}
	if !strings.Contains(stdout.String(), "No investment accounts found") {
		t.Errorf("expected stdout to mention no investment accounts, got: %q", stdout.String())
	}
}

func TestInvestmentRebuildPositions_AllAccountsBasic(t *testing.T) {
	t.Parallel()
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	acctRepo := account.NewRepository(database)
	inv := account.NewAccount("Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, types.Today())
	if err := acctRepo.Create(t.Context(), inv); err != nil {
		t.Fatalf("failed to create investment account: %v", err)
	}
	database.Close()

	stdout := &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"investment", "rebuild-positions", "--file", dbPath}, stdout, &bytes.Buffer{})
	if err != nil {
		t.Fatalf("rebuild-positions error = %v", err)
	}
	if !strings.Contains(stdout.String(), "Brokerage:") {
		t.Errorf("expected stdout to mention Brokerage account, got: %q", stdout.String())
	}
}

func TestInvestmentRebuildPositions_UnknownAccount(t *testing.T) {
	t.Parallel()
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	err := cli.ExecuteWith([]string{
		"investment", "rebuild-positions",
		"--file", dbPath,
		"--account", "Nope",
	}, &bytes.Buffer{}, &bytes.Buffer{})
	if err == nil {
		t.Fatal("expected error for unknown account")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected not-found error, got: %v", err)
	}
}

// The repair tool runs when the open-time repair fails. A fatal open would
// lock the user out of the one command that can fix the file.
func TestRebuildPositions_RunsWhenStartupRepairFails(t *testing.T) {
	t.Parallel()
	dbPath := clitest.DamagedHealFile(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{
		"investment", "rebuild-positions", "--file", dbPath, "--account", "Healthy Brokerage",
	}, stdout, stderr); err != nil {
		t.Fatalf("rebuild-positions on a file whose startup repair fails: %v\nstderr=%s", err, stderr)
	}
}
