package imexport

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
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

func (r *serviceCategoryResolver) ResolveCategoryByName(ctx context.Context, name string) (types.ID, error) {
	if r.all == nil {
		all, err := r.svc.List(ctx)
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

// NewServiceAccountResolver returns an AccountResolver backed by an
// account.Service. The name must be the name of the account exactly, as an
// export writes it.
func NewServiceAccountResolver(svc *account.Service) AccountResolver {
	return &serviceAccountResolver{svc: svc}
}

type serviceAccountResolver struct {
	svc *account.Service
}

// ReadOnce implements readsOnce.
func (r *serviceAccountResolver) ReadOnce() AccountResolver {
	return &serviceAccountResolver{svc: r.svc.ReadOnce()}
}

func (r *serviceAccountResolver) ResolveAccountByName(ctx context.Context, name string) (types.ID, error) {
	acct, err := r.svc.GetByName(ctx, name)
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
		return types.ID{}, nil
	}
	if err != nil {
		return types.ID{}, err
	}
	return acct.ID, nil
}

// NewServicePayeeFinder returns a PayeeFinder backed by a payee.Service. It
// finds a payee by its name, then by an alias pattern, and never creates one.
func NewServicePayeeFinder(svc *payee.Service) PayeeFinder {
	return &servicePayeeFinder{svc: svc}
}

type servicePayeeFinder struct {
	svc *payee.Service
}

// ReadOnce implements readsOnce.
func (r *servicePayeeFinder) ReadOnce() PayeeFinder {
	return &servicePayeeFinder{svc: r.svc.ReadOnce()}
}

func (r *servicePayeeFinder) FindPayee(ctx context.Context, name string) (types.ID, types.NullableID, error) {
	p, err := r.svc.ResolvePayee(ctx, name)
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

// ReadOnce implements readsOnce. The store reads the payees once; the preview
// asks for the rows of the account one time.
func (s *serviceTransactionStore) ReadOnce() TransactionStore {
	return &serviceTransactionStore{transactions: s.transactions, payees: s.payees.ReadOnce()}
}

func (s *serviceTransactionStore) ListByAccount(ctx context.Context, accountID types.ID) ([]*transaction.Transaction, error) {
	return s.transactions.ListByAccount(ctx, accountID)
}

func (s *serviceTransactionStore) GetPayeeName(ctx context.Context, payeeID types.ID) (string, error) {
	if payeeID.IsNil() {
		return "", nil
	}
	p, err := s.payees.GetByID(ctx, payeeID)
	if err != nil {
		return "", fmt.Errorf("failed to read payee %s: %w", payeeID, err)
	}
	return p.Name, nil
}

func (s *serviceTransactionStore) GetSplits(ctx context.Context, transactionID types.ID) ([]*transaction.Split, error) {
	return s.transactions.GetSplits(ctx, transactionID)
}

func (s *serviceTransactionStore) GetBankReferenceID(txn *transaction.Transaction) string {
	if txn.HasBankReferenceID() {
		return txn.BankReferenceID.String
	}
	return ""
}

// NewServiceTransactionCreator returns a TransactionCreator backed by a
// transaction.Service and, for the transfers, a transfer.Service. It creates a
// new payee with payees, in one database transaction with the row that names
// it.
func NewServiceTransactionCreator(database *db.DB, transactions *transaction.Service, payees *payee.Service, transfers *transfer.Service) TransactionCreator {
	return &serviceTransactionCreator{db: database, transactions: transactions, payees: payees, transfers: transfers}
}

type serviceTransactionCreator struct {
	db           *db.DB
	transactions *transaction.Service
	payees       *payee.Service
	transfers    *transfer.Service
}

// ReadOnce implements readsOnce, for the Check methods. A write of the copy
// reads the database, as its services are bound to a transaction (InTx).
func (c *serviceTransactionCreator) ReadOnce() TransactionCreator {
	r := *c
	r.transactions = c.transactions.ReadOnce()
	r.transfers = c.transfers.ReadOnce()
	return &r
}

func (c *serviceTransactionCreator) CreateTransaction(ctx context.Context, txn *transaction.Transaction, splits []*transaction.Split, newPayee string) error {
	return c.db.WithTx(ctx, func(tx db.Queryer) error {
		if err := c.setNewPayee(ctx, tx, txn, newPayee); err != nil {
			return err
		}
		if err := checkImportLines(ctx, c.transfers.InTx(tx), txn, splits, nil); err != nil {
			return err
		}
		return createRow(ctx, c.transactions.InTx(tx), txn, splits)
	})
}

func (c *serviceTransactionCreator) CheckTransaction(ctx context.Context, txn *transaction.Transaction, splits []*transaction.Split, newPayee string, taken map[types.ID]bool) error {
	if err := checkNewPayee(txn, newPayee); err != nil {
		return err
	}
	if err := checkImportLines(ctx, c.transfers, txn, splits, taken); err != nil {
		return err
	}
	if len(splits) > 0 {
		return c.transactions.CheckCreateWithSplits(ctx, txn, splits)
	}
	return c.transactions.CheckCreate(ctx, txn)
}

// checkImportLines refuses a split with a transfer line whose other side can be
// on file already (see transfer.Service.CheckImportLine).
func checkImportLines(ctx context.Context, transfers *transfer.Service, txn *transaction.Transaction, splits []*transaction.Split, taken map[types.ID]bool) error {
	for _, split := range splits {
		if !split.TransferAccountID.Valid {
			continue
		}
		if err := transfers.CheckImportLine(ctx, split.TransferAccountID.ID, split.Amount, txn.Date, taken); err != nil {
			return err
		}
	}
	return nil
}

func (c *serviceTransactionCreator) CreateTransferRow(ctx context.Context, txn *transaction.Transaction, otherAccountID types.ID, newPayee string) error {
	return c.db.WithTx(ctx, func(tx db.Queryer) error {
		if err := c.setNewPayee(ctx, tx, txn, newPayee); err != nil {
			return err
		}
		_, err := c.transfers.InTx(tx).CreateFromRow(ctx, txn, otherAccountID)
		return err
	})
}

func (c *serviceTransactionCreator) CheckTransferRow(ctx context.Context, txn *transaction.Transaction, otherAccountID types.ID, newPayee string, taken map[types.ID]bool) (types.ID, error) {
	if err := checkNewPayee(txn, newPayee); err != nil {
		return types.NilID, err
	}
	return c.transfers.CheckFromRow(ctx, txn, otherAccountID, taken)
}

func (c *serviceTransactionCreator) FillTransferRow(ctx context.Context, id types.ID, txn *transaction.Transaction, newPayee string) (bool, error) {
	changed := false
	err := c.db.WithTx(ctx, func(tx db.Queryer) error {
		transactions := c.transactions.InTx(tx)
		leg, err := transactions.GetByID(ctx, id)
		if err != nil {
			return err
		}
		if takesNewPayee(leg, newPayee) {
			if err := c.setNewPayee(ctx, tx, txn, newPayee); err != nil {
				return err
			}
		}
		changed, err = transactions.FillImportLeg(ctx, id, txn)
		return err
	})
	return changed && err == nil, err
}

func (c *serviceTransactionCreator) CheckFillTransferRow(ctx context.Context, leg, txn *transaction.Transaction, newPayee string) (bool, error) {
	takes := takesNewPayee(leg, newPayee)
	if takes {
		if err := checkNewPayee(txn, newPayee); err != nil {
			return false, err
		}
	}
	return takes, c.transactions.CheckImportLeg(ctx, leg, txn)
}

// takesNewPayee reports whether leg gets the payee of the name newPayee.
// A leg that keeps its own payee, or that is locked, needs no new one.
func takesNewPayee(leg *transaction.Transaction, newPayee string) bool {
	return newPayee != "" && !leg.HasPayee() && !leg.IsVoid() && !leg.IsReconciled()
}

// checkNewPayee is setNewPayee for a check: it creates no payee, but refuses the
// name that setNewPayee refuses. txn gets the ID of no payee on file, so that
// the next checks see a row with a payee; the check does not write txn.
func checkNewPayee(txn *transaction.Transaction, newPayee string) error {
	if newPayee == "" {
		return nil
	}
	if err := payee.CheckNewName(newPayee); err != nil {
		return err
	}
	txn.SetPayee(types.NewID())
	return nil
}

// setNewPayee gives txn the payee of the name newPayee, which it finds or
// creates; "" gives none. An earlier row of the import can have created the
// payee, so it finds it before it creates it.
func (c *serviceTransactionCreator) setNewPayee(ctx context.Context, tx db.Queryer, txn *transaction.Transaction, newPayee string) error {
	if newPayee == "" {
		return nil
	}
	p, _, err := c.payees.InTx(tx).ResolveOrCreate(ctx, newPayee)
	if err != nil {
		return err
	}
	txn.SetPayee(p.ID)
	return nil
}

// createRow writes a plain row, or a row with its splits.
func createRow(ctx context.Context, svc *transaction.Service, txn *transaction.Transaction, splits []*transaction.Split) error {
	if len(splits) > 0 {
		return svc.CreateWithSplits(ctx, txn, splits)
	}
	return svc.Create(ctx, txn)
}

func (c *serviceTransactionCreator) MarkMatched(ctx context.Context, id types.ID, bankReferenceID string) (bool, error) {
	return c.transactions.MarkImportMatch(ctx, id, bankReferenceID)
}

func (c *serviceTransactionCreator) CheckMarkMatched(ctx context.Context, matched *transaction.Transaction, bankReferenceID string) error {
	return c.transactions.CheckImportMatch(ctx, matched, bankReferenceID)
}
