package imexport

import (
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// Adapters that wire the import service interfaces to concrete services and
// repositories. Both the CLI and TUI use these so the wiring stays in one
// place.

// NewServiceCategoryResolver returns a CategoryResolver backed by a
// category.Service. A name is the full path of a category, as an export
// writes it and as the CLI takes it (category.MatchPath): "Food" for a
// top-level category, "Food:Groceries" for a subcategory. A name that names
// no category gives the nil ID and no error; a name that two categories have
// as their path (a top-level "Travel:Air" and the subcategory Air of Travel)
// is an AmbiguousCategoryError; any other failed read is an error.
//
// The resolver reads the categories once, at its first call that reads them
// with no error, and keeps them: build one for each preview or each Execute,
// as the CLI and the TUI do. An import creates no category, so the list does
// not go stale during a run. A failed read is not kept, so the next call
// reads again.
func NewServiceCategoryResolver(svc *category.Service) CategoryResolver {
	return &serviceCategoryResolver{svc: svc}
}

type serviceCategoryResolver struct {
	svc *category.Service
	all []*category.Category // nil until the first read with no error
}

func (r *serviceCategoryResolver) ResolveCategoryByName(name string) (types.ID, error) {
	if r.all == nil {
		all, err := r.svc.List()
		if err != nil {
			return types.ID{}, err
		}
		r.all = all
		if r.all == nil {
			r.all = []*category.Category{}
		}
	}
	switch matches := category.MatchPath(r.all, name); len(matches) {
	case 0:
		return types.ID{}, nil
	case 1:
		return matches[0].ID, nil
	default:
		return types.ID{}, &AmbiguousCategoryError{Category: strings.TrimSpace(name), Count: len(matches)}
	}
}

// AmbiguousCategoryError refuses an import row whose name is the path of
// more than one category: Execute does not write the row, and Errors names
// it. Only a name that holds a ':' can do this (a name from before the rule
// that refuses one), so the user renames one of the categories.
type AmbiguousCategoryError struct {
	Category string
	Count    int
}

// Error implements the error interface.
func (e *AmbiguousCategoryError) Error() string {
	return fmt.Sprintf("%d categories have the path %q; rename one of them, then import the row again", e.Count, e.Category)
}

// NewServicePayeeFinder returns a PayeeFinder backed by a payee.Service. It
// finds a payee by its name, then by an alias pattern, and never creates one.
func NewServicePayeeFinder(svc *payee.Service) PayeeFinder {
	return &servicePayeeFinder{svc: svc}
}

type servicePayeeFinder struct {
	svc *payee.Service
}

func (r *servicePayeeFinder) FindPayee(name string) (types.ID, types.NullableID, error) {
	p, err := r.svc.ResolvePayee(name)
	if err != nil {
		return types.ID{}, types.NullableID{}, err
	}
	if p == nil {
		return types.ID{}, types.NullableID{}, nil
	}

	var defaultCatID types.NullableID
	if p.DefaultCategoryID.Valid {
		defaultCatID = p.DefaultCategoryID
	}
	return p.ID, defaultCatID, nil
}

// NewServiceTransactionStore returns a TransactionStore backed by the
// transaction and payee services.
func NewServiceTransactionStore(transactions *transaction.Service, payees *payee.Service) TransactionStore {
	return &serviceTransactionStore{transactions: transactions, payees: payees}
}

type serviceTransactionStore struct {
	transactions *transaction.Service
	payees       *payee.Service
}

func (s *serviceTransactionStore) ListByAccount(accountID types.ID) ([]*transaction.Transaction, error) {
	return s.transactions.ListByAccount(accountID)
}

func (s *serviceTransactionStore) GetPayeeName(payeeID types.ID) (string, error) {
	if payeeID.IsNil() {
		return "", nil
	}
	p, err := s.payees.GetByID(payeeID)
	if err != nil {
		return "", fmt.Errorf("failed to read payee %s: %w", payeeID, err)
	}
	return p.Name, nil
}

func (s *serviceTransactionStore) GetBankReferenceID(txn *transaction.Transaction) string {
	if txn.HasBankReferenceID() {
		return txn.BankReferenceID.String
	}
	return ""
}

// NewServiceTransactionCreator returns a TransactionCreator backed by a
// transaction.Service. It creates a new payee with payees, in one database
// transaction with the row that names it.
func NewServiceTransactionCreator(database *db.DB, transactions *transaction.Service, payees *payee.Service) TransactionCreator {
	return &serviceTransactionCreator{db: database, transactions: transactions, payees: payees}
}

type serviceTransactionCreator struct {
	db           *db.DB
	transactions *transaction.Service
	payees       *payee.Service
}

func (c *serviceTransactionCreator) CreateTransaction(txn *transaction.Transaction, splits []*transaction.Split, newPayee string) error {
	if newPayee == "" {
		return createRow(c.transactions, txn, splits)
	}
	return c.db.WithTx(func(tx db.Queryer) error {
		// An earlier row of the import can have created the payee, so find it
		// before it is created.
		p, _, err := c.payees.InTx(tx).ResolveOrCreate(newPayee)
		if err != nil {
			return err
		}
		txn.SetPayee(p.ID)
		return createRow(c.transactions.InTx(tx), txn, splits)
	})
}

// createRow writes a plain row, or a row with its splits.
func createRow(svc *transaction.Service, txn *transaction.Transaction, splits []*transaction.Split) error {
	if len(splits) > 0 {
		return svc.CreateWithSplits(txn, splits)
	}
	return svc.Create(txn)
}

func (c *serviceTransactionCreator) MarkMatched(id types.ID, bankReferenceID string) (bool, error) {
	return c.transactions.MarkImportMatch(id, bankReferenceID)
}
