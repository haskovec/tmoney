package investment

import (
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/wiring/wiringtest"
)

// TestNewServices_RequireEachDependency builds a Service and a
// ValuationService with each dependency nil in turn: the constructor must
// panic and name it (HIGH-11). Before the fix, a Service with no priceRepo
// wrote no auto price for a trade, a ValuationService with none valued every
// holding at its cost basis, and one with no corporateActionRepo left the
// splits out of the performance figures.
func TestNewServices_RequireEachDependency(t *testing.T) {
	t.Parallel()
	database := createTestDB(t)
	names := []string{
		"repo", "accountRepo", "positionRepo", "lotRepo", "transactionLotRepo",
		"priceRepo", "corporateActionRepo", "database",
	}
	build := func(ctor, omit string) {
		repo := NewRepository(database)
		accountRepo := account.NewRepository(database)
		positionRepo := NewPositionRepository(database)
		lotRepo := NewLotRepository(database)
		transactionLotRepo := NewTransactionLotRepository(database)
		priceRepo := price.NewRepository(database)
		caRepo := NewCorporateActionRepository(database)
		db := database
		switch omit {
		case "repo":
			repo = nil
		case "accountRepo":
			accountRepo = nil
		case "positionRepo":
			positionRepo = nil
		case "lotRepo":
			lotRepo = nil
		case "transactionLotRepo":
			transactionLotRepo = nil
		case "priceRepo":
			priceRepo = nil
		case "corporateActionRepo":
			caRepo = nil
		case "database":
			db = nil
		}
		if ctor == "investment.NewService" {
			NewService(repo, accountRepo, positionRepo, lotRepo, transactionLotRepo, priceRepo, caRepo, db)
			return
		}
		NewValuationService(repo, accountRepo, positionRepo, lotRepo, transactionLotRepo, priceRepo, caRepo, db)
	}

	for _, ctor := range []string{"investment.NewService", "investment.NewValuationService"} {
		t.Run(ctor, func(t *testing.T) {
			wiringtest.AssertRequires(t, ctor, names, func(omit string) { build(ctor, omit) })
		})
	}
}
