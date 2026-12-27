package transaction

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/types"
)

// sectionCandidates are values for a paycheck_section: unset, each allowed
// value, and near misses (empty, other case, spaces, a loan section).
func sectionCandidates() []types.NullableString {
	out := []types.NullableString{{}}
	for _, s := range []string{
		"earnings", "pre_tax", "tax", "post_tax", "net_pay_destination",
		"", " ", "Earnings", "TAX", " tax", "tax ", "pre-tax", "net_pay", "interest", "bonus",
	} {
		out = append(out, types.NullableString{String: s, Valid: true})
	}
	return out
}

// TestSplitValidate_PaycheckSectionAgreesWithSchema checks that Validate
// accepts a section exactly when the CHECK of the table accepts it. So every
// row in a file can be edited, and no value gets to the CHECK.
func TestSplitValidate_PaycheckSectionAgreesWithSchema(t *testing.T) {
	_, cat, txn, splitRepo := paycheckSectionFixtures(t)

	accepted := 0
	for _, section := range sectionCandidates() {
		split := NewSplit(txn.ID, cat.ID, types.MustNewMoney("5000.00"))
		split.PaycheckSection = section

		errs := split.Validate()
		dbErr := splitRepo.Create(t.Context(), split)
		if errs.HasErrors() != (dbErr != nil) {
			t.Errorf("section %+v: Validate = %v, database = %v; want them to agree", section, errs, dbErr)
		}
		if !errs.HasErrors() {
			accepted++
			continue
		}
		if len(errs) != 1 || errs[0].Field != "paycheck_section" {
			t.Errorf("section %+v: errors = %v, want one on paycheck_section", section, errs)
		}
	}
	if accepted != 6 {
		t.Errorf("Validate accepted %d candidates, want 6 (unset and the 5 sections)", accepted)
	}
}

// TestService_CreateWithSplits_RefusesUnknownPaycheckSection checks that the
// service gives a validation error, not the CHECK error of the database.
func TestService_CreateWithSplits_RefusesUnknownPaycheckSection(t *testing.T) {
	svc, accountRepo, categoryRepo, _ := createTestTransactionServiceWithCategories(t)
	acct := createTestAccount(t, accountRepo, "Checking")
	cat := category.NewCategory("Salary", category.TypeIncome)
	if err := categoryRepo.Create(t.Context(), cat); err != nil {
		t.Fatalf("Create category: %v", err)
	}

	txn := NewTransaction(acct.ID, types.Today(), types.MustNewMoney("5000.00"))
	split := NewSplit(txn.ID, cat.ID, txn.Amount)
	split.PaycheckSection = types.NullableString{String: "bonus", Valid: true}

	err := svc.CreateWithSplits(t.Context(), txn, []*Split{split})
	if _, ok := errors.AsType[*types.ServiceValidationError](err); !ok {
		t.Fatalf("CreateWithSplits error = %v, want a ServiceValidationError", err)
	}
}
