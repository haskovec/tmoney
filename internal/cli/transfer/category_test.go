package transfer

import (
	"errors"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/cli/clitest"
	"github.com/haskovec/tmoney/internal/transaction"
)

func TestResolveTransferCategory_Empty(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	for _, in := range []string{"", "   "} {
		got, err := resolveTransferCategory(t.Context(), svc, in)
		if err != nil {
			t.Fatalf("resolveTransferCategory(%q): %v", in, err)
		}
		if got.Valid {
			t.Errorf("resolveTransferCategory(%q) = valid %v, want cleared", in, got)
		}
	}
}

func TestResolveTransferCategory_ParentPath(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	bills := category.NewCategory("Bills", category.TypeExpense)
	if err := svc.Category.Create(t.Context(), bills); err != nil {
		t.Fatalf("create category: %v", err)
	}

	got, err := resolveTransferCategory(t.Context(), svc, "Bills")
	if err != nil {
		t.Fatalf("resolveTransferCategory: %v", err)
	}
	if !got.Valid || got.ID != bills.ID {
		t.Errorf("resolveTransferCategory(Bills) = %+v, want id %s", got, bills.ID)
	}
}

func TestResolveTransferCategory_SubcategoryPath(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	parent := category.NewCategory("Bills", category.TypeExpense)
	if err := svc.Category.Create(t.Context(), parent); err != nil {
		t.Fatalf("create parent: %v", err)
	}
	child := category.NewSubcategory("Credit Card", parent.ID, category.TypeExpense)
	if err := svc.Category.Create(t.Context(), child); err != nil {
		t.Fatalf("create child: %v", err)
	}

	got, err := resolveTransferCategory(t.Context(), svc, "Bills:Credit Card")
	if err != nil {
		t.Fatalf("resolveTransferCategory: %v", err)
	}
	if !got.Valid || got.ID != child.ID {
		t.Errorf("resolveTransferCategory(Bills:Credit Card) = %+v, want child id %s", got, child.ID)
	}
}

func TestResolveTransferCategory_Unknown(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	_, err := resolveTransferCategory(t.Context(), svc, "Nonexistent")
	if err == nil {
		t.Fatal("resolveTransferCategory(Nonexistent) = nil error, want not-found")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error = %q, want it to mention 'not found'", err.Error())
	}
}

func TestResolveTransferCategory_UnknownSubcategory(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	parent := category.NewCategory("Bills", category.TypeExpense)
	if err := svc.Category.Create(t.Context(), parent); err != nil {
		t.Fatalf("create parent: %v", err)
	}

	_, err := resolveTransferCategory(t.Context(), svc, "Bills:Nope")
	if err == nil {
		t.Fatal("resolveTransferCategory(Bills:Nope) = nil error, want not-found")
	}
	if !strings.Contains(err.Error(), "not found") {
		t.Errorf("error = %q, want it to mention 'not found'", err.Error())
	}
}

func TestResolveTransferCategory_SystemCategoryRejected(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	// OpenSvc runs Prepare, which seeds the system "Value Adjustment" category.
	svc := clitest.OpenSvc(t, dbPath)

	_, err := resolveTransferCategory(t.Context(), svc, category.ValueAdjustmentCategoryName)
	if err == nil {
		t.Fatal("resolveTransferCategory(Value Adjustment) = nil error, want system-category rejection")
	}
	if _, ok := errors.AsType[*transaction.SystemCategoryTransferError](err); !ok {
		t.Errorf("error = %v (%T), want *transaction.SystemCategoryTransferError", err, err)
	}
}

// TestResolveTransferCategory_SubcategoryName: the name of one subcategory,
// with no parent, labels the transfer, as in every other command that takes
// a category (HIGH-44: transfer took a bare name as a top-level name only).
// A name that two subcategories have is refused, and the error names both
// paths.
func TestResolveTransferCategory_SubcategoryName(t *testing.T) {
	dbPath, _, _ := clitest.SetupTransferAccounts(t)
	svc := clitest.OpenSvc(t, dbPath)

	ids := map[string]category.Category{}
	for _, parentName := range []string{"Bills", "Loans"} {
		parent := category.NewCategory(parentName, category.TypeExpense)
		if err := svc.Category.Create(t.Context(), parent); err != nil {
			t.Fatalf("create %s: %v", parentName, err)
		}
		for _, childName := range []string{"Card", parentName + " Fee"} {
			child := category.NewSubcategory(childName, parent.ID, category.TypeExpense)
			if err := svc.Category.Create(t.Context(), child); err != nil {
				t.Fatalf("create %s:%s: %v", parentName, childName, err)
			}
			ids[parentName+":"+childName] = *child
		}
	}

	got, err := resolveTransferCategory(t.Context(), svc, "Bills Fee")
	if err != nil {
		t.Fatalf("resolveTransferCategory(Bills Fee): %v", err)
	}
	if want := ids["Bills:Bills Fee"].ID; !got.Valid || got.ID != want {
		t.Errorf("resolveTransferCategory(Bills Fee) = %+v, want %s", got, want)
	}

	_, err = resolveTransferCategory(t.Context(), svc, "Card")
	if err == nil {
		t.Fatal("resolveTransferCategory(Card): got no error, want an ambiguous category")
	}
	for _, want := range []string{`"Bills:Card"`, `"Loans:Card"`} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error = %q, want it to name %s", err, want)
		}
	}
}
