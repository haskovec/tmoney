package account_test

import (
	"bytes"
	"strings"
	"testing"

	accountdom "github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/types"
)

func TestAccountShow_MissingFile(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"account", "show", "Test Account"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(account show) without --file should return error")
	}
	if !strings.Contains(err.Error(), "--file") && !strings.Contains(err.Error(), "file") {
		t.Errorf("expected error to mention --file/file, got: %v", err)
	}
}

func TestAccountShow_MissingNameArg(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"account", "show", "--file", "x.tdb"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(account show) without positional name should return error")
	}
	if !strings.Contains(err.Error(), "accepts 1 arg(s)") {
		t.Errorf("expected Cobra arg-count error, got: %v", err)
	}
}

func TestAccountShow_NotFound(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"account", "show", "Nonexistent Account", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(account show) with nonexistent account should return error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("expected 'not found', got: %v", err)
	}
}

func TestAccountShow_ValidAccount(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	repo := accountdom.NewRepository(database)
	acct := accountdom.NewAccount("Test Checking", accountdom.TypeChecking, "USD", types.MustNewMoney("1000.00"), types.Today())
	acct.SetInstitution("Cedar Bank")
	acct.SetAccountNumber("1234567890")
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: create account: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"account", "show", "Test Checking", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(account show): %v\nstderr=%s", err, stderr)
	}

	out := stdout.String()
	for _, want := range []string{"ACCOUNT: Test Checking", "Checking", "USD", "Cedar Bank", "****7890", "Current Balance", "Active"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got: %s", want, out)
		}
	}
}

func TestAccountShow_ClosedAccountShowsDate(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	repo := accountdom.NewRepository(database)
	acct := accountdom.NewAccount("Old Savings", accountdom.TypeSavings, "USD", types.MustNewMoney("0"), types.MustParseDate("2020-01-01"))
	acct.Close(types.MustParseDate("2024-03-14"))
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: create closed account: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"account", "show", "Old Savings", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(account show): %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(stdout.String(), "Closed (2024-03-14)") {
		t.Errorf("expected 'Closed (2024-03-14)' in output, got: %s", stdout.String())
	}
}

func TestAccountShow_ClosedAccountUnknownDate(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	repo := accountdom.NewRepository(database)
	// Simulate a pre-existing closed account backfilled with a NULL close date.
	acct := accountdom.NewAccount("Legacy", accountdom.TypeChecking, "USD", types.MustNewMoney("0"), types.MustParseDate("2020-01-01"))
	acct.Active = false
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: create legacy closed account: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"account", "show", "Legacy", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(account show): %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(stdout.String(), "Closed (date unknown)") {
		t.Errorf("expected 'Closed (date unknown)' in output, got: %s", stdout.String())
	}
}

func TestAccountShow_ShortFileFlag(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	repo := accountdom.NewRepository(database)
	acct := accountdom.NewAccount("Quick", accountdom.TypeChecking, "USD", types.MustNewMoney("0"), types.Today())
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: create account: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"account", "show", "Quick", "-f", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(account show -f): %v\nstderr=%s", err, stderr)
	}
	if !strings.Contains(stdout.String(), "ACCOUNT: Quick") {
		t.Errorf("expected account header, got: %s", stdout.String())
	}
}

func TestAccountShow_RejectsExtraArgs(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"account", "show", "A", "B", "--file", "x.tdb"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(account show ... extra) should return error")
	}
}

func TestAccountCmd_HelpListsShow(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"account", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(account --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "show") {
		t.Errorf("expected `account --help` to list `show`; got:\n%s", stdout.String())
	}
}

func TestAccountShow_Help(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"account", "show", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(account show --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "show") {
		t.Errorf("expected `account show --help` to describe the command; got:\n%s", stdout.String())
	}
}
