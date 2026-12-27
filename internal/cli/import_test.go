package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/backup"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// writeImportTestFile is a small file-write helper local to the
// `tmoney import` tests.
func writeImportTestFile(path, content string) error {
	return os.WriteFile(path, []byte(content), 0644)
}

func TestImport_MissingFile(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{"import", "bank.csv", "--account", "Checking"}, stdout, stderr)
	if err == nil {
		t.Fatal("executeWith(import) without --file should return error")
	}
	if !strings.Contains(err.Error(), "--file") && !strings.Contains(err.Error(), "file") {
		t.Errorf("expected error to mention --file, got: %v", err)
	}
}

func TestImport_MissingAccount(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{"import", "bank.csv", "--file", "test.tdb"}, stdout, stderr)
	if err == nil {
		t.Fatal("executeWith(import) without --account should return error")
	}
	if !strings.Contains(err.Error(), `required flag(s) "account" not set`) {
		t.Errorf("expected Cobra required-flag error, got: %v", err)
	}
}

func TestImport_MissingPositionalFile(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{"import", "--file", "test.tdb", "--account", "Checking"}, stdout, stderr)
	if err == nil {
		t.Fatal("executeWith(import) without positional file should return error")
	}
	if !strings.Contains(err.Error(), "accepts 1 arg(s)") {
		t.Errorf("expected Cobra exact-args error, got: %v", err)
	}
}

func TestImport_MutuallyExclusiveDuplicateFlags(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", "bank.csv",
		"--file", "test.tdb",
		"--account", "Checking",
		"--skip-duplicates",
		"--update-duplicates",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("executeWith(import) with both --skip-duplicates and --update-duplicates should return error")
	}
	if !strings.Contains(err.Error(), "mutually exclusive") {
		t.Errorf("error should mention mutually exclusive, got: %v", err)
	}
}

func TestImport_InvalidFormat(t *testing.T) {
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", "bank.csv",
		"--file", "test.tdb",
		"--account", "Checking",
		"--format", "xml",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("executeWith(import) with invalid --format should return error")
	}
	if !strings.Contains(err.Error(), "unsupported --format") {
		t.Errorf("error should mention unsupported format, got: %v", err)
	}
}

func TestImport_NonexistentFile(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	repo := account.NewRepository(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("0"), types.Today())
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create test account: %v", err)
	}
	database.Close()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", "/nonexistent/bank.csv",
		"--file", dbPath,
		"--account", "Checking",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("executeWith(import) with nonexistent import file should return error")
	}
	if !strings.Contains(err.Error(), "failed to open") {
		t.Errorf("error should mention failed to open, got: %v", err)
	}
}

func TestImport_CSVDryRun(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	repo := account.NewRepository(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), types.Today())
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create test account: %v", err)
	}
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csvContent := "Date,Amount,Payee,Category,Memo\n2024-03-01,-50.00,Coffee Shop,Food:Coffee,Morning coffee\n2024-03-02,-120.00,Electric Co,Bills:Utilities,March electric\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatalf("failed to write CSV file: %v", err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
	}, stdout, stderr)
	if err != nil {
		t.Fatalf("executeWith(import dry-run) returned error: %v", err)
	}

	output := stdout.String()
	if !strings.Contains(output, "IMPORT PREVIEW") {
		t.Error("output should contain IMPORT PREVIEW header")
	}
	if !strings.Contains(output, "Checking") {
		t.Error("output should contain account name")
	}
	if !strings.Contains(output, "2 transactions") {
		t.Error("output should show 2 parsed transactions")
	}
	if !strings.Contains(output, "Run with --confirm") {
		t.Error("output should prompt to run with --confirm")
	}
}

func TestImport_CSVConfirm(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	repo := account.NewRepository(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), types.NewDate(2000, time.January, 1))
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create test account: %v", err)
	}
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csvContent := "Date,Amount,Payee,Memo\n2024-03-01,-50.00,Coffee Shop,Morning coffee\n2024-03-02,-120.00,Electric Co,March electric\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatalf("failed to write CSV file: %v", err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
		"--confirm",
	}, stdout, stderr)
	if err != nil {
		t.Fatalf("executeWith(import --confirm) returned error: %v", err)
	}

	output := stdout.String()
	if !strings.Contains(output, "IMPORT COMPLETE") {
		t.Error("output should contain IMPORT COMPLETE header")
	}
	if !strings.Contains(output, "Created:   2") {
		t.Errorf("output should show 2 created transactions, got: %s", output)
	}

	database2, err := db.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("failed to reopen database: %v", err)
	}
	defer database2.Close()

	txnRepo := transaction.NewRepository(database2)
	txns, err := txnRepo.ListByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("failed to list transactions: %v", err)
	}
	if len(txns) != 2 {
		t.Errorf("expected 2 transactions, got %d", len(txns))
	}
}

