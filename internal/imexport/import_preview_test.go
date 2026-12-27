package imexport_test

import (
	"database/sql"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// dumpTables gives every row of every table of the file, in a fixed order, so
// that two dumps are equal exactly when the file holds the same data.
func dumpTables(t *testing.T, database *db.DB) string {
	t.Helper()
	conn := database.Conn()
	names, err := conn.QueryContext(t.Context(), `SELECT table_name FROM duckdb_tables() WHERE NOT internal ORDER BY table_name`)
	if err != nil {
		t.Fatalf("list tables: %v", err)
	}
	var tables []string
	for names.Next() {
		var name string
		if err := names.Scan(&name); err != nil {
			t.Fatalf("scan table name: %v", err)
		}
		tables = append(tables, name)
	}
	if err := names.Close(); err != nil {
		t.Fatalf("list tables: %v", err)
	}

	var b strings.Builder
	for _, table := range tables {
		fmt.Fprintf(&b, "== %s\n", table)
		dumpRows(t, conn, table, &b)
	}
	return b.String()
}

func dumpRows(t *testing.T, conn *sql.DB, table string, b *strings.Builder) {
	t.Helper()
	rows, err := conn.QueryContext(t.Context(), fmt.Sprintf(`SELECT * FROM "%s" ORDER BY ALL`, table))
	if err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	defer rows.Close()
	cols, err := rows.Columns()
	if err != nil {
		t.Fatalf("columns of %s: %v", table, err)
	}
	vals := make([]any, len(cols))
	ptrs := make([]any, len(cols))
	for i := range vals {
		ptrs[i] = &vals[i]
	}
	for rows.Next() {
		if err := rows.Scan(ptrs...); err != nil {
			t.Fatalf("scan %s: %v", table, err)
		}
		fmt.Fprintf(b, "%v\n", vals)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
}

// isRowsFailed reports whether err is what Execute returns when failed rows
// were not written: nil for none, else a *RowsFailedError that counts them.
func isRowsFailed(err error, failed int) bool {
	if failed == 0 {
		return err == nil
	}
	e, ok := errors.AsType[*imexport.RowsFailedError](err)
	return ok && e.Failed == failed
}

// importEnv is a file with one checking account that opens on openDate, and
// the import pipeline that the CLI and the TUI build on it.
type importEnv struct {
	db       *db.DB
	svc      *app.Services
	acct     *account.Account
	importer *imexport.ImportService
}

var openDate = types.NewDate(2024, 1, 1)

func newImportEnv(t *testing.T) *importEnv {
	t.Helper()
	database := dbtest.New(t)
	svc := app.NewServices(database)
	if err := svc.Prepare(t.Context()); err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	acct := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, openDate)
	if err := svc.Account.Create(t.Context(), acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	return &importEnv{
		db:   database,
		svc:  svc,
		acct: acct,
		importer: imexport.NewImportService(
			imexport.NewServiceAccountResolver(svc.Account),
			imexport.NewServiceCategoryResolver(svc.Category),
			imexport.NewServicePayeeFinder(svc.Payee),
			imexport.NewServiceTransactionStore(svc.Transaction, svc.Payee),
			imexport.NewServiceTransactionCreator(database, svc.Transaction, svc.Payee, svc.Transfer),
		),
	}
}

func (e *importEnv) createPayee(t *testing.T, name string, defaultCategory types.NullableID) *payee.Payee {
	t.Helper()
	p := payee.NewPayee(name)
	p.DefaultCategoryID = defaultCategory
	if err := payee.NewRepository(e.db).Create(t.Context(), p); err != nil {
		t.Fatalf("create payee %q: %v", name, err)
	}
	return p
}

func (e *importEnv) payeeNames(t *testing.T) []string {
	t.Helper()
	payees, err := e.svc.Payee.List(t.Context())
	if err != nil {
		t.Fatalf("list payees: %v", err)
	}
	names := make([]string, 0, len(payees))
	for _, p := range payees {
		names = append(names, p.Name)
	}
	slices.Sort(names)
	return names
}

// The payee names that the property test imports. Each resolves by a fixed
// rule from the payees that a case puts on file (see the model in
// TestImport_PreviewWritesNothing_Property).
const (
	coffeeName      = "Fourth Coffee"
	coffeeLower     = "fourth coffee" // a name is exact: this is a payee of its own
	powerName       = "Contoso Power"
	powerAliasInput = "CONTOSO PWR 0042" // found by the alias "contoso" (starts with)
	marketName      = "Northwind Market"
	booksName       = "Litware Books"
)

// TestImport_PreviewWritesNothing_Property checks, on random files, that a
// preview writes nothing (HIGH-29) and that the confirm then writes what the
// preview showed. Each case puts a random set of payees on file (some with a
// default category, one with an alias), and some rows in the account with a
// bank reference ID. It imports random records: payees on file, found by the
// alias, or not on file (one name in two cases), or no payee; a category, an
// unknown category or none; some with splits; some with a bank reference ID of
// a row on file (a duplicate); and some dated before the account's opening
// date, which the confirm refuses. It runs the preview with a random duplicate
// handling.
//
// The preview must leave every table as it was (a cancel writes nothing), and
// mark each row's payee as a model gives it: on file, or new. NewPayees must
// list the names of the new payees of the rows that the confirm creates, once
// each, in the order of their first row. The confirm must create each such
// payee once, and only when a row that names it is written: a refused row
// leaves no new payee. Each written row must have its payee.
func TestImport_PreviewWritesNothing_Property(t *testing.T) {
	var (
		sawNew, sawAlias, sawShared, sawRefusedAlone, sawSkippedNew, sawSplitNew int
	)
	for seed := range uint64(40) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 29))
			e := newImportEnv(t)

			// Categories that records name.
			dining := category.NewCategory("Dining", category.TypeExpense)
			utilities := category.NewCategory("Utilities", category.TypeExpense)
			for _, c := range []*category.Category{dining, utilities} {
				if err := e.svc.Category.Create(t.Context(), c); err != nil {
					t.Fatalf("create category: %v", err)
				}
			}
			coffeeCat := category.NewSubcategory("Coffee", dining.ID, category.TypeExpense)
			if err := e.svc.Category.Create(t.Context(), coffeeCat); err != nil {
				t.Fatalf("create category: %v", err)
			}
			categoryNames := []string{"", "Dining:Coffee", "Utilities", "Missing", "Dining:Missing"}

			// The model: the payee that each name finds, by its name or an alias.
			found := map[string]*payee.Payee{}
			for _, name := range []string{coffeeName, powerName, marketName} {
				if r.IntN(2) == 0 {
					continue
				}
				var def types.NullableID
				if r.IntN(2) == 0 {
					def = types.NullableID{ID: utilities.ID, Valid: true}
				}
				found[name] = e.createPayee(t, name, def)
			}
			if p := found[powerName]; p != nil && r.IntN(3) > 0 {
				if _, err := e.svc.Payee.AddAlias(t.Context(), p.ID, "contoso", payee.MatchTypeStartsWith); err != nil {
					t.Fatalf("create alias: %v", err)
				}
				found[powerAliasInput] = p
			}

			// Rows on file with a bank reference ID, for duplicates.
			fitIDs := []string{"FIT-A", "FIT-B"}
			for i, fit := range fitIDs {
				txn := transaction.NewTransaction(e.acct.ID, types.NewDate(2024, 1, 10+i), types.MustNewMoney("-10.00"))
				txn.SetBankReferenceID(fit)
				if err := e.svc.Transaction.Create(t.Context(), txn); err != nil {
					t.Fatalf("create row on file: %v", err)
				}
			}

			// The records.
			payeeNames := []string{"", coffeeName, coffeeLower, powerName, powerAliasInput, marketName, booksName}
			n := 1 + r.IntN(8)
			records := make([]imexport.ImportRecord, n)
			for i := range records {
				amount := types.MustNewMoney(fmt.Sprintf("-%d.%02d", 1+r.IntN(200), r.IntN(100)))
				rec := imexport.ImportRecord{
					Date:       openDate.AddDays(r.IntN(70) - 10),
					Payee:      payeeNames[r.IntN(len(payeeNames))],
					Category:   categoryNames[r.IntN(len(categoryNames))],
					Amount:     amount,
					Memo:       fmt.Sprintf("imp-%d", i),
					SourceLine: i + 2,
				}
				if r.IntN(4) == 0 {
					first := types.MustNewMoney("-1.00")
					rec.Category = ""
					rec.Splits = []imexport.ImportSplit{
						{Category: "Dining:Coffee", Amount: first},
						{Category: "Utilities", Amount: amount.Sub(first)},
					}
				}
				if r.IntN(4) == 0 {
					rec.BankReferenceID = fitIDs[r.IntN(len(fitIDs))]
				}
				records[i] = rec
			}
			handling := []imexport.DuplicateHandling{
				imexport.DuplicateHandlingNone, imexport.DuplicateHandlingSkip, imexport.DuplicateHandlingUpdate,
			}[r.IntN(3)]

			before := dumpTables(t, e.db)
			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
				imexport.ImportOptions{DuplicateHandling: handling})
			if err != nil {
				t.Fatalf("PreviewRecords: %v", err)
			}
			if after := dumpTables(t, e.db); after != before {
				t.Fatalf("the preview wrote to the file:\nbefore:\n%s\nafter:\n%s", before, after)
			}
			if len(result.Rows) != n {
				t.Fatalf("rows = %d, want %d", len(result.Rows), n)
			}

			// The payee of each row, and the new payees, against the model.
			var wantNew []string
			namedBy := map[string]int{} // a new payee -> the rows that create it
			created := map[int]bool{}   // the rows that the confirm writes
			refusedNames := map[string]bool{}
			for i, row := range result.Rows {
				name := row.Record.Payee
				p := found[name]
				switch {
				case name == "":
					if row.NewPayee || row.PayeeID.Valid {
						t.Errorf("row %d with no payee: NewPayee=%v PayeeID=%v", i, row.NewPayee, row.PayeeID)
					}
				case p != nil:
					if row.NewPayee || !row.PayeeID.Valid || row.PayeeID.ID != p.ID {
						t.Errorf("row %d %q: NewPayee=%v PayeeID=%v, want payee %q on file", i, name, row.NewPayee, row.PayeeID, p.Name)
					}
					if name == powerAliasInput {
						sawAlias++
					}
				default:
					if !row.NewPayee || row.PayeeID.Valid {
						t.Errorf("row %d %q: NewPayee=%v PayeeID=%v, want a new payee", i, name, row.NewPayee, row.PayeeID)
					}
				}
				creates := row.Action == imexport.ImportActionNew || row.Action == imexport.ImportActionReview
				if !creates && row.NewPayee {
					sawSkippedNew++
				}
				if !creates {
					continue
				}
				if !row.Record.Date.Before(openDate) {
					created[i] = true
				}
				if refused := row.Refusal != nil; refused == created[i] {
					t.Errorf("row %d dated %s: Refusal = %v", i, row.Record.Date, row.Refusal)
				}
				if row.NewPayee && !created[i] {
					refusedNames[name] = true
				}
				if row.NewPayee && created[i] {
					if !slices.Contains(wantNew, name) {
						wantNew = append(wantNew, name)
					}
					namedBy[name]++
					if row.Record.IsSplit() {
						sawSplitNew++
					}
				}
			}
			for name := range refusedNames {
				if namedBy[name] == 0 {
					sawRefusedAlone++
				}
			}
			if got := result.NewPayees(); !slices.Equal(got, wantNew) {
				t.Errorf("NewPayees() = %q, want %q", got, wantNew)
			}
			if len(wantNew) > 0 {
				sawNew++
			}

			// A second preview gives the same result: the first one created nothing.
			again, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
				imexport.ImportOptions{DuplicateHandling: handling})
			if err != nil {
				t.Fatalf("second PreviewRecords: %v", err)
			}
			if got := again.NewPayees(); !slices.Equal(got, wantNew) {
				t.Errorf("second preview NewPayees() = %q, want %q", got, wantNew)
			}

			// The confirm.
			namesBefore := e.payeeNames(t)
			refused := 0
			for i, row := range result.Rows {
				if (row.Action == imexport.ImportActionNew || row.Action == imexport.ImportActionReview) && !created[i] {
					refused++
				}
			}
			if err := e.importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, refused) {
				t.Fatalf("Execute: %v, want %d rows refused", err, refused)
			}
			wantNames := slices.Clone(namesBefore)
			for _, name := range wantNew {
				if namedBy[name] > 1 {
					sawShared++
				}
				wantNames = append(wantNames, name)
			}
			slices.Sort(wantNames)
			if got := e.payeeNames(t); !slices.Equal(got, wantNames) {
				t.Errorf("payees after the confirm = %q, want %q", got, wantNames)
			}
			if result.Created != len(created) {
				t.Errorf("Created = %d, want %d (errors: %q)", result.Created, len(created), result.Errors)
			}

			// Each written row has its payee; a refused row is not written.
			txns, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
			if err != nil {
				t.Fatalf("list rows: %v", err)
			}
			byMemo := map[string]*transaction.Transaction{}
			for _, txn := range txns {
				if txn.Memo.Valid {
					byMemo[txn.Memo.String] = txn
				}
			}
			for i, row := range result.Rows {
				txn := byMemo[fmt.Sprintf("imp-%d", i)]
				if !created[i] {
					if txn != nil {
						t.Errorf("row %d (%s, %v) was written, want refused or not created", i, row.Record.Date, row.Action)
					}
					continue
				}
				if txn == nil {
					t.Errorf("row %d was not written", i)
					continue
				}
				wantPayee := ""
				switch name := row.Record.Payee; {
				case name == "":
				case found[name] != nil:
					wantPayee = found[name].Name
				default:
					wantPayee = name
				}
				gotPayee := ""
				if txn.PayeeID.Valid {
					p, err := e.svc.Payee.GetByID(t.Context(), txn.PayeeID.ID)
					if err != nil {
						t.Fatalf("read payee of row %d: %v", i, err)
					}
					gotPayee = p.Name
				}
				if gotPayee != wantPayee {
					t.Errorf("row %d payee = %q, want %q", i, gotPayee, wantPayee)
				}
			}
		})
	}
	// Each case that the fix depends on must come up.
	for name, n := range map[string]int{
		"a new payee":                              sawNew,
		"a payee found by an alias":                sawAlias,
		"a new payee that two written rows name":   sawShared,
		"a new payee whose only rows are refused":  sawRefusedAlone,
		"a new payee on a row that is not created": sawSkippedNew,
		"a new payee on a split row":               sawSplitNew,
	} {
		if n == 0 {
			t.Errorf("no case had %s", name)
		}
	}
}

