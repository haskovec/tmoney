package report_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

func TestReportSpending_MissingFile(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"report", "spending", "--month", "2024-01"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(report spending) without --file should return error")
	}
	if !strings.Contains(err.Error(), "--file") && !strings.Contains(err.Error(), "file") {
		t.Errorf("expected error to mention --file/file, got: %v", err)
	}
}

func TestReportSpending_MissingPeriod(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"report", "spending", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(report spending) without period should return error")
	}
	if !strings.Contains(err.Error(), "requires --month") {
		t.Errorf("expected 'requires --month' in error, got: %v", err)
	}
}

func TestReportSpending_ByMonth(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--month", "2024-01", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending --month): %v\nstderr=%s", err, stderr)
	}

	out := stdout.String()
	for _, want := range []string{"SPENDING BY CATEGORY", "January 2024"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got:\n%s", want, out)
		}
	}
}

func TestReportSpending_ByYear(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--year", "2024", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending --year): %v\nstderr=%s", err, stderr)
	}

	out := stdout.String()
	for _, want := range []string{"SPENDING BY CATEGORY", "2024"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got:\n%s", want, out)
		}
	}
}

func TestReportSpending_ByDateRange(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--from", "2024-01-01", "--to", "2024-06-30", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending --from --to): %v\nstderr=%s", err, stderr)
	}

	out := stdout.String()
	for _, want := range []string{"SPENDING BY CATEGORY", "2024-01-01 to 2024-06-30"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got:\n%s", want, out)
		}
	}
}

func TestReportSpending_WithData(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")

	acctRepo := account.NewRepository(database)
	acct := account.NewAccount(
		"Checking",
		account.TypeChecking,
		"USD",
		types.MustNewMoney("5000.00"),
		types.MustParseDate("2024-01-01"),
	)
	if err := acctRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("setup: create account: %v", err)
	}

	catRepo := category.NewRepository(database)
	groceries := category.NewCategory("Groceries", category.TypeExpense)
	if err := catRepo.Create(t.Context(), groceries); err != nil {
		t.Fatalf("setup: create category: %v", err)
	}

	txnRepo := transaction.NewRepository(database)
	txn := transaction.NewTransaction(acct.ID, types.MustParseDate("2024-01-15"), types.MustNewMoney("-150.00"))
	txn.SetCategory(groceries.ID)
	if err := txnRepo.Create(t.Context(), txn); err != nil {
		t.Fatalf("setup: create transaction: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--month", "2024-01", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending): %v\nstderr=%s", err, stderr)
	}

	out := stdout.String()
	for _, want := range []string{"Groceries", "$150.00", "100.0%"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in output, got:\n%s", want, out)
		}
	}
}