func TestImport_ClosedAccount(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	repo := account.NewRepository(database)
	acct := account.NewAccount("Closed Account", account.TypeChecking, "USD", types.MustNewMoney("0"), types.Today())
	acct.Active = false
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create test account: %v", err)
	}
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csvContent := "Date,Amount,Payee\n2024-03-01,-50.00,Coffee Shop\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatalf("failed to write CSV file: %v", err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Closed Account",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("import into closed account should return error")
	}
	if !strings.Contains(err.Error(), "closed") {
		t.Errorf("error should mention account is closed, got: %v", err)
	}
}

func TestImport_FormatOverride(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	repo := account.NewRepository(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("0"), types.Today())
	if err := repo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create test account: %v", err)
	}
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.txt")
	csvContent := "Date,Amount,Payee\n2024-03-01,-50.00,Coffee Shop\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatalf("failed to write file: %v", err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
		"--format", "csv",
	}, stdout, stderr)
	if err != nil {
		t.Fatalf("executeWith(import --format csv) returned error: %v", err)
	}

	output := stdout.String()
	if !strings.Contains(output, "IMPORT PREVIEW") {
		t.Error("output should contain IMPORT PREVIEW header")
	}
}

func TestImport_SkipDuplicates(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	accountRepo := account.NewRepository(database)
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), types.Today())
	if err := accountRepo.Create(t.Context(), acct); err != nil {
		t.Fatalf("failed to create test account: %v", err)
	}

	txnRepo := transaction.NewRepository(database)
	existingTxn := transaction.NewTransaction(acct.ID, types.MustParseDate("2024-03-01"), types.MustNewMoney("-50.00"))
	if err := txnRepo.Create(t.Context(), existingTxn); err != nil {
		t.Fatalf("failed to create existing transaction: %v", err)
	}

	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csvContent := "Date,Amount,Payee\n2024-03-01,-50.00,Coffee Shop\n2024-03-02,-75.00,Gas Station\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatalf("failed to write CSV file: %v", err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
		"--skip-duplicates",
	}, stdout, stderr)
	if err != nil {
		t.Fatalf("executeWith(import --skip-duplicates) returned error: %v", err)
	}

	output := stdout.String()
	if !strings.Contains(output, "IMPORT PREVIEW") {
		t.Error("output should contain IMPORT PREVIEW header")
	}
}

func TestImport_AccountNotFound(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csvContent := "Date,Amount,Payee\n2024-03-01,-50.00,Coffee Shop\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatalf("failed to write CSV file: %v", err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Nonexistent",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("import with nonexistent account should return error")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error should mention account not found, got: %v", err)
	}
}

// setupMultiAccountImportFixture creates a test database with two
// accounts and a CSV file containing transactions for both. Returns the
// database and CSV paths.
func setupMultiAccountImportFixture(t *testing.T) (dbPath, csvPath string) {
	t.Helper()
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	acctRepo := account.NewRepository(database)
	for _, name := range []string{"Checking", "Savings"} {
		acct := account.NewAccount(name, account.TypeChecking, "USD",
			types.MustNewMoney("0"), types.NewDate(2024, 1, 1))
		if err := acctRepo.Create(t.Context(), acct); err != nil {
			database.Close()
			t.Fatalf("failed to create account %s: %v", name, err)
		}
	}
	database.Close()

	csvPath = filepath.Join(tmpDir, "register.csv")
	csv := "Date,Account,Payee,Category,Amount,Memo,Check Number,Status,Transfer Account\n" +
		"2024-01-10,Checking,Coffee Shop,,-5.00,,,,\n" +
		"2024-01-11,Checking,Employer,,3000.00,,,,\n" +
		"2024-01-12,Savings,Interest,,5.00,,,,\n"
	if err := os.WriteFile(csvPath, []byte(csv), 0o644); err != nil {
		t.Fatalf("failed to write CSV: %v", err)
	}
	return dbPath, csvPath
}

func TestImport_MultiAccountCSV_RequiresSourceAccount(t *testing.T) {
	dbPath, csvPath := setupMultiAccountImportFixture(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("expected error when CSV contains multiple accounts and no --source-account")
	}
	msg := err.Error()
	if !strings.Contains(msg, "transactions for 2 accounts") {
		t.Errorf("error should mention multiple accounts, got: %v", err)
	}
	if !strings.Contains(msg, "Checking") || !strings.Contains(msg, "Savings") {
		t.Errorf("error should list account names, got: %v", err)
	}
	if !strings.Contains(msg, "--source-account") {
		t.Errorf("error should suggest --source-account, got: %v", err)
	}
}

