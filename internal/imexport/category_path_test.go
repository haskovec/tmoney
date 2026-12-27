package imexport_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// TestServiceCategoryResolver_PathRule: the import reads a category by its
// full path, by the rule of the CLI (category.MatchPath). A top-level name
// that holds a ':' resolves (the old resolver took the text before the first
// ':' as a parent, so the row was imported with no category), spaces around
// the ':' are ignored, a bare subcategory name is not a path, and a path that
// two categories have is refused, not given to the first one.
func TestServiceCategoryResolver_PathRule(t *testing.T) {
	e := newImportEnv(t)
	// The repository writes the names with a ':', which the service now
	// refuses: a file can hold such a name from before that rule.
	repo := category.NewRepository(e.db)
	create := func(c *category.Category) types.ID {
		t.Helper()
		if err := repo.Create(t.Context(), c); err != nil {
			t.Fatalf("create %q: %v", c.Name, err)
		}
		return c.ID
	}
	dining := category.NewCategory("Dining", category.TypeExpense)
	create(dining)
	coffee := create(category.NewSubcategory("Coffee", dining.ID, category.TypeExpense))
	airTop := create(category.NewCategory("Travel:Air", category.TypeExpense))
	bills := category.NewCategory("Bills", category.TypeExpense)
	create(bills)
	create(category.NewSubcategory("Card", bills.ID, category.TypeExpense))
	billsCard := category.NewCategory("Bills:Card", category.TypeExpense)
	create(billsCard)

	cats := imexport.NewServiceCategoryResolver(e.svc.Category)
	for name, want := range map[string]types.ID{
		"Dining:Coffee":     coffee,
		" Dining : Coffee ": coffee,
		"Travel:Air":        airTop,
		"Coffee":            {},
	} {
		got, err := cats.ResolveCategoryByName(t.Context(), name)
		if err != nil || got != want {
			t.Errorf("ResolveCategoryByName(%q) = %v, %v; want %v", name, got, err, want)
		}
	}

	_, err := cats.ResolveCategoryByName(t.Context(), "Bills:Card")
	amb, ok := errors.AsType[*imexport.AmbiguousCategoryError](err)
	if !ok || amb.Count != 2 || amb.Category != "Bills:Card" {
		t.Fatalf("ResolveCategoryByName(Bills:Card) error = %v, want an AmbiguousCategoryError of 2 categories", err)
	}
	if want := `2 categories have the path "Bills:Card"; rename one of them, then import the row again`; err.Error() != want {
		t.Errorf("error = %q, want %q", err, want)
	}
}

// TestImport_AmbiguousCategoryRefusesTheRowAlone: a plain row whose category
// is the path of two categories is refused alone, in Execute, as a split row
// with such a line is; the preview does not fail, and the other rows go in.
// Before, the plain row failed the whole preview, even when it was a
// duplicate that --skip-duplicates skips (review of PR #238).
func TestImport_AmbiguousCategoryRefusesTheRowAlone(t *testing.T) {
	e := newImportEnv(t)
	// The repository writes "Bills:Card", which the service now refuses: a
	// file can hold such a name from before that rule.
	repo := category.NewRepository(e.db)
	bills := category.NewCategory("Bills", category.TypeExpense)
	for _, c := range []*category.Category{
		bills,
		category.NewSubcategory("Card", bills.ID, category.TypeExpense),
		category.NewCategory("Bills:Card", category.TypeExpense),
	} {
		if err := repo.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	onFile := transaction.NewTransaction(e.acct.ID, openDate.AddDays(5), types.MustNewMoney("-10.00"))
	onFile.SetBankReferenceID("FIT-A")
	if err := e.svc.Transaction.Create(t.Context(), onFile); err != nil {
		t.Fatal(err)
	}
	records := []imexport.ImportRecord{
		{Date: openDate.AddDays(5), Amount: types.MustNewMoney("-10.00"), Category: "Bills:Card", BankReferenceID: "FIT-A", SourceLine: 2},
		{Date: openDate.AddDays(6), Amount: types.MustNewMoney("-11.00"), Category: "Bills:Card", SourceLine: 3},
		{Date: openDate.AddDays(7), Amount: types.MustNewMoney("-12.00"), Category: "Bills", SourceLine: 4},
		{Date: openDate.AddDays(8), Amount: types.MustNewMoney("-13.00"), SourceLine: 5,
			Splits: []imexport.ImportSplit{{Category: "Bills:Card", Amount: types.MustNewMoney("-13.00")}}},
	}
	result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
		imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingSkip})
	if err != nil {
		t.Fatalf("PreviewRecords: %v; want a preview, with the ambiguous rows refused in Execute", err)
	}
	if result.Rows[0].Action != imexport.ImportActionSkip {
		t.Fatalf("row 2 action = %s, want skip", result.Rows[0].Action)
	}

	err = e.importer.Execute(t.Context(), result, e.acct.ID)
	if failed, ok := errors.AsType[*imexport.RowsFailedError](err); !ok || failed.Failed != 2 {
		t.Fatalf("Execute error = %v, want 2 rows failed", err)
	}
	if result.Created != 1 || result.Skipped != 1 || len(result.Errors) != 2 {
		t.Fatalf("created %d, skipped %d, errors %q; want 1, 1 and two errors", result.Created, result.Skipped, result.Errors)
	}
	for i, prefix := range []string{"row 3: ", "row 5: "} {
		if got := result.Errors[i]; !strings.HasPrefix(got, prefix) || !strings.Contains(got, `2 categories have the path "Bills:Card"`) {
			t.Errorf("error %d = %q, want %q and the ambiguous path", i, got, prefix)
		}
	}
	if got := result.UnknownCategories(); len(got) != 0 {
		t.Errorf("UnknownCategories = %v, want none: an ambiguous name is not missing", got)
	}
	txns, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(txns) != 2 {
		t.Fatalf("rows = %d, want the row on file and the Bills row", len(txns))
	}
	for _, txn := range txns {
		if txn.ID != onFile.ID && (!txn.CategoryID.Valid || txn.CategoryID.ID != bills.ID) {
			t.Errorf("row %s: category %v, want Bills", txn.Amount, txn.CategoryID)
		}
	}
}