// TestImport_RefusedRowLeavesNoNewPayee: the confirm creates a new payee in
// the database transaction of its row, so a row that is refused leaves no
// payee, and the next row that names it creates it once.
func TestImport_RefusedRowLeavesNoNewPayee(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("split=%v", split), func(t *testing.T) {
			e := newImportEnv(t)
			cat := category.NewCategory("Dining", category.TypeExpense)
			if err := e.svc.Category.Create(t.Context(), cat); err != nil {
				t.Fatal(err)
			}
			record := func(date types.Date, memo string) imexport.ImportRecord {
				rec := imexport.ImportRecord{Date: date, Payee: "Fourth Coffee", Amount: types.MustNewMoney("-4.50"), Memo: memo}
				if split {
					rec.Splits = []imexport.ImportSplit{
						{Category: "Dining", Amount: types.MustNewMoney("-4.00")},
						{Category: "Dining", Amount: types.MustNewMoney("-0.50")},
					}
				}
				return rec
			}
			records := []imexport.ImportRecord{
				record(openDate.AddDays(-1), "refused"), // before the opening date
				record(openDate, "first"),
				record(openDate.AddDays(1), "second"),
			}
			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records[:1]}, e.acct.ID, imexport.ImportOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, 1) {
				t.Fatalf("Execute: %v, want 1 row refused", err)
			}
			if result.Created != 0 || len(result.Errors) != 1 {
				t.Fatalf("Created = %d, Errors = %q; want the row refused", result.Created, result.Errors)
			}
			if _, err := payee.NewRepository(e.db).GetByName(t.Context(), "Fourth Coffee"); err == nil {
				t.Fatal("a refused row left its new payee")
			}

			result, err = e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{})
			if err != nil {
				t.Fatal(err)
			}
			if err := e.importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, 1) {
				t.Fatalf("Execute: %v, want 1 row refused", err)
			}
			if result.Created != 2 || len(result.Errors) != 1 {
				t.Fatalf("Created = %d, Errors = %q; want 2 rows and 1 refusal", result.Created, result.Errors)
			}
			names := e.payeeNames(t)
			if n := len(slices.DeleteFunc(slices.Clone(names), func(n string) bool { return n != "Fourth Coffee" })); n != 1 {
				t.Errorf("payees = %q, want one Fourth Coffee", names)
			}
		})
	}
}

