package scheduled

import (
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/wiring/wiringtest"
)

// TestNewService_RequiresEachDependency builds a Service with each dependency
// nil in turn: NewService must panic and name it (HIGH-11). Before the fix, a
// nil accountRepo let a schedule be saved against a closed account, before an
// opening date or between two currencies, and a nil txnSvc failed only at the
// post.
func TestNewService_RequiresEachDependency(t *testing.T) {
	database := createTestDB(t)
	build := func(omit string) {
		repo := NewRepository(database)
		txnRepo := transaction.NewRepository(database)
		accountRepo := account.NewRepository(database)
		txnSvc := transaction.NewService(txnRepo, transaction.NewSplitRepository(database),
			payee.NewRepository(database), accountRepo, nil, database)
		db := database
		switch omit {
		case "repo":
			repo = nil
		case "txnRepo":
			txnRepo = nil
		case "txnSvc":
			txnSvc = nil
		case "database":
			db = nil
		case "accountRepo":
			accountRepo = nil
		}
		NewService(repo, txnRepo, txnSvc, db, accountRepo)
	}

	wiringtest.AssertRequires(t, "scheduled.NewService",
		[]string{"repo", "txnRepo", "txnSvc", "database", "accountRepo"}, build)
}