func TestImport_MultiAccountCSV_FiltersBySourceAccount(t *testing.T) {
	dbPath, csvPath := setupMultiAccountImportFixture(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
		"--source-account", "Checking",
	}, stdout, stderr)
	if err != nil {
		t.Fatalf("unexpected error: %v\nstdout=%s\nstderr=%s", err, stdout.String(), stderr.String())
	}

	out := stdout.String()
	if !strings.Contains(out, "IMPORT PREVIEW") {
		t.Errorf("expected dry-run preview output, got: %s", out)
	}
	if !strings.Contains(out, "Parsed: 2 transactions") {
		t.Errorf("expected 2 parsed (Checking only), got: %s", out)
	}
}

func TestImport_MultiAccountCSV_UnknownSourceAccount(t *testing.T) {
	dbPath, csvPath := setupMultiAccountImportFixture(t)

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{
		"import", csvPath,
		"--file", dbPath,
		"--account", "Checking",
		"--source-account", "Brokerage",
	}, stdout, stderr)
	if err == nil {
		t.Fatal("expected error when --source-account is not in the CSV")
	}
	if !strings.Contains(err.Error(), "not found in import file") {
		t.Errorf("error should mention source-account not found, got: %v", err)
	}
}

func TestImport_Help(t *testing.T) {
	_, restore := stubLaunchers(t)
	defer restore()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := ExecuteWith([]string{"import", "--help"}, stdout, stderr); err != nil {
		t.Fatalf("executeWith(import --help): %v\nstderr=%s", err, stderr)
	}
	out := stdout.String()
	for _, want := range []string{"--account", "--confirm", "--source-account", "--format"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected `import --help` to mention %q; got:\n%s", want, out)
		}
	}
}

