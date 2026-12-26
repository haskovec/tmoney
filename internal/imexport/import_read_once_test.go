package imexport_test

import (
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

func (c countAccounts) ResolveAccountByName(name string) (types.ID, error) {
	if !c.copy {
		return types.NilID, errLive
	}
	c.n.calls++
	return c.AccountResolver.ResolveAccountByName(name)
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

func (c countPayees) FindPayee(name string) (types.ID, types.NullableID, error) {
	if !c.copy {
		return types.NilID, types.NullableID{}, errLive
	}
	c.n.calls++
	return c.PayeeFinder.FindPayee(name)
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

func (c countStore) GetPayeeName(id types.ID) (string, error) {
	if !c.copy {
		return "", errLive
	}
	c.n.calls++
	return c.TransactionStore.GetPayeeName(id)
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

func (c countCreator) CheckTransaction(txn *transaction.Transaction, splits []*transaction.Split, newPayee string, taken map[types.ID]bool) error {
	if !c.copy {
		return errLive
	}
	c.n.calls++
	return c.TransactionCreator.CheckTransaction(txn, splits, newPayee, taken)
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
		res, err := importer.PreviewRecords(file, e.acct.ID, imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingSkip})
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
		res, err := e.importer.PreviewRecords(file, e.acct.ID, imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingNone})
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := preview(); len(res.NewPayees()) != 1 || len(res.Refusals()) != 0 {
		t.Fatalf("first preview: new payees %v, refusals %v", res.NewPayees(), res.Refusals())
	}
	if err := payee.NewRepository(e.db).Create(payee.NewPayee("Shop")); err != nil {
		t.Fatal(err)
	}
	if err := e.svc.Account.Close(e.id("Savings"), openDate.AddDays(20)); err != nil {
		t.Fatal(err)
	}
	if res := preview(); len(res.NewPayees()) != 0 || len(res.Refusals()) != 1 {
		t.Errorf("second preview: new payees %v, refusals %v", res.NewPayees(), res.Refusals())
	}
}