// failingCategoryResolver fails each read.
type failingCategoryResolver struct{ calls int }

func (f *failingCategoryResolver) ResolveCategoryByName(context.Context, string) (types.ID, error) {
	f.calls++
	return types.ID{}, errors.New("disk I/O error")
}

// TestPreview_SkippedRowReadsNoCategory: the preview reads the category of a
// row only when Execute creates the row, so a skipped or matched duplicate
// reads none, and a failed read there does not fail the preview. A failed
// read for a new row still fails it, so the preview does not show a row with
// no category when its category is on file.
func TestPreview_SkippedRowReadsNoCategory(t *testing.T) {
	e := newImportEnv(t)
	onFile := transaction.NewTransaction(e.acct.ID, openDate.AddDays(5), types.MustNewMoney("-10.00"))
	onFile.SetBankReferenceID("FIT-A")
	if err := e.svc.Transaction.Create(t.Context(), onFile); err != nil {
		t.Fatal(err)
	}
	cats := &failingCategoryResolver{}
	importer := imexport.NewImportService(nil, cats,
		imexport.NewServicePayeeFinder(e.svc.Payee),
		imexport.NewServiceTransactionStore(e.svc.Transaction, e.svc.Payee),
		imexport.NewServiceTransactionCreator(e.db, e.svc.Transaction, e.svc.Payee, e.svc.Transfer))
	duplicate := imexport.ImportRecord{Date: openDate.AddDays(5), Amount: types.MustNewMoney("-10.00"),
		Category: "Bills", BankReferenceID: "FIT-A", SourceLine: 2}

	for _, handling := range []imexport.DuplicateHandling{imexport.DuplicateHandlingSkip, imexport.DuplicateHandlingUpdate} {
		if _, err := importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: []imexport.ImportRecord{duplicate}}, e.acct.ID,
			imexport.ImportOptions{DuplicateHandling: handling}); err != nil {
			t.Errorf("%s: PreviewRecords = %v, want no category read for the duplicate", handling, err)
		}
	}
	if cats.calls != 0 {
		t.Errorf("category reads = %d, want 0", cats.calls)
	}
	newRow := duplicate
	newRow.BankReferenceID, newRow.Date = "", openDate.AddDays(9)
	if _, err := importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: []imexport.ImportRecord{newRow}}, e.acct.ID,
		imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingSkip}); err == nil || !strings.Contains(err.Error(), "disk I/O error") {
		t.Errorf("PreviewRecords of a new row = %v, want the failed read", err)
	}
}

// flakyQueryer fails its first Query, then runs each query on the database.
type flakyQueryer struct {
	db.Queryer
	queries int
}

func (f *flakyQueryer) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	f.queries++
	if f.queries == 1 {
		return nil, errors.New("database is locked")
	}
	return f.Queryer.QueryContext(ctx, query, args...)
}

// TestServiceCategoryResolver_ReadsTheListOnce: the resolver reads the
// categories at its first read with no error and keeps them for the rest of
// the run (review of PR #238: it read the whole table for each row and each
// split line). A failed read is not kept: the next call reads again.
func TestServiceCategoryResolver_ReadsTheListOnce(t *testing.T) {
	e := newImportEnv(t)
	food := category.NewCategory("Food", category.TypeExpense)
	if err := e.svc.Category.Create(t.Context(), food); err != nil {
		t.Fatal(err)
	}
	q := &flakyQueryer{Queryer: e.db.Conn()}
	cats := imexport.NewServiceCategoryResolver(e.svc.Category.InTx(q))

	if _, err := cats.ResolveCategoryByName(t.Context(), "Food"); err == nil || !strings.Contains(err.Error(), "database is locked") {
		t.Fatalf("first call = %v, want the failed read", err)
	}
	for range 5 {
		if id, err := cats.ResolveCategoryByName(t.Context(), "Food"); err != nil || id != food.ID {
			t.Fatalf("ResolveCategoryByName(Food) = %v, %v; want %s", id, err, food.ID)
		}
	}
	if q.queries != 2 {
		t.Errorf("queries = %d, want 2: the failed read and one read that is kept", q.queries)
	}
	// A category made after the read is not in the kept list.
	if err := e.svc.Category.Create(t.Context(), category.NewCategory("Fuel", category.TypeExpense)); err != nil {
		t.Fatal(err)
	}
	if id, err := cats.ResolveCategoryByName(t.Context(), "Fuel"); err != nil || !id.IsNil() || q.queries != 2 {
		t.Errorf("ResolveCategoryByName(Fuel) = %v, %v after %d queries; want the kept list (no Fuel) and no new query", id, err, q.queries)
	}
}