// TestServiceResolvers_NotFoundIsNilAndAFailedReadIsAnError: the adapters only
// read. A name that names nothing gives the nil ID and no error; a failed read
// is an error, which the preview returns, so it does not show a payee on file
// as new, or a row with no category when the category is on file.
func TestServiceResolvers_NotFoundIsNilAndAFailedReadIsAnError(t *testing.T) {
	e := newImportEnv(t)
	cat := category.NewCategory("Dining", category.TypeExpense)
	if err := e.svc.Category.Create(t.Context(), cat); err != nil {
		t.Fatal(err)
	}

	cats := imexport.NewServiceCategoryResolver(e.svc.Category)
	for _, name := range []string{"Missing", "Missing:Coffee", "Dining:Missing"} {
		id, err := cats.ResolveCategoryByName(t.Context(), name)
		if err != nil || !id.IsNil() {
			t.Errorf("ResolveCategoryByName(%q) = %v, %v; want the nil ID and no error", name, id, err)
		}
	}
	payees := imexport.NewServicePayeeFinder(e.svc.Payee)
	if id, def, err := payees.FindPayee(t.Context(), "Nobody"); err != nil || !id.IsNil() || def.Valid {
		t.Errorf("FindPayee(Nobody) = %v, %v, %v; want the nil ID and no error", id, def, err)
	}

	closed := dbtest.Closed(t)
	brokenCats := imexport.NewServiceCategoryResolver(e.svc.Category.InTx(closed))
	for _, name := range []string{"Dining", "Dining:Coffee"} {
		if _, err := brokenCats.ResolveCategoryByName(t.Context(), name); err == nil {
			t.Errorf("ResolveCategoryByName(%q) on a failed read: no error", name)
		}
	}
	brokenPayees := imexport.NewServicePayeeFinder(e.svc.Payee.InTx(closed))
	if _, _, err := brokenPayees.FindPayee(t.Context(), "Fourth Coffee"); err == nil {
		t.Error("FindPayee on a failed read: no error")
	}

	records := []imexport.ImportRecord{{Date: openDate, Payee: "Fourth Coffee", Category: "Dining", Amount: types.MustNewMoney("-1.00")}}
	store := imexport.NewServiceTransactionStore(e.svc.Transaction, e.svc.Payee)
	creator := imexport.NewServiceTransactionCreator(e.db, e.svc.Transaction, e.svc.Payee, e.svc.Transfer)
	for name, importer := range map[string]*imexport.ImportService{
		"payee":    imexport.NewImportService(nil, cats, brokenPayees, store, creator),
		"category": imexport.NewImportService(nil, brokenCats, payees, store, creator),
	} {
		if _, err := importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{}); err == nil {
			t.Errorf("a preview with a failed %s read gave no error", name)
		}
	}
}

