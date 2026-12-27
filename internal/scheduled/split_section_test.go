package scheduled

import (
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/types"
)

// TestScheduledSplitValidate_SectionsAgreeWithSchema checks, for each pair of
// a paycheck section and a loan section, that Validate accepts the pair
// exactly when the CHECKs of the table accept it. So every row in a file can
// be edited, and no value gets to a CHECK.
func TestScheduledSplitValidate_SectionsAgreeWithSchema(t *testing.T) {
	_, _, cat, st, splitRepo := scheduledSplitFixtures(t)

	candidates := []types.NullableString{{}}
	for _, s := range []string{
		"earnings", "pre_tax", "tax", "post_tax", "net_pay_destination",
		"interest", "principal", "escrow",
		"", " ", "Earnings", "TAX", " tax", "Interest", "escrow ", "bonus",
	} {
		candidates = append(candidates, types.NullableString{String: s, Valid: true})
	}

	accepted := 0
	for _, paycheck := range candidates {
		for _, loan := range candidates {
			split := NewCategorizedSplit(st.ID, cat.ID, types.MustNewMoney("5000.00"))
			split.PaycheckSection = paycheck
			split.LoanSection = loan

			errs := split.Validate()
			dbErr := splitRepo.Create(t.Context(), split)
			if errs.HasErrors() != (dbErr != nil) {
				t.Errorf("paycheck %+v, loan %+v: Validate = %v, database = %v; want them to agree",
					paycheck, loan, errs, dbErr)
			}
			if !errs.HasErrors() {
				accepted++
			}
		}
	}
	// Both unset, 5 paycheck sections alone, 3 loan sections alone.
	if accepted != 9 {
		t.Errorf("Validate accepted %d pairs, want 9", accepted)
	}
}

// TestScheduledService_RefusesUnknownSection checks that Create and Update
// give a validation error, not the CHECK error of the database.
func TestScheduledService_RefusesUnknownSection(t *testing.T) {
	unknown := types.NullableString{String: "bonus", Valid: true}
	tests := map[string]func(*Split){
		"paycheck section": func(s *Split) { s.PaycheckSection = unknown },
		"loan section":     func(s *Split) { s.LoanSection = unknown },
		"both sections": func(s *Split) {
			s.PaycheckSection = types.NullableString{String: "tax", Valid: true}
			s.LoanSection = types.NullableString{String: LoanSectionEscrow, Valid: true}
		},
	}
	for name, setSection := range tests {
		t.Run(name, func(t *testing.T) {
			svc, accountRepo, _, categoryRepo := createTestScheduledTransactionService(t)
			acct := createTestAccountForScheduled(t, accountRepo, "Checking")
			cat := category.NewCategory("Salary", category.TypeIncome)
			if err := categoryRepo.Create(t.Context(), cat); err != nil {
				t.Fatalf("Create category: %v", err)
			}

			amount := types.MustNewMoney("5000.00")
			st := NewTransactionWithAmount(acct.ID, FrequencyMonthly, types.Today(), amount)
			split := NewCategorizedSplit(st.ID, cat.ID, amount)
			st.Splits = SplitCollection{split}

			good := *split
			setSection(split)
			requireValidationError(t, "Create", svc.Create(t.Context(), st))

			*split = good
			if err := svc.Create(t.Context(), st); err != nil {
				t.Fatalf("Create without a section: %v", err)
			}
			setSection(split)
			requireValidationError(t, "Update", svc.Update(t.Context(), st))
		})
	}
}

func requireValidationError(t *testing.T, op string, err error) {
	t.Helper()
	if _, ok := errors.AsType[*types.ServiceValidationError](err); !ok {
		t.Fatalf("%s error = %v, want a ServiceValidationError", op, err)
	}
}