// TestImport_DryRunCreatesNoPayee: the dry-run writes no payee (HIGH-29). It
// lists the payees that the import will create, once each, and --confirm then
// creates them.
func TestImport_DryRunCreatesNoPayee(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	if err := payee.NewRepository(database).Create(t.Context(), payee.NewPayee("Fourth Coffee")); err != nil {
		t.Fatalf("create payee: %v", err)
	}
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csv := "Date,Amount,Payee\n" +
		"2024-03-01,-5.00,Fourth Coffee\n" +
		"2024-03-02,-80.00,Contoso Power\n" +
		"2024-03-03,-12.00,Northwind Market\n" +
		"2024-04-02,-81.00,Contoso Power\n"
	if err := writeImportTestFile(csvPath, csv); err != nil {
		t.Fatalf("write CSV: %v", err)
	}

	state := func() (payees []string, rows int) {
		t.Helper()
		reopened, err := db.Open(t.Context(), dbPath)
		if err != nil {
			t.Fatalf("reopen: %v", err)
		}
		defer reopened.Close()
		list, err := payee.NewRepository(reopened).List(t.Context())
		if err != nil {
			t.Fatalf("list payees: %v", err)
		}
		for _, p := range list {
			payees = append(payees, p.Name)
		}
		txns, err := transaction.NewRepository(reopened).ListByAccount(t.Context(), acct.ID)
		if err != nil {
			t.Fatalf("list rows: %v", err)
		}
		return payees, len(txns)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := ExecuteWith([]string{"import", csvPath, "--file", dbPath, "--account", "Checking"}, stdout, stderr); err != nil {
		t.Fatalf("import dry-run: %v\nstderr=%s", err, stderr)
	}
	if want := "New payees: 2 (will be created)\n  Contoso Power\n  Northwind Market\n"; !strings.Contains(stdout.String(), want) {
		t.Errorf("dry-run output does not list the new payees %q:\n%s", want, stdout)
	}
	if payees, rows := state(); !slices.Equal(payees, []string{"Fourth Coffee"}) || rows != 0 {
		t.Fatalf("after the dry-run: payees %q, %d rows; want only Fourth Coffee and no rows", payees, rows)
	}

	stdout.Reset()
	if err := ExecuteWith([]string{"import", csvPath, "--file", dbPath, "--account", "Checking", "--confirm"}, stdout, stderr); err != nil {
		t.Fatalf("import --confirm: %v\nstderr=%s", err, stderr)
	}
	if payees, rows := state(); !slices.Equal(payees, []string{"Contoso Power", "Fourth Coffee", "Northwind Market"}) || rows != 4 {
		t.Errorf("after --confirm: payees %q, %d rows; want three payees and 4 rows", payees, rows)
	}
}

// TestExportImport_SplitRoundTrip exports a ledger with `tmoney export` and
// imports the file with `tmoney import` into a second account: each split
// must come back as one split transaction (HIGH-31). The ledger has a split
// followed by a second purchase in the same shop on the same day, and a
// one-line split. Before the fix the import read the first split and the
// purchase as four rows (the parent and its lines side by side, so the lines
// counted twice), and the one-line split as two.
func TestExportImport_SplitRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")

	opened := types.NewDate(2024, time.January, 1)
	checking := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, opened)
	second := account.NewAccount("Second Checking", account.TypeChecking, "USD", types.ZeroMoney, opened)
	acctRepo := account.NewRepository(database)
	for _, a := range []*account.Account{checking, second} {
		if err := acctRepo.Create(t.Context(), a); err != nil {
			t.Fatalf("create account: %v", err)
		}
	}
	catRepo := category.NewRepository(database)
	food := category.NewCategory("Food", category.TypeExpense)
	home := category.NewCategory("Home", category.TypeExpense)
	for _, c := range []*category.Category{food, home} {
		if err := catRepo.Create(t.Context(), c); err != nil {
			t.Fatalf("create category: %v", err)
		}
	}
	shop := payee.NewPayee("Shop")
	if err := payee.NewRepository(database).Create(t.Context(), shop); err != nil {
		t.Fatalf("create payee: %v", err)
	}

	// The export lists the rows of a day newest first, so the purchase,
	// written first, comes in the file just after the split.
	svc := app.NewServices(database)
	day := types.MustParseDate("2024-03-01")
	purchase := transaction.NewTransaction(checking.ID, day, types.MustNewMoney("-25.00"))
	purchase.SetPayee(shop.ID)
	purchase.SetCategory(food.ID)
	if err := svc.Transaction.Create(t.Context(), purchase); err != nil {
		t.Fatalf("create purchase: %v", err)
	}
	split := transaction.NewTransaction(checking.ID, day, types.MustNewMoney("-100.00"))
	split.SetPayee(shop.ID)
	if err := svc.Transaction.CreateWithSplits(t.Context(), split, []*transaction.Split{
		transaction.NewSplit(split.ID, food.ID, types.MustNewMoney("-60.00")),
		transaction.NewSplit(split.ID, home.ID, types.MustNewMoney("-40.00")),
	}); err != nil {
		t.Fatalf("create split: %v", err)
	}
	oneLine := transaction.NewTransaction(checking.ID, types.MustParseDate("2024-03-02"), types.MustNewMoney("-7.00"))
	if err := svc.Transaction.CreateWithSplits(t.Context(), oneLine, []*transaction.Split{
		transaction.NewSplit(oneLine.ID, home.ID, types.MustNewMoney("-7.00")),
	}); err != nil {
		t.Fatalf("create one-line split: %v", err)
	}
	database.Close()

	exportPath := filepath.Join(tmpDir, "export.csv")
	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	if err := ExecuteWith([]string{"export", exportPath, "--file", dbPath, "--account", "Checking"}, stdout, stderr); err != nil {
		t.Fatalf("export: %v\n%s", err, stderr)
	}
	exported, err := os.ReadFile(exportPath)
	if err != nil {
		t.Fatalf("read export: %v", err)
	}
	rows := strings.Split(string(exported), "\n")
	last := slices.IndexFunc(rows, func(r string) bool { return strings.Contains(r, "Shop,Home,-40.00") })
	if last < 0 || last+1 >= len(rows) || !strings.Contains(rows[last+1], "Shop,Food,-25.00") {
		t.Fatalf("the purchase must come just after the split in the file:\n%s", exported)
	}
	stdout.Reset()
	if err := ExecuteWith([]string{
		"import", exportPath, "--file", dbPath, "--account", "Second Checking", "--confirm",
	}, stdout, stderr); err != nil {
		t.Fatalf("import: %v\n%s", err, stderr)
	}
	if !strings.Contains(stdout.String(), "Created:   3") {
		t.Fatalf("import output should show 3 created transactions:\n%s\nstderr:%s", stdout, stderr)
	}

	database, err = db.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatalf("reopen: %v", err)
	}
	defer database.Close()
	svc = app.NewServices(database)
	txns, err := svc.Transaction.ListByAccount(t.Context(), second.ID)
	if err != nil {
		t.Fatalf("list: %v", err)
	}
	var got []string
	for _, txn := range txns {
		lines, err := svc.Transaction.GetSplits(t.Context(), txn.ID)
		if err != nil {
			t.Fatalf("splits: %v", err)
		}
		s := txn.Amount.Decimal().StringFixed(2)
		for _, line := range lines {
			s += " " + line.Amount.Decimal().StringFixed(2)
		}
		got = append(got, s)
	}
	slices.Sort(got)
	want := []string{"-100.00 -60.00 -40.00", "-25.00", "-7.00 -7.00"}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("imported rows (amount, then lines) = %q, want %q", got, want)
	}
}

