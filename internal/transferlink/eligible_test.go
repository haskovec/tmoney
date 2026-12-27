package transferlink

import (
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Each reason alone keeps a row out of the scan. Stored rows cannot show this
// for all of them: a stored transfer has both a transfer id and a transfer
// account, and an investment account holds no banking rows.
func TestIsEligible_EachReasonAlone(t *testing.T) {
	t.Parallel()
	date := types.NewDate(2024, time.March, 1)
	checking := account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, date)
	closed := account.NewAccount("Closed", account.TypeChecking, "USD", types.ZeroMoney, date)
	closed.Active = false
	brokerage := account.NewAccount("Brokerage", account.TypeInvestment, "USD", types.ZeroMoney, date)
	accounts := map[types.ID]*account.Account{checking.ID: checking, closed.ID: closed, brokerage.ID: brokerage}
	system := types.NewID()

	for _, c := range []struct {
		name   string
		change func(t *transaction.Transaction)
		want   bool
	}{
		{"plain row", func(*transaction.Transaction) {}, true},
		{"transfer id", func(t *transaction.Transaction) { t.TransferID = types.NullableID{ID: types.NewID(), Valid: true} }, false},
		{"transfer account", func(t *transaction.Transaction) { t.TransferAccountID = types.NullableID{ID: closed.ID, Valid: true} }, false},
		{"void", func(t *transaction.Transaction) { t.Status = transaction.StatusVoid }, false},
		{"zero", func(t *transaction.Transaction) { t.Amount = types.ZeroMoney }, false},
		{"system category", func(t *transaction.Transaction) { t.CategoryID = types.NullableID{ID: system, Valid: true} }, false},
		{"other category", func(t *transaction.Transaction) { t.CategoryID = types.NullableID{ID: types.NewID(), Valid: true} }, true},
		{"closed account", func(t *transaction.Transaction) { t.AccountID = closed.ID }, false},
		{"investment account", func(t *transaction.Transaction) { t.AccountID = brokerage.ID }, false},
		{"unknown account", func(t *transaction.Transaction) { t.AccountID = types.NewID() }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			txn := transaction.NewTransaction(checking.ID, date, types.MustNewMoney("-10"))
			c.change(txn)
			if got := isEligible(txn, accounts, map[types.ID]bool{system: true}); got != c.want {
				t.Errorf("isEligible() = %v, want %v", got, c.want)
			}
		})
	}
}

// A failed read of the splits must stop the scan. Without them a split row
// looks like a plain one.
func TestFindUnlinked_SplitReadErrorIsReturned(t *testing.T) {
	t.Parallel()
	env := newLinkTestEnv(t)
	env.svc.splitRepo = env.splitRepo.WithTx(dbtest.Closed(t))
	res, err := env.svc.FindUnlinked(t.Context(), DefaultMaxDateDiffDays)
	if err == nil {
		t.Fatalf("expected the failed read to be returned, got %+v and no error", res)
	}
	if !strings.Contains(err.Error(), dbtest.ClosedMessage) {
		t.Errorf("error = %v, want the cause %q", err, dbtest.ClosedMessage)
	}
}
