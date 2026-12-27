package imexport_test

import (
	"context"
	"errors"
	"testing"

	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// The live dependencies fail each read, and their ReadOnce copies answer and
// count. A preview that reads a live one gives an error or a refused row.
var errLive = errors.New("read from the live dependency")

type readCount struct{ copies, calls int }

type countAccounts struct {
	imexport.AccountResolver
	n    *readCount
	copy bool
}

func (c countAccounts) ReadOnce() imexport.AccountResolver {
	c.n.copies++
	return countAccounts{c.AccountResolver, c.n, true}
}

func (c countAccounts) ResolveAccountByName(ctx context.Context, name string) (types.ID, error) {
	if !c.copy {
		return types.NilID, errLive
	}
	c.n.calls++
	return c.AccountResolver.ResolveAccountByName(ctx, name)
}

type countPayees struct {
	imexport.PayeeFinder
	n    *readCount
	copy bool
}

func (c countPayees) ReadOnce() imexport.PayeeFinder {
	c.n.copies++
	return countPayees{c.PayeeFinder, c.n, true}
}

func (c countPayees) FindPayee(ctx context.Context, name string) (types.ID, types.NullableID, error) {
	if !c.copy {
		return types.NilID, types.NullableID{}, errLive
	}
	c.n.calls++
	return c.PayeeFinder.FindPayee(ctx, name)
}

type countStore struct {
	imexport.TransactionStore
	n    *readCount
	copy bool
}

func (c countStore) ReadOnce() imexport.TransactionStore {
	c.n.copies++
	return countStore{c.TransactionStore, c.n, true}
}

func (c countStore) GetPayeeName(ctx context.Context, id types.ID) (string, error) {
	if !c.copy {
		return "", errLive
	}
	c.n.calls++
	return c.TransactionStore.GetPayeeName(ctx, id)
}

type countCreator struct {
	imexport.TransactionCreator
	n    *readCount
	copy bool
}

func (c countCreator) ReadOnce() imexport.TransactionCreator {
	c.n.copies++
	return countCreator{c.TransactionCreator, c.n, true}
}

func (c countCreator) CheckTransaction(ctx context.Context, txn *transaction.Transaction, splits []*transaction.Split, newPayee string, taken map[types.ID]bool) error {
	if !c.copy {
		return errLive
	}
	c.n.calls++
	return c.TransactionCreator.CheckTransaction(ctx, txn, splits, newPayee, taken)
}

// TestImport_PreviewReadsOnce checks that a preview asks a ReadOnce copy of
// each dependency, and makes a new copy for each preview.
func TestImport_PreviewReadsOnce(t *testing.T) {
	e := newTransferEnv(t)
	e.addRow(t, "Checking", 5, "-1.00")
	var accounts, payees, store, creator readCount
	importer := imexport.NewImportService(
		countAccounts{imexport.NewServiceAccountResolver(e.svc.Account), &accounts, false},
		imexport.NewServiceCategoryResolver(e.svc.Category),
		countPayees{imexport.NewServicePayeeFinder(e.svc.Payee), &payees, false},
		countStore{imexport.NewServiceTransactionStore(e.svc.Transaction, e.svc.Payee), &store, false},
		countCreator{imexport.NewServiceTransactionCreator(e.db, e.svc.Transaction, e.svc.Payee, e.svc.Transfer), &creator, false},
	)
	file := &imexport.ParseResult{Records: []imexport.ImportRecord{
		{Date: openDate.AddDays(10), Amount: money("-10.00"), Payee: "Shop", SourceLine: 1},
		{Date: openDate.AddDays(11), Amount: money("-11.00"), Payee: "Shop", TransferAccount: "Savings", SourceLine: 2},
	}}
	for preview := 1; preview <= 2; preview++ {
		res, err := importer.PreviewRecords(t.Context(), file, e.acct.ID, imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingSkip})
		if err != nil {
			t.Fatal(err)
		}
		if refusals := res.Refusals(); len(refusals) > 0 {
			t.Fatalf("refused: %v", refusals)
		}
		for name, n := range map[string]readCount{"accounts": accounts, "payees": payees, "store": store, "creator": creator} {
			if n.copies != preview || n.calls == 0 {
				t.Errorf("after preview %d, %s: %d copies, %d calls", preview, name, n.copies, n.calls)
			}
		}
	}
}

