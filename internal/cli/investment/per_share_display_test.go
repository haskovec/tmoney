package investment_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/cli/clitest"
)

func runCLI(t *testing.T, args ...string) string {
	t.Helper()
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith(args, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(%v): %v\nstderr=%s", args, err, stderr)
	}
	return stdout.String()
}

// Each line of the CLI that shows a price or a cash amount per share shows a
// sub-cent amount with each of its places, not $0.00 (MED-20 review).
func TestCorporateActions_ShowASubCentAmountPerShare(t *testing.T) {
	t.Parallel()
	t.Run("spin-off price", func(t *testing.T) {
		t.Parallel()
		dbPath := clitest.CreateCorporateActionTestDB(t, false, true)
		out := runCLI(t, "investment", "spin-off", "--file", dbPath, "--parent", "AAPL", "--spinoff", "GOOG",
			"--share-ratio", "0.5", "--parent-allocation", "80", "--spin-off-price", "0.00015")
		if !strings.Contains(out, "Spin-off Price: $0.00015") {
			t.Errorf("want Spin-off Price: $0.00015, got:\n%s", out)
		}
	})
	t.Run("merger cash", func(t *testing.T) {
		t.Parallel()
		dbPath := clitest.CreateCorporateActionTestDB(t, false, true)
		out := runCLI(t, "investment", "merge", "--file", dbPath, "--source", "AAPL", "--target", "GOOG",
			"--exchange-ratio", "0.5", "--cash-per-share", "0.00015")
		if !strings.Contains(out, "Cash/Share: $0.00015") {
			t.Errorf("want Cash/Share: $0.00015, got:\n%s", out)
		}
		if out := runCLI(t, "investment", "actions", "--file", dbPath); !strings.Contains(out, "cash $0.00015/sh") {
			t.Errorf("investment actions: want cash $0.00015/sh, got:\n%s", out)
		}
	})
}

// split-lot shows the lot's new cost per share with each place below 1: a
// lot of 1,000,000 shares at $0.0003 split 2:1 costs $0.00015 a share.
func TestInvestmentSplitLot_SubCentCost(t *testing.T) {
	t.Parallel()
	dbPath := clitest.CreateInvestmentTestDB(t, true)
	buyViaCLI(t, dbPath, "10", "100", "2020-01-10")
	runCLI(t, "investment", "split", "--file", dbPath, "--ticker", "AAPL", "--ratio", "2:1", "--date", "2020-08-31")
	buyViaCLI(t, dbPath, "1000000", "0.0003", "2020-02-01")
	out := runCLI(t, "investment", "split-lot", "--file", dbPath, "--lot", lotIDByDate(t, dbPath, "2020-02-01"), "--ratio", "2:1")
	if !strings.Contains(out, "Cost/share: 0.00015") {
		t.Errorf("want Cost/share: 0.00015, got:\n%s", out)
	}
}
