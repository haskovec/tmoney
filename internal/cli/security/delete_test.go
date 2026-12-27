package security_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/dbtest"
	securitydom "github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

func TestSecurityDelete_MissingFile(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"security", "delete", "AAPL"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(security delete AAPL) without --file should return error")
	}
	if !strings.Contains(err.Error(), "--file") && !strings.Contains(err.Error(), "file") {
		t.Errorf("expected error to mention --file/file, got: %v", err)
	}
}

func TestSecurityDelete_NoSelector(t *testing.T) {
	dbPath, _ := clitest.CreateTestDBWithSecurity(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"security", "delete", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(security delete) without a security selector should return error")
	}
	if !strings.Contains(err.Error(), "ticker") {
		t.Errorf("expected error to mention ticker selector, got: %v", err)
	}
}

func TestSecurityDelete_NotFound(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"security", "delete", "FAKE", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("deleting non-existent security should return error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention not found, got: %v", err)
	}
}

func TestSecurityDelete_Success(t *testing.T) {
	dbPath, _ := clitest.CreateTestDBWithSecurity(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"security", "delete", "AAPL", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(security delete AAPL): %v\nstderr=%s", err, stderr)
	}

	output := stdout.String()
	if !strings.Contains(output, "deleted successfully") {
		t.Errorf("output should confirm deletion, got: %s", output)
	}
	if !strings.Contains(output, "AAPL") {
		t.Errorf("output should contain ticker, got: %s", output)
	}

	stdout.Reset()
	if err := cli.ExecuteWith([]string{"security", "show", "AAPL", "--file", dbPath}, stdout, stderr); err == nil {
		t.Error("deleted security should not be found via `security show`")
	}
}

func TestSecurityDelete_WithPricesSuggestsHide(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")

	repo := securitydom.NewRepository(database)
	sec := securitydom.NewSecurity("AAPL", "Apple Inc.", securitydom.TypeStock)
	if err := repo.Create(t.Context(), sec); err != nil {
		t.Fatalf("setup: create security: %v", err)
	}

	if _, err := database.Conn().ExecContext(t.Context(),
		`INSERT INTO security_prices (id, security_id, date, price, source, created_at)
		 VALUES (?, ?, '2024-01-01', 150.00, 'manual', CURRENT_TIMESTAMP)`,
		types.NewID().String(), sec.ID.String(),
	); err != nil {
		t.Fatalf("setup: insert price: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"security", "delete", "AAPL", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("deleting security with prices should return error")
	}
	if !strings.Contains(err.Error(), "security hide") {
		t.Errorf("error should suggest using `security hide`, got: %v", err)
	}
}

func TestSecurityDelete_TickerlessDependentsHintUsesName(t *testing.T) {
	// A tickerless security with NO ISIN that has dependents must produce a
	// usable `security hide` hint — not "--isin " with an empty value.
	database, dbPath := dbtest.NewFile(t, "test.tdb")

	repo := securitydom.NewRepository(database)
	sec := securitydom.NewSecurity("", "MFS Mid Cap Value CT", securitydom.TypeOther)
	if err := repo.Create(t.Context(), sec); err != nil {
		t.Fatalf("setup: create tickerless security: %v", err)
	}
	if _, err := database.Conn().ExecContext(t.Context(),
		`INSERT INTO security_prices (id, security_id, date, price, source, created_at)
		 VALUES (?, ?, '2024-01-01', 25.10, 'transaction', CURRENT_TIMESTAMP)`,
		types.NewID().String(), sec.ID.String(),
	); err != nil {
		t.Fatalf("setup: insert price: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"security", "delete", "--name", "MFS Mid Cap Value CT", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("deleting tickerless security with prices should return error")
	}
	if !strings.Contains(err.Error(), `--name "MFS Mid Cap Value CT"`) {
		t.Errorf("hint should fall back to --name with the security name, got: %v", err)
	}
	if strings.Contains(err.Error(), "--isin ") {
		t.Errorf("hint should not contain an empty --isin, got: %v", err)
	}
}

func TestSecurityDelete_RejectsExtraArgs(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"security", "delete", "AAPL", "EXTRA", "--file", "x.tdb"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(security delete AAPL EXTRA) should return error")
	}
}

func TestSecurityDelete_Help(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"security", "delete", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(security delete --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "delete") {
		t.Errorf("expected `security delete --help` to describe the command; got:\n%s", stdout.String())
	}
}

func TestSecurityCmd_HelpListsDelete(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"security", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(security --help): %v", err)
	}
	if !strings.Contains(stdout.String(), "delete") {
		t.Errorf("expected `security --help` to list `delete`; got:\n%s", stdout.String())
	}
}