// TestImport_PreviewSeesTheFileAsItIs gives one import service two previews
// with a change of the file between them: the second one must see the change.
func TestImport_PreviewSeesTheFileAsItIs(t *testing.T) {
	e := newTransferEnv(t)
	file := &imexport.ParseResult{Records: []imexport.ImportRecord{
		{Date: openDate.AddDays(10), Amount: money("-10.00"), Payee: "Shop", TransferAccount: "Savings", SourceLine: 1},
	}}
	preview := func() *imexport.ImportResult {
		t.Helper()
		res, err := e.importer.PreviewRecords(t.Context(), file, e.acct.ID, imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingNone})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := preview(); len(res.NewPayees()) != 1 || len(res.Refusals()) != 0 {
		t.Fatalf("first preview: new payees %v, refusals %v", res.NewPayees(), res.Refusals())
	}
	if err := payee.NewRepository(e.db).Create(t.Context(), payee.NewPayee("Shop")); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Account.Close(t.Context(), e.id("Savings"), openDate.AddDays(20)); err != nil {
		t.Fatal(err)
	}
	if res := preview(); len(res.NewPayees()) != 0 || len(res.Refusals()) != 1 {
		t.Errorf("second preview: new payees %v, refusals %v", res.NewPayees(), res.Refusals())
	}
}

// TestAdapters_ReadOnce changes the file after a ReadOnce copy of each adapter
// read it. The copy must keep its answer, and the adapter must see the change.
func TestAdapters_ReadOnce(t *testing.T) {
	e := newTransferEnv(t)
	shop := e.createPayee(t, "Shop", types.NullableID{})
	accounts := imexport.NewServiceAccountResolver(e.svc.Account)
	payees := imexport.NewServicePayeeFinder(e.svc.Payee)
	store := imexport.NewServiceTransactionStore(e.svc.Transaction, e.svc.Payee)
	creator := imexport.NewServiceTransactionCreator(e.db, e.svc.Transaction, e.svc.Payee, e.svc.Transfer)

	accountsOnce := accounts.(interface {
		ReadOnce() imexport.AccountResolver
	}).ReadOnce()
	payeesOnce := payees.(interface {
		ReadOnce() imexport.PayeeFinder
	}).ReadOnce()
	storeOnce := store.(interface {
		ReadOnce() imexport.TransactionStore
	}).ReadOnce()
	creatorOnce := creator.(interface {
		ReadOnce() imexport.TransactionCreator
	}).ReadOnce()

	// Each read gives true for the file as it was before the change.
	row := func() *transaction.Transaction {
		return transaction.NewTransaction(e.acct.ID, openDate.AddDays(10), money("-10.00"))
	}
	account := func(r imexport.AccountResolver) bool {
		id, err := r.ResolveAccountByName(t.Context(), "Savings")
		return err == nil && id == e.id("Savings")
	}
	payeeID := func(f imexport.PayeeFinder) bool {
		id, _, err := f.FindPayee(t.Context(), "Shop")
		return err == nil && id == shop.ID
	}
	payeeName := func(s imexport.TransactionStore) bool {
		name, err := s.GetPayeeName(t.Context(), shop.ID)
		return err == nil && name == "Shop"
	}
	plain := func(c imexport.TransactionCreator) bool {
		return c.CheckTransaction(t.Context(), row(), nil, "", nil) == nil
	}
	transferRow := func(c imexport.TransactionCreator) bool {
		_, err := c.CheckTransferRow(t.Context(), row(), e.id("Savings"), "", nil)
		return err == nil
	}
	check := func(when string, wantLive bool) {
		t.Helper()
		for _, r := range []struct {
			name       string
			once, live bool
		}{
			{"account", account(accountsOnce), account(accounts)},
			{"payee", payeeID(payeesOnce), payeeID(payees)},
			{"payee name", payeeName(storeOnce), payeeName(store)},
			{"plain row", plain(creatorOnce), plain(creator)},
			{"transfer row", transferRow(creatorOnce), transferRow(creator)},
		} {
			if !r.once || r.live != wantLive {
				t.Errorf("%s the change, %s: ReadOnce %v, adapter %v; want true, %v", when, r.name, r.once, r.live, wantLive)
			}
		}
	}
	check("before", true)
	for _, sql := range []string{
		`UPDATE payees SET name = 'Store'`,
		`UPDATE accounts SET active = FALSE, name = name || ' old'`,
	} {
		if _, err := e.db.Conn().ExecContext(t.Context(), sql); err != nil {
			t.Fatal(err)
		}
	}
	check("after", false)
}