func TestReportSpending_IncludeTransfersFlag(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")

	acctRepo := account.NewRepository(database)
	checking := account.NewAccount("Checking", account.TypeChecking, "USD",
		types.MustNewMoney("5000.00"), types.MustParseDate("2024-01-01"))
	if err := acctRepo.Create(t.Context(), checking); err != nil {
		t.Fatalf("setup: create checking: %v", err)
	}
	savings := account.NewAccount("Savings", account.TypeSavings, "USD",
		types.MustNewMoney("0.00"), types.MustParseDate("2024-01-01"))
	if err := acctRepo.Create(t.Context(), savings); err != nil {
		t.Fatalf("setup: create savings: %v", err)
	}

	catRepo := category.NewRepository(database)
	groceries := category.NewCategory("Groceries", category.TypeExpense)
	if err := catRepo.Create(t.Context(), groceries); err != nil {
		t.Fatalf("setup: create groceries: %v", err)
	}
	cardPay := category.NewCategory("Card Payment", category.TypeExpense)
	if err := catRepo.Create(t.Context(), cardPay); err != nil {
		t.Fatalf("setup: create card payment: %v", err)
	}

	txnRepo := transaction.NewRepository(database)
	// A normal expense.
	grocTxn := transaction.NewTransaction(checking.ID, types.MustParseDate("2024-01-15"), types.MustNewMoney("-150.00"))
	grocTxn.SetCategory(groceries.ID)
	if err := txnRepo.Create(t.Context(), grocTxn); err != nil {
		t.Fatalf("setup: create groceries txn: %v", err)
	}
	// A categorized transfer pair (the legacy `transfer link` shape).
	transferID := types.NewID()
	out := transaction.NewTransaction(checking.ID, types.MustParseDate("2024-01-20"), types.MustNewMoney("-500.00"))
	out.SetCategory(cardPay.ID)
	out.SetTransfer(transferID, savings.ID)
	if err := txnRepo.Create(t.Context(), out); err != nil {
		t.Fatalf("setup: create transfer outflow: %v", err)
	}
	in := transaction.NewTransaction(savings.ID, types.MustParseDate("2024-01-20"), types.MustNewMoney("500.00"))
	in.SetCategory(cardPay.ID)
	in.SetTransfer(transferID, checking.ID)
	if err := txnRepo.Create(t.Context(), in); err != nil {
		t.Fatalf("setup: create transfer inflow: %v", err)
	}
	database.Close()

	// Default: transfer excluded, only groceries counts.
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--month", "2024-01", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending): %v\nstderr=%s", err, stderr)
	}
	out1 := stdout.String()
	if !strings.Contains(out1, "Groceries") {
		t.Errorf("default report should list Groceries; got:\n%s", out1)
	}
	if strings.Contains(out1, "Card Payment") {
		t.Errorf("default report must exclude the categorized transfer; got:\n%s", out1)
	}

	// With --include-transfers: the transfer folds in (outflow leg only).
	stdout, stderr = &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--month", "2024-01", "--include-transfers", "--file", dbPath}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending --include-transfers): %v\nstderr=%s", err, stderr)
	}
	out2 := stdout.String()
	for _, want := range []string{"Groceries", "Card Payment", "$500.00"} {
		if !strings.Contains(out2, want) {
			t.Errorf("expected %q in --include-transfers output, got:\n%s", want, out2)
		}
	}
}

func TestReportSpending_InvalidMonthFormat(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"report", "spending", "--month", "invalid", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(report spending --month=invalid) should return error")
	}
	if !strings.Contains(err.Error(), "invalid --month format") {
		t.Errorf("expected 'invalid --month format' in error, got: %v", err)
	}
}

func TestReportSpending_InvalidMonthValue(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"report", "spending", "--month", "2024-13", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(report spending --month=2024-13) should return error")
	}
	if !strings.Contains(err.Error(), "month must be between 1 and 12") {
		t.Errorf("expected 'month must be between 1 and 12' in error, got: %v", err)
	}
}

func TestReportSpending_InvalidFromDate(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"report", "spending", "--from", "not-a-date", "--file", dbPath}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(report spending --from=not-a-date) should return error")
	}
	if !strings.Contains(err.Error(), "invalid --from date") {
		t.Errorf("expected 'invalid --from date' in error, got: %v", err)
	}
}

func TestReportSpending_RejectsExtraArgs(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := cli.ExecuteWith([]string{"report", "spending", "extra", "--file", "x.tdb"}, stdout, stderr)
	if err == nil {
		t.Fatal("cli.ExecuteWith(report spending extra) should return error")
	}
}

func TestReportCmd_HelpListsSpending(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report --help): %v", err)
	}
	for _, want := range []string{"net-worth", "spending"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("expected `report --help` to list %q; got:\n%s", want, stdout.String())
		}
	}
}

func TestReportSpending_Help(t *testing.T) {
	restore := cli.SwapTUILauncher(func(string) error { return nil })
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := cli.ExecuteWith([]string{"report", "spending", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("cli.ExecuteWith(report spending --help): %v", err)
	}
	out := stdout.String()
	for _, want := range []string{"spending", "--month", "--year", "--from", "--to", "--include-transfers"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected `report spending --help` to contain %q; got:\n%s", want, out)
		}
	}
}