// TestImport_Windows1252Files imports a CSV, a QIF and an OFX file (SGML with
// CHARSET:1252, and XML with encoding windows-1252) saved in Windows-1252,
// and an SGML OFX file with CHARSET:1252 saved in UTF-8 (as banks often write
// it), with --confirm: each row must have the payee "Café Olé" and the memo
// "€5 “tip”". Before HIGH-32, the parse kept the bytes 0xE9, 0x80, 0x93 and
// 0x94, which are not UTF-8, and the dry-run failed for the whole file with
// "could not bind parameter".
func TestImport_Windows1252Files(t *testing.T) {
	files := map[string]string{
		"bank.csv": "Date,Amount,Payee,Category,Memo\r\n2024-03-01,-4.50,Caf\xe9 Ol\xe9,Dining,\x805 \x93tip\x94\r\n",
		"bank.qif": "!Type:Bank\r\nD03/01/2024\r\nT-4.50\r\nPCaf\xe9 Ol\xe9\r\nM\x805 \x93tip\x94\r\n^\r\n",
		"bank.ofx": "OFXHEADER:100\r\nDATA:OFXSGML\r\nVERSION:102\r\nENCODING:USASCII\r\nCHARSET:1252\r\n\r\n" +
			"<OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><BANKTRANLIST><STMTTRN><TRNTYPE>DEBIT<DTPOSTED>20240301<TRNAMT>-4.50" +
			"<FITID>F1<NAME>Caf\xe9 Ol\xe9<MEMO>\x805 \x93tip\x94</STMTTRN></BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>",
		"bank-utf8.ofx": "OFXHEADER:100\r\nDATA:OFXSGML\r\nVERSION:102\r\nENCODING:USASCII\r\nCHARSET:1252\r\n\r\n" +
			"<OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><BANKTRANLIST><STMTTRN><TRNTYPE>DEBIT<DTPOSTED>20240301<TRNAMT>-4.50" +
			"<FITID>F3<NAME>Café Olé<MEMO>€5 “tip”</STMTTRN></BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>",
		"bank2.ofx": "<?xml version=\"1.0\" encoding=\"windows-1252\"?>\n<?OFX OFXHEADER=\"200\" VERSION=\"220\"?>\n" +
			"<OFX><BANKTRANLIST><STMTTRN><DTPOSTED>20240301</DTPOSTED><TRNAMT>-4.50</TRNAMT><FITID>F2</FITID>" +
			"<NAME>Caf\xe9 Ol\xe9</NAME><MEMO>\x805 \x93tip\x94</MEMO></STMTTRN></BANKTRANLIST></OFX>",
	}
	for name, content := range files {
		t.Run(name, func(t *testing.T) {
			tmpDir := t.TempDir()
			database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")
			acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
			if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
				t.Fatalf("create account: %v", err)
			}
			database.Close()

			path := filepath.Join(tmpDir, name)
			if err := writeImportTestFile(path, content); err != nil {
				t.Fatalf("write file: %v", err)
			}
			stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
			if err := ExecuteWith([]string{"import", path, "--file", dbPath, "--account", "Checking", "--confirm"}, stdout, stderr); err != nil {
				t.Fatalf("import --confirm: %v\nstdout=%s\nstderr=%s", err, stdout, stderr)
			}

			reopened, err := db.Open(t.Context(), dbPath)
			if err != nil {
				t.Fatalf("reopen: %v", err)
			}
			defer reopened.Close()
			txns, err := transaction.NewRepository(reopened).ListByAccount(t.Context(), acct.ID)
			if err != nil {
				t.Fatalf("list rows: %v", err)
			}
			if len(txns) != 1 {
				t.Fatalf("got %d rows, want 1\nstdout=%s", len(txns), stdout)
			}
			p, err := payee.NewRepository(reopened).GetByID(t.Context(), txns[0].PayeeID.ID)
			if err != nil {
				t.Fatalf("read payee: %v", err)
			}
			if p.Name != "Café Olé" {
				t.Errorf("payee = %q, want %q", p.Name, "Café Olé")
			}
			if got := txns[0].Memo.String; got != "€5 “tip”" {
				t.Errorf("memo = %q, want %q", got, "€5 “tip”")
			}
		})
	}
}

