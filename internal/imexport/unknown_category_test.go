package imexport_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/types"
)

// TestUnknownCategories_Property imports random rows whose category is on
// file (by its path, with or without spaces around the ':'), not on file, or
// empty, some of them split rows and some dated before the account opens (so
// Execute refuses them). The preview lists each name that is not on file with
// the number of rows that name it, in the order of the first row, as a model
// says; after Execute the list counts only the rows that went in, and each of
// those rows has no category, while a row whose category is on file has it.
func TestUnknownCategories_Property(t *testing.T) {
	var sawUnknown, sawRefusedUnknown bool
	for seed := range uint64(25) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 4402))
			e := newImportEnv(t)
			food := category.NewCategory("Food", category.TypeExpense)
			if err := e.svc.Category.Create(t.Context(), food); err != nil {
				t.Fatal(err)
			}
			groceries := category.NewSubcategory("Groceries", food.ID, category.TypeExpense)
			if err := e.svc.Category.Create(t.Context(), groceries); err != nil {
				t.Fatal(err)
			}
			known := map[string]types.ID{"Food": food.ID, "Food:Groceries": groceries.ID, "Food : Groceries": groceries.ID}
			pool := []string{"", "Food", "Food:Groceries", "Food : Groceries", "Fuel", " Fuel ", "Gifts:Cards", "Groceries"}

			n := 1 + r.IntN(10)
			records := make([]imexport.ImportRecord, n)
			for i := range records {
				rec := imexport.ImportRecord{
					Date:       openDate.AddDays(r.IntN(30) - 3),
					Payee:      "Fourth Coffee",
					Amount:     types.MustNewMoney(fmt.Sprintf("-%d.00", 1+i)),
					Category:   pool[r.IntN(len(pool))],
					SourceLine: i + 2,
				}
				if r.IntN(5) == 0 {
					rec.Category = ""
					rec.Splits = []imexport.ImportSplit{{Category: "Food", Amount: rec.Amount}}
				}
				records[i] = rec
			}
			model := func(skip func(*imexport.ImportRecord) bool) []imexport.UnknownCategory {
				var list []imexport.UnknownCategory
				for i := range records {
					rec := &records[i]
					name := strings.TrimSpace(rec.Category)
					if name == "" || rec.IsSplit() || skip(rec) {
						continue
					}
					if _, ok := known[name]; ok {
						continue
					}
					i := slices.IndexFunc(list, func(u imexport.UnknownCategory) bool { return u.Name == name })
					if i < 0 {
						list = append(list, imexport.UnknownCategory{Name: name})
						i = len(list) - 1
					}
					list[i].Rows++
				}
				return list
			}

			beforeOpening := func(rec *imexport.ImportRecord) bool { return rec.Date.Before(openDate) }
			for i := range records {
				rec := &records[i]
				_, ok := known[strings.TrimSpace(rec.Category)]
				sawRefusedUnknown = sawRefusedUnknown || (rec.Category != "" && !ok && beforeOpening(rec))
			}

			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{})
			if err != nil {
				t.Fatalf("PreviewRecords: %v", err)
			}
			if got, want := result.UnknownCategories(), model(beforeOpening); !slices.Equal(got, want) {
				t.Fatalf("preview UnknownCategories = %v, want %v", got, want)
			}

			previewed := result.UnknownCategories()
			_ = e.importer.Execute(t.Context(), result, e.acct.ID)
			if got, want := result.UnknownCategories(), model(beforeOpening); !slices.Equal(got, want) {
				t.Fatalf("after Execute UnknownCategories = %v, want %v", got, want)
			}
			sawUnknown = sawUnknown || len(previewed) > 0

			txns, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
			if err != nil {
				t.Fatal(err)
			}
			byAmount := map[string]bool{}
			for _, txn := range txns {
				byAmount[txn.Amount.String()] = true
				for i := range records {
					rec := &records[i]
					if !rec.Amount.Equal(txn.Amount) || rec.IsSplit() {
						continue
					}
					want, ok := known[strings.TrimSpace(rec.Category)]
					switch {
					case ok && (!txn.CategoryID.Valid || txn.CategoryID.ID != want):
						t.Errorf("row %d (%q): category %v, want %s", rec.SourceLine, rec.Category, txn.CategoryID, want)
					case !ok && txn.CategoryID.Valid:
						t.Errorf("row %d (%q): category %v, want none", rec.SourceLine, rec.Category, txn.CategoryID)
					}
				}
			}
			for i := range records {
				rec := &records[i]
				if went := byAmount[rec.Amount.String()]; went == beforeOpening(rec) {
					t.Errorf("row %d dated %s: written = %v", rec.SourceLine, rec.Date, went)
				}
			}
		})
	}
	if !sawUnknown || !sawRefusedUnknown {
		t.Errorf("the generator must reach a category not on file (%v) and a refused row that names one (%v)",
			sawUnknown, sawRefusedUnknown)
	}
}

// TestUnknownCategories_CountsOnlyRowsThatGoIn: a matched, a skipped and a
// failed row do not go in with no category, so they are not counted; a new
// and a review row are. A row whose category is on file is not counted.
func TestUnknownCategories_CountsOnlyRowsThatGoIn(t *testing.T) {
	row := func(category string, action imexport.ImportAction, unknown, failed bool) imexport.ImportRow {
		return imexport.ImportRow{
			Record:          &imexport.ImportRecord{Category: category},
			Action:          action,
			UnknownCategory: unknown,
			Failed:          failed,
		}
	}
	result := &imexport.ImportResult{Rows: []imexport.ImportRow{
		row("Fuel", imexport.ImportActionMatch, true, false),
		row("Fuel", imexport.ImportActionSkip, true, false),
		row("Gifts", imexport.ImportActionNew, true, true),
		row("Gifts", imexport.ImportActionNew, true, false),
		row("Fuel", imexport.ImportActionReview, true, false),
		row(" Gifts ", imexport.ImportActionReview, true, false),
		row("Food", imexport.ImportActionNew, false, false),
	}}
	want := []imexport.UnknownCategory{{Name: "Gifts", Rows: 2}, {Name: "Fuel", Rows: 1}}
	if got := result.UnknownCategories(); !slices.Equal(got, want) {
		t.Errorf("UnknownCategories = %v, want %v", got, want)
	}
	if got, want := imexport.UnknownCategoriesText(want), "Gifts (2 rows), Fuel (1 row)"; got != want {
		t.Errorf("UnknownCategoriesText = %q, want %q", got, want)
	}
}

// TestExecute_SetsFailedOfEachRow: Execute sets Failed of each row from its
// own run, as it sets the counts, so a mark left on a row does not drop the
// row from UnknownCategories.
func TestExecute_SetsFailedOfEachRow(t *testing.T) {
	e := newImportEnv(t)
	records := []imexport.ImportRecord{{
		Date: openDate.AddDays(1), Payee: "Fourth Coffee", Amount: types.MustNewMoney("-4.00"), Category: "Fuel", SourceLine: 2,
	}}
	result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	result.Rows[0].Failed = true
	if err := e.importer.Execute(t.Context(), result, e.acct.ID); err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if result.Rows[0].Failed || result.Created != 1 {
		t.Fatalf("row Failed = %v, created = %d; want a row that went in", result.Rows[0].Failed, result.Created)
	}
	if got, want := result.UnknownCategories(), []imexport.UnknownCategory{{Name: "Fuel", Rows: 1}}; !slices.Equal(got, want) {
		t.Errorf("UnknownCategories = %v, want %v", got, want)
	}
}
