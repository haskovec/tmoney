package reconciliation

import (
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/wiring/wiringtest"
)

// TestNewService_RequiresEachDependency builds a Service with each dependency
// nil in turn: NewService must panic and name it (HIGH-11).
func TestNewService_RequiresEachDependency(t *testing.T) {
	database := createTestDB(t)
	build := func(omit string) {
		reconRepo := NewRepository(database)
		txnRepo := transaction.NewRepository(database)
		accountRepo := account.NewRepository(database)
		full, _ := newTestServices(database)
		txnSvc, transferSvc := full.txnSvc, full.transferSvc
		db := database
		switch omit {
		case "reconRepo":
			reconRepo = nil
		case "txnRepo":
			txnRepo = nil
		case "accountRepo":
			accountRepo = nil
		case "txnSvc":
			txnSvc = nil
		case "transferSvc":
			transferSvc = nil
		case "database":
			db = nil
		}
		NewService(reconRepo, txnRepo, accountRepo, txnSvc, transferSvc, db)
	}

	wiringtest.AssertRequires(t, "reconciliation.NewService",
		[]string{"reconRepo", "txnRepo", "accountRepo", "txnSvc", "transferSvc", "database"}, build)
}
