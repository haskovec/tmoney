package category

import (
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// TestGetOrCreate_ReadsAndWritesInOneTransaction runs each lookup-or-create
// while another transaction runs the same one (ARCH-03). It must find what that
// transaction created. The lookup ran before the create, in no transaction,
// so the create failed with a duplicate name.
func TestGetOrCreate_ReadsAndWritesInOneTransaction(t *testing.T) {
	t.Parallel()
	for name, run := range map[string]func(s *Service) error{
		"EnsurePaycheckCategories": func(s *Service) error { return s.EnsurePaycheckCategories(t.Context()) },
		"EnsureValueAdjustmentCategory": func(s *Service) error {
			_, err := s.EnsureValueAdjustmentCategory(t.Context())
			return err
		},
		"GetOrCreateLoanInterestCategory": func(s *Service) error {
			_, err := s.GetOrCreateLoanInterestCategory(t.Context())
			return err
		},
		"GetOrCreateLoanPrincipalCategory": func(s *Service) error {
			_, err := s.GetOrCreateLoanPrincipalCategory(t.Context())
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := dbtest.New(t)
			svc := NewService(NewRepository(database), database)
			var created int
			if err := dbtest.RunBehindOpenTx(t, database, func(tx db.Queryer) error {
				b := svc.InTx(tx)
				if err := run(b); err != nil {
					return err
				}
				all, err := b.List(t.Context())
				created = len(all)
				return err
			}, func() error { return run(svc) }); err != nil {
				t.Fatalf("%s() = %v", name, err)
			}
			all, err := svc.List(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if created == 0 || len(all) != created {
				t.Errorf("%d categories after both calls, want the %d of the first", len(all), created)
			}
		})
	}
}

// TestEnsurePaycheckCategories_AllOrNothing: when the last pair cannot be
// created, no category of the pairs before it stays. The user's own top-level
// "Insurance" is an income category, so its expense child is refused.
func TestEnsurePaycheckCategories_AllOrNothing(t *testing.T) {
	t.Parallel()
	database := dbtest.New(t)
	svc := NewService(NewRepository(database), database)
	last := PaycheckCategories[len(PaycheckCategories)-1]
	own := NewCategory(last.Parent, TypeIncome)
	if last.Type == own.Type {
		t.Fatalf("the last pair %+v is not an expense, so it does not fail", last)
	}
	if err := svc.Create(t.Context(), own); err != nil {
		t.Fatal(err)
	}

	if err := svc.EnsurePaycheckCategories(t.Context()); err == nil {
		t.Fatal("EnsurePaycheckCategories() = nil, want the refusal of the last pair")
	}
	all, err := svc.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[0].ID != own.ID {
		t.Errorf("%d categories after the failure, want only the user's own", len(all))
	}
}