// With accounts in two currencies, `report spending` prints one table per
// currency, each in its own currency and with its own total; money in
// different currencies is never added, and a percentage is of its own
// currency's total. The first and the last day of the period count, and the
// days around them do not.
func TestReportSpending_TwoCurrencies(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")

	acctRepo := account.NewRepository(database)
	newAccount := func(name, currency string) *account.Account {
		t.Helper()
		a := account.NewAccount(name, account.TypeChecking, currency, types.ZeroMoney, types.MustParseDate("2024-01-01"))
		if err := acctRepo.Create(t.Context(), a); err != nil {
			t.Fatalf("setup: create account: %v", err)
		}
		return a
	}
	usd := newAccount("Cedar Bank Checking", "USD")
	eur := newAccount("Northwind Euro Checking", "EUR")

	catRepo := category.NewRepository(database)
	newCategory := func(name string) *category.Category {
		t.Helper()
		c := category.NewCategory(name, category.TypeExpense)
		if err := catRepo.Create(t.Context(), c); err != nil {
			t.Fatalf("setup: create category: %v", err)
		}
		return c
	}
	groceries, dining := newCategory("Groceries"), newCategory("Dining")

	txnRepo := transaction.NewRepository(database)
	write := func(acct *account.Account, date, amount string, cat *category.Category) {
		t.Helper()
		txn := transaction.NewTransaction(acct.ID, types.MustParseDate(date), types.MustNewMoney(amount))
		txn.SetCategory(cat.ID)
		if err := txnRepo.Create(t.Context(), txn); err != nil {
			t.Fatalf("setup: create transaction: %v", err)
		}
	}
	write(usd, "2024-03-01", "-150.00", groceries) // the first day
	write(eur, "2024-03-31", "-80.00", groceries)  // the last day
	write(eur, "2024-03-15", "-20.00", dining)
	write(usd, "2024-02-29", "-1000.00", dining) // the day before
	write(eur, "2024-04-01", "-1000.00", dining) // the day after
	database.Close()

	for _, args := range [][]string{
		{"--month", "2024-03"},
		{"--from", "2024-03-01", "--to", "2024-03-31"},
	} {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		if err := cli.ExecuteWith(append([]string{"report", "spending", "--file", dbPath}, args...), stdout, stderr); err != nil {
			t.Fatalf("cli.ExecuteWith(report spending %v): %v\nstderr=%s", args, err, stderr)
		}
		out := stdout.String()
		// EUR comes first: the tables are sorted by currency code.
		eurAt := strings.Index(out, "Total Spending (EUR):\t€100.00")
		usdAt := strings.Index(out, "Total Spending (USD):\t$150.00")
		if eurAt < 0 || usdAt < 0 || eurAt > usdAt {
			t.Fatalf("%v: want an EUR total of €100.00 and then a USD total of $150.00, got:\n%s", args, out)
		}
		eurTable, usdTable := out[:eurAt], out[eurAt:usdAt]
		for _, want := range []string{"Groceries  €80.00  80.0%", "Dining     €20.00  20.0%"} {
			if !strings.Contains(eurTable, want) {
				t.Errorf("%v: EUR table lacks %q:\n%s", args, want, out)
			}
		}
		if !strings.Contains(usdTable, "Groceries  $150.00  100.0%") {
			t.Errorf("%v: USD table lacks Groceries at $150.00 and 100%%:\n%s", args, out)
		}
		for _, bad := range []string{"1000.00", "250.00", "Dining     $"} {
			if strings.Contains(out, bad) {
				t.Errorf("%v: output has %q (a row outside the period, or a sum of two currencies):\n%s", args, bad, out)
			}
		}
	}
}

// Two periods in one command are refused; before, all but the first were
// ignored with no word.
func TestReportSpending_RefusesTwoPeriods(t *testing.T) {
	database, dbPath := dbtest.NewFile(t, "test.tdb")
	database.Close()
	month, year := []string{"--month", "2024-01"}, []string{"--year", "2024"}
	from, to := []string{"--from", "2024-01-01"}, []string{"--to", "2024-06-30"}
	for _, pair := range [][2][]string{{month, year}, {month, from}, {month, to}, {year, from}, {year, to}} {
		args := append([]string{"report", "spending", "--file", dbPath}, append(pair[0], pair[1]...)...)
		err := cli.ExecuteWith(args, &bytes.Buffer{}, &bytes.Buffer{})
		if err == nil {
			t.Errorf("%v was not refused", args[4:])
			continue
		}
		for _, flag := range []string{pair[0][0][2:], pair[1][0][2:]} {
			if !strings.Contains(err.Error(), flag) {
				t.Errorf("%v: the error does not name %s: %v", args[4:], flag, err)
			}
		}
	}
}