// TestImport_UpdateDuplicatesAndFailedRows: --confirm with --update-duplicates
// clears the matched leg of a transfer on its own, leaves a matched reconciled
// row as it is, and refuses a split row whose line names a category that is
// not on file, and a split row with a transfer line to an account that is not
// on file. The summary counts each row once, and the command fails when a row
// is not imported (HIGH-33). Before, the leg and the reconciled row each
// failed the update with an error, the reconciled row also counted as
// updated, the split rows went in with a line dropped (here the validation
// of their splits refused them with no word of the cause), and the command
// exited 0.
func TestImport_UpdateDuplicatesAndFailedRows(t *testing.T) {
	dbPath, checking, savings := clitest.SetupTransferAccounts(t)
	database, err := db.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	svc := app.NewServices(database)
	if err := svc.Prepare(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := svc.Category.Create(t.Context(), category.NewCategory("Dining", category.TypeExpense)); err != nil {
		t.Fatal(err)
	}
	res, err := svc.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: checking.ID, ToAccountID: savings.ID, Date: types.NewDate(2024, time.March, 1), Amount: types.MustNewMoney("300.00"),
	})
	if err != nil {
		t.Fatal(err)
	}
	reconciled := transaction.NewTransaction(checking.ID, types.NewDate(2024, time.March, 2), types.MustNewMoney("-20.00"))
	reconciled.SetStatus(transaction.StatusReconciled)
	if err := svc.Transaction.Create(t.Context(), reconciled); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}

	qifPath := filepath.Join(t.TempDir(), "bank.qif")
	qif := "!Type:Bank\n" +
		"D03/01/2024\nT-300.00\n^\n" + // the transfer leg in Checking
		"D03/02/2024\nT-20.00\n^\n" + // the reconciled row
		"D03/03/2024\nT-30.00\nPNorthwind Market\nSDining\n$-10.00\nSMissing\n$-20.00\n^\n" +
		"D03/04/2024\nT-5.00\nPFourth Coffee\n^\n" +
		"D03/05/2024\nT-40.00\nSDining\n$-10.00\nS[Old Bank]\n$-30.00\n^\n" // a transfer line to an account that is not on file
	if err := writeImportTestFile(qifPath, qif); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err = ExecuteWith([]string{
		"import", qifPath, "--file", dbPath, "--account", "Checking", "--update-duplicates", "--confirm",
	}, stdout, stderr)
	if err == nil || !strings.Contains(err.Error(), "2 of 5 rows were not imported") {
		t.Fatalf("import --confirm error = %v, want 2 of 5 rows not imported", err)
	}
	out := stdout.String()
	if strings.Contains(out, "IMPORT COMPLETE:") {
		t.Errorf("the summary says IMPORT COMPLETE when rows failed:\n%s", out)
	}
	for _, want := range []string{
		"IMPORT INCOMPLETE: bank.qif → Checking",
		"Created:   1 new transactions",
		"Updated:   1 existing transactions",
		"Unchanged: 1 matched transactions",
		"Skipped:   0 duplicates",
		"Failed:    2 transactions (not imported)",
		`row 8: failed to build transaction: the category "Missing" of a split line is not on file`, // the line of the row in the file
		`row 20: failed to build transaction: a split line is a transfer to "Old Bank", which is not an account on file`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output does not contain %q:\n%s", want, out)
		}
	}

	reopened, err := db.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	txns := transaction.NewRepository(reopened)
	status := func(id types.ID) transaction.Status {
		t.Helper()
		txn, err := txns.GetByID(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		return txn.Status
	}
	if got := status(res.From.RowID); got != transaction.StatusCleared {
		t.Errorf("Checking leg = %s, want cleared", got)
	}
	if got := status(res.To.RowID); got != transaction.StatusUncleared {
		t.Errorf("Savings leg = %s, want uncleared: each side clears on its own", got)
	}
	if got := status(reconciled.ID); got != transaction.StatusReconciled {
		t.Errorf("reconciled row = %s, want reconciled", got)
	}
	rows, err := txns.ListByAccount(t.Context(), checking.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 3 {
		t.Errorf("Checking has %d rows, want the leg, the reconciled row and the new plain row", len(rows))
	}
	// Rows were written, so the import took an auto-backup.
	if backups, err := backup.ListBackups(dbPath); err != nil || len(backups) == 0 {
		t.Errorf("auto-backups = %d (%v), want one after an import that wrote rows", len(backups), err)
	}
}

// TestImport_NothingWrittenTakesNoBackup: when each row fails, the import
// writes nothing, so it takes no auto-backup, which would only push an older
// backup out of the retention, and the summary says IMPORT INCOMPLETE (from
// the review of HIGH-33).
func TestImport_NothingWrittenTakesNoBackup(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	database.Close()
	csvPath := filepath.Join(tmpDir, "import.csv")
	// Both rows are dated before the account opens.
	if err := writeImportTestFile(csvPath, "Date,Amount,Payee\n2023-12-30,-5.00,Fourth Coffee\n2023-12-31,-6.00,Fourth Coffee\n"); err != nil {
		t.Fatal(err)
	}

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	err := ExecuteWith([]string{"import", csvPath, "--file", dbPath, "--account", "Checking", "--confirm"}, stdout, stderr)
	if err == nil || !strings.Contains(err.Error(), "2 of 2 rows were not imported") {
		t.Fatalf("import --confirm error = %v, want 2 of 2 rows not imported", err)
	}
	if out := stdout.String(); !strings.Contains(out, "IMPORT INCOMPLETE: import.csv → Checking") || !strings.Contains(out, "Created:   0") {
		t.Errorf("summary = %s, want IMPORT INCOMPLETE and no row created", out)
	}
	if backups, err := backup.ListBackups(dbPath); err != nil || len(backups) != 0 {
		t.Errorf("auto-backups = %d (%v), want none after an import that wrote nothing", len(backups), err)
	}
}

// TestImport_ListsCategoriesNotOnFile: a row that names a category that is
// not on file goes in with no category, as before, but the preview and the
// result now list each such name with its row count. Before, nothing said so.
func TestImport_ListsCategoriesNotOnFile(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.MustNewMoney("1000"), types.NewDate(2000, time.January, 1))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	food := category.NewCategory("Food", category.TypeExpense)
	if err := category.NewRepository(database).Create(t.Context(), food); err != nil {
		t.Fatalf("create category: %v", err)
	}
	database.Close()

	csvPath := filepath.Join(tmpDir, "import.csv")
	csvContent := "Date,Amount,Payee,Category\n" +
		"2024-03-01,-50.00,Fourth Coffee,Fuel\n" +
		"2024-03-02,-20.00,Fourth Coffee,Food\n" +
		"2024-03-03,-30.00,Fourth Coffee,Fuel\n" +
		"2024-03-04,-10.00,Fourth Coffee,Gifts:Cards\n"
	if err := writeImportTestFile(csvPath, csvContent); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		args []string
		verb string
	}{
		{nil, "will be created"},
		{[]string{"--confirm"}, "were created"},
	} {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		args := append([]string{"import", csvPath, "--file", dbPath, "--account", "Checking"}, tc.args...)
		if err := ExecuteWith(args, stdout, stderr); err != nil {
			t.Fatalf("import %v: %v\nstderr=%s", tc.args, err, stderr)
		}
		want := "\nCategories not on file: 2 (their rows " + tc.verb + " with no category)\n" +
			"  Fuel (2 rows)\n  Gifts:Cards (1 row)\n"
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("import %v output does not hold %q:\n%s", tc.args, want, stdout)
		}
	}

	database, err := db.Open(t.Context(), dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	txns, err := transaction.NewRepository(database).ListByAccount(t.Context(), acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(txns) != 4 {
		t.Fatalf("rows = %d, want 4: a category not on file does not stop a row", len(txns))
	}
	for _, txn := range txns {
		if wantCat := txn.Amount.Equal(types.MustNewMoney("-20.00")); txn.CategoryID.Valid != wantCat {
			t.Errorf("row %s: category %v, want one only on the Food row", txn.Amount, txn.CategoryID)
		}
	}
}

// TestExportImport_QIFTransferBetweenAccounts: a QIF export of all accounts
// asks for the source account on import, and a transfer in it comes back as
// one transfer: the import of the second account finds its leg on file. A
// row that names an account that is not on file goes in as a plain row, and the
// summary lists the account (MED-16).
func TestExportImport_QIFTransferBetweenAccounts(t *testing.T) {
	run := func(args ...string) (string, error) {
		stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
		err := ExecuteWith(args, stdout, stderr)
		return stdout.String(), err
	}
	mustRun := func(args ...string) string {
		t.Helper()
		out, err := run(args...)
		if err != nil {
			t.Fatalf("%v: %v\n%s", args, err, out)
		}
		return out
	}

	source, _, _ := clitest.SetupTransferAccounts(t)
	mustRun("transfer", "add", "--file", source, "--from", "Checking", "--to", "Savings", "--amount", "300", "--date", "2024-03-01")
	qifPath := filepath.Join(t.TempDir(), "all.qif")
	mustRun("export", qifPath, "--file", source)

	target, checking, savings := clitest.SetupTransferAccounts(t)
	if _, err := run("import", qifPath, "--file", target, "--account", "Checking", "--confirm"); err == nil ||
		!strings.Contains(err.Error(), "transactions for 2 accounts: Checking, Savings") {
		t.Fatalf("import with no --source-account: %v, want an error that lists both accounts", err)
	}
	out := mustRun("import", qifPath, "--file", target, "--account", "Checking", "--source-account", "Checking", "--confirm")
	if !strings.Contains(out, "Created:   1 new") {
		t.Errorf("first import:\n%s", out)
	}
	out = mustRun("import", qifPath, "--file", target, "--account", "Savings", "--source-account", "Savings", "--confirm")
	if !strings.Contains(out, "Created:   0 new") || !strings.Contains(out, "Unchanged: 1 matched") {
		t.Errorf("second import:\n%s", out)
	}

	plainPath := filepath.Join(t.TempDir(), "plain.qif")
	if err := writeImportTestFile(plainPath, "!Type:Bank\nD03/02/2024\nT-7.00\nL[Old Bank]\n^\n"); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{}, {"--confirm"}} {
		out = mustRun(append([]string{"import", plainPath, "--file", target, "--account", "Checking"}, args...)...)
		if !strings.Contains(out, "Transfer accounts not on file: 1") || !strings.Contains(out, "  Old Bank (1 row)") {
			t.Errorf("import %v does not list the account:\n%s", args, out)
		}
	}

	database, err := db.Open(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	txns := transaction.NewRepository(database)
	inChecking, err := txns.ListByAccount(t.Context(), checking.ID)
	if err != nil {
		t.Fatal(err)
	}
	inSavings, err := txns.ListByAccount(t.Context(), savings.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(inChecking) != 2 || len(inSavings) != 1 || !inSavings[0].TransferID.Valid {
		t.Fatalf("Checking has %d rows and Savings %d; want the transfer once and one plain row", len(inChecking), len(inSavings))
	}
}

// TestImport_DryRunListsTheRefusedRows: the dry run shows each row that the
// import will refuse, with its reason, and counts it nowhere else. Before, it
// counted such a row as a row that it will create, and only --confirm showed
// the refusal (MED-25). --confirm then refuses the same rows.
func TestImport_DryRunListsTheRefusedRows(t *testing.T) {
	tmpDir := t.TempDir()
	database, dbPath := dbtest.NewFileIn(t, tmpDir, "test.tdb")
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, time.January, 1))
	if err := account.NewRepository(database).Create(t.Context(), acct); err != nil {
		t.Fatal(err)
	}
	database.Close()
	csvPath := filepath.Join(tmpDir, "import.csv")
	csv := "Date,Amount,Payee\n" +
		"2024-03-01,-5.00,Fourth Coffee\n" +
		"2023-03-02,-80.00,Contoso Power\n" +
		"2024-03-03,-12.00," + strings.Repeat("x", payee.MaxNameLength+1) + "\n"
	if err := writeImportTestFile(csvPath, csv); err != nil {
		t.Fatal(err)
	}
	early := `row 3: ` + (&account.DateBeforeOpeningError{
		AccountName: "Checking", OpeningDate: acct.OpeningDate, Date: types.NewDate(2023, time.March, 2),
	}).Error()

	stdout, stderr := &bytes.Buffer{}, &bytes.Buffer{}
	args := []string{"import", csvPath, "--file", dbPath, "--account", "Checking"}
	if err := ExecuteWith(args, stdout, stderr); err != nil {
		t.Fatalf("dry run: %v\nstderr=%s", err, stderr)
	}
	for _, want := range []string{
		"  New:        1 transactions (will be created)\n",
		"  Refused:    2 transactions (will not be imported)\n",
		"\nRefused rows: 2 (will not be imported)\n  - " + early + "\n  - row 4: invalid payee: name: must be at most 255 characters\n",
		"New payees: 1 (will be created)\n  Fourth Coffee\n",
		"Total amount: $-5.00\n",
	} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("the dry run does not show %q:\n%s", want, stdout)
		}
	}

	stdout.Reset()
	err := ExecuteWith(append(args, "--confirm"), stdout, stderr)
	if err == nil || !strings.Contains(err.Error(), "2 of 3 rows were not imported") {
		t.Errorf("import --confirm error = %v, want 2 of 3 rows not imported", err)
	}
	if strings.Contains(stdout.String(), "Refused") || !strings.Contains(stdout.String(), "Failed:    2 transactions (not imported)\n") {
		t.Errorf("the result does not show the 2 rows as failed only:\n%s", stdout)
	}
}
