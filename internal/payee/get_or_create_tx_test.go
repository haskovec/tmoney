package payee

import (
	"context"
	"testing"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
)

// TestAutoCreate_ReadsAndWritesInOneTransaction: an auto-create of a name that
// another transaction creates while it runs finds that payee (ARCH-03).
func TestAutoCreate_ReadsAndWritesInOneTransaction(t *testing.T) {
	t.Parallel()
	for name, get := range map[string]func(*Service, context.Context, string) (*Payee, bool, error){
		"GetOrCreate":     (*Service).GetOrCreate,
		"ResolveOrCreate": (*Service).ResolveOrCreate,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			database := dbtest.New(t)
			svc := NewService(NewRepository(database), database)
			var first, second *Payee
			var created bool
			if err := dbtest.RunBehindOpenTx(t, database, func(tx db.Queryer) error {
				var err error
				first, _, err = get(svc.InTx(tx), t.Context(), "Northwind Traders")
				return err
			}, func() error {
				var err error
				second, created, err = get(svc, t.Context(), "Northwind Traders")
				return err
			}); err != nil {
				t.Fatalf("%s() = %v", name, err)
			}
			if created || second.ID != first.ID {
				t.Errorf("%s() = %s, created %v; want the payee on file, %s", name, second.ID, created, first.ID)
			}
		})
	}
}
