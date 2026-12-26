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
		"EnsurePaycheckCategories": (*Service).EnsurePaycheckCategories,
		"EnsureValueAdjustmentCategory": func(s *Service) error {
			_, err := s.EnsureValueAdjustmentCategory()
			return err
		},
		"GetOrCreateLoanInterestCategory": func(s *Service) error {
			_, err := s.GetOrCreateLoanInterestCategory()
			return err
		},
		"GetOrCreateLoanPrincipalCategory": func(s *Service) error {
			_, err := s.GetOrCreateLoanPrincipalCategory()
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
				all, err := b.List()
				created = len(all)
				return err
			}, func() error { return run(svc) }); err != nil {
				t.Fatalf("%s() = %v", name, err)
			}
			all, err := svc.List()
			if err != nil {
				t.Fatal(err)
			}
			if created == 0 || len(all) != created {
				t.Errorf("%d categories after both calls, want the %d of the first", len(all), created)
			}
		})
	}
}