// TestExecute_SplitCategoryReadErrorFailsTheRow: Execute finds the category
// of each split line. A failed read fails the row, which writes nothing: it
// used to drop the line, so the row was written without its splits, as a
// plain row with no category (found in the review of HIGH-29). A category
// that is not on file also fails the row now (HIGH-33). The other rows of the
// import still go in.
func TestExecute_SplitCategoryReadErrorFailsTheRow(t *testing.T) {
	e := newImportEnv(t)
	cat := category.NewCategory("Dining", category.TypeExpense)
	if err := e.svc.Category.Create(t.Context(), cat); err != nil {
		t.Fatal(err)
	}
	records := []imexport.ImportRecord{
		{
			Date: openDate, Payee: "Fourth Coffee", Amount: types.MustNewMoney("-4.50"), Memo: "split", SourceLine: 2,
			Splits: []imexport.ImportSplit{
				{Category: "Dining", Amount: types.MustNewMoney("-4.00")},
				{Category: "Dining", Amount: types.MustNewMoney("-0.50")},
			},
		},
		{Date: openDate, Payee: "Contoso Power", Amount: types.MustNewMoney("-80.00"), Memo: "plain", SourceLine: 3},
	}
	// The preview does not read the categories of split lines, so only
	// Execute meets the failed read.
	importer := imexport.NewImportService(
		nil,
		imexport.NewServiceCategoryResolver(e.svc.Category.InTx(dbtest.Closed(t))),
		imexport.NewServicePayeeFinder(e.svc.Payee),
		imexport.NewServiceTransactionStore(e.svc.Transaction, e.svc.Payee),
		imexport.NewServiceTransactionCreator(e.db, e.svc.Transaction, e.svc.Payee, e.svc.Transfer),
	)
	result, err := importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{})
	if err != nil {
		t.Fatalf("PreviewRecords: %v", err)
	}
	if err := importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, 1) {
		t.Fatalf("Execute: %v, want 1 row refused", err)
	}
	if result.Created != 1 || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "row 2:") {
		t.Fatalf("Created = %d, Errors = %q; want the plain row and a refusal of row 2", result.Created, result.Errors)
	}
	txns, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(txns) != 1 || txns[0].Memo.String != "plain" {
		t.Fatalf("rows = %d, want only the plain row", len(txns))
	}
	if names := e.payeeNames(t); slices.Contains(names, "Fourth Coffee") {
		t.Errorf("the refused split row left its new payee: %q", names)
	}
}
