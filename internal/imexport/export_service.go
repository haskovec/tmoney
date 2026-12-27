package imexport

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// ExportOptions configures the export behavior.
type ExportOptions struct {
	// Format specifies the output format (csv or qif).
	Format Format
	// AccountID filters transactions to a specific account. Nil means all accounts.
	AccountID *types.ID
	// StartDate filters transactions on or after this date. Nil means no lower bound.
	StartDate *types.Date
	// EndDate filters transactions on or before this date. Nil means no upper bound.
	EndDate *types.Date
}

// ExportResult holds the summary of an export operation.
type ExportResult struct {
	// TransactionCount is the number of transactions exported.
	TransactionCount int
	// AccountCount is the number of accounts included.
	AccountCount int
}

// AccountProvider retrieves accounts for export.
type AccountProvider interface {
	List(ctx context.Context, activeOnly bool) ([]*account.Account, error)
	GetByID(ctx context.Context, id types.ID) (*account.Account, error)
}

// TransactionProvider retrieves transactions for export.
type TransactionProvider interface {
	ListByAccount(ctx context.Context, accountID types.ID) ([]*transaction.Transaction, error)
	ListByAccountAndDateRange(ctx context.Context, accountID types.ID, startDate, endDate types.Date) ([]*transaction.Transaction, error)
}

// SplitProvider retrieves splits for export.
type SplitProvider interface {
	GetSplits(ctx context.Context, transactionID types.ID) ([]*transaction.Split, error)
}

// PayeeProvider retrieves payee names for export.
type PayeeProvider interface {
	GetByID(ctx context.Context, id types.ID) (*payee.Payee, error)
}

// CategoryProvider retrieves categories for export.
type CategoryProvider interface {
	GetByID(ctx context.Context, id types.ID) (*category.Category, error)
	GetWithParent(ctx context.Context, id types.ID) (*category.Category, *category.Category, error)
}

// ExportService orchestrates the export workflow: query, resolve, and write.
type ExportService struct {
	accounts     AccountProvider
	transactions TransactionProvider
	splits       SplitProvider
	payees       PayeeProvider
	categories   CategoryProvider
}

// NewExportService creates a new ExportService.
func NewExportService(
	accounts AccountProvider,
	transactions TransactionProvider,
	splits SplitProvider,
	payees PayeeProvider,
	categories CategoryProvider,
) *ExportService {
	return &ExportService{
		accounts:     accounts,
		transactions: transactions,
		splits:       splits,
		payees:       payees,
		categories:   categories,
	}
}

// Export writes transactions to w in the specified format.
func (s *ExportService) Export(ctx context.Context, w io.Writer, opts ExportOptions) (*ExportResult, error) {
	if opts.Format != FormatCSV && opts.Format != FormatQIF {
		return nil, fmt.Errorf("unsupported export format: %s (must be csv or qif)", opts.Format)
	}

	// Collect accounts to export
	accounts, err := s.resolveAccounts(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("resolving accounts: %w", err)
	}

	if len(accounts) == 0 {
		return nil, fmt.Errorf("no accounts found for export")
	}

	// Build lookup caches to avoid repeated DB queries
	payeeCache := make(map[string]string)       // payeeID -> name
	categoryCache := make(map[string]string)    // categoryID -> full path
	accountNameCache := make(map[string]string) // accountID -> name

	for _, acct := range accounts {
		accountNameCache[acct.ID.String()] = acct.Name
	}

	var allRecords []ExportRecord
	result := &ExportResult{}

	for _, acct := range accounts {
		txns, err := s.queryTransactions(ctx, acct.ID, opts)
		if err != nil {
			return nil, fmt.Errorf("querying transactions for account %s: %w", acct.Name, err)
		}

		for _, txn := range txns {
			// Skip void transactions
			if txn.IsVoid() {
				continue
			}

			record, err := s.buildExportRecord(ctx, txn, acct, payeeCache, categoryCache, accountNameCache)
			if err != nil {
				return nil, fmt.Errorf("building export record: %w", err)
			}

			allRecords = append(allRecords, *record)
			result.TransactionCount++
		}
	}

	if result.TransactionCount == 0 {
		return nil, fmt.Errorf("no transactions found for the given filters")
	}

	result.AccountCount = len(accounts)

	// Write in the requested format
	switch opts.Format {
	case FormatCSV:
		if err := WriteCSV(w, allRecords); err != nil {
			return nil, fmt.Errorf("writing CSV: %w", err)
		}
	case FormatQIF:
		// One account is one list with no account header. An export of all
		// accounts gives each account a section with its name and its type:
		// without them, no reader can tell which account a row belongs to.
		if opts.AccountID != nil {
			err = WriteQIF(w, allRecords, string(accounts[0].Type))
		} else {
			accountTypes := make(map[string]string, len(accounts))
			for _, acct := range accounts {
				accountTypes[acct.Name] = string(acct.Type)
			}
			err = WriteQIFAccounts(w, allRecords, accountTypes)
		}
		if err != nil {
			return nil, fmt.Errorf("writing QIF: %w", err)
		}
	}

	return result, nil
}

// resolveAccounts determines which accounts to export.
func (s *ExportService) resolveAccounts(ctx context.Context, opts ExportOptions) ([]*account.Account, error) {
	if opts.AccountID != nil {
		acct, err := s.accounts.GetByID(ctx, *opts.AccountID)
		if err != nil {
			return nil, err
		}
		return []*account.Account{acct}, nil
	}

	// All accounts (including closed, since they may have historical transactions)
	return s.accounts.List(ctx, false)
}

// queryTransactions fetches transactions for an account, optionally filtered by date range.
func (s *ExportService) queryTransactions(ctx context.Context, accountID types.ID, opts ExportOptions) ([]*transaction.Transaction, error) {
	if opts.StartDate != nil && opts.EndDate != nil {
		return s.transactions.ListByAccountAndDateRange(ctx, accountID, *opts.StartDate, *opts.EndDate)
	}

	txns, err := s.transactions.ListByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}

	// Apply partial date filters
	if opts.StartDate != nil || opts.EndDate != nil {
		var filtered []*transaction.Transaction
		for _, txn := range txns {
			if opts.StartDate != nil && txn.Date.Before(*opts.StartDate) {
				continue
			}
			if opts.EndDate != nil && txn.Date.After(*opts.EndDate) {
				continue
			}
			filtered = append(filtered, txn)
		}
		return filtered, nil
	}

	return txns, nil
}

// buildExportRecord converts a transaction to an ExportRecord, resolving related entities.
func (s *ExportService) buildExportRecord(ctx context.Context,
	txn *transaction.Transaction,
	acct *account.Account,
	payeeCache map[string]string,
	categoryCache map[string]string,
	accountNameCache map[string]string,
) (*ExportRecord, error) {
	record := &ExportRecord{
		Date:    txn.Date.String(),
		Account: acct.Name,
		Amount:  exportAmount(txn.Amount),
		Status:  txn.Status.Code(),
	}

	// Resolve payee
	if txn.HasPayee() {
		name, err := lookupName(s.resolvePayeeName(ctx, txn.PayeeID.ID, payeeCache))
		if err != nil {
			return nil, fmt.Errorf("reading payee %s of transaction %s: %w", txn.PayeeID.ID, txn.ID, err)
		}
		record.Payee = name
	}

	// Resolve memo
	if txn.Memo.Valid {
		record.Memo = txn.Memo.String
	}

	// Resolve check number
	if txn.CheckNumber.Valid {
		record.CheckNumber = txn.CheckNumber.String
	}

	// Resolve transfer account
	if txn.IsTransfer() {
		name, err := lookupName(s.resolveAccountName(ctx, txn.TransferAccountID.ID, accountNameCache))
		if err != nil {
			return nil, fmt.Errorf("reading transfer account %s of transaction %s: %w", txn.TransferAccountID.ID, txn.ID, err)
		}
		record.TransferAccount = name
	}

	// Resolve category or splits
	splits, err := s.splits.GetSplits(ctx, txn.ID)
	if err != nil {
		return nil, fmt.Errorf("listing splits for transaction %s: %w", txn.ID.String(), err)
	}

	if len(splits) > 0 {
		// Split transaction: leave Category empty on parent, add ExportSplits.
		// A transfer line names its target account; it may have no category.
		for _, split := range splits {
			catName := ""
			if split.NullableCategoryID().Valid {
				catName, err = lookupName(s.resolveCategoryPath(ctx, split.CategoryID, categoryCache))
				if err != nil {
					return nil, fmt.Errorf("reading category %s of a split of transaction %s: %w", split.CategoryID, txn.ID, err)
				}
			}

			transferName := ""
			if split.TransferAccountID.Valid {
				transferName, err = lookupName(s.resolveAccountName(ctx, split.TransferAccountID.ID, accountNameCache))
				if err != nil {
					return nil, fmt.Errorf("reading transfer account %s of a split of transaction %s: %w", split.TransferAccountID.ID, txn.ID, err)
				}
			}

			splitMemo := ""
			if split.Memo.Valid {
				splitMemo = split.Memo.String
			}

			record.Splits = append(record.Splits, ExportSplit{
				Category:        catName,
				Amount:          exportAmount(split.Amount),
				Memo:            splitMemo,
				TransferAccount: transferName,
			})
		}
	} else if txn.HasCategory() {
		// Regular transaction with category
		catName, err := lookupName(s.resolveCategoryPath(ctx, txn.CategoryID.ID, categoryCache))
		if err != nil {
			return nil, fmt.Errorf("reading category %s of transaction %s: %w", txn.CategoryID.ID, txn.ID, err)
		}
		record.Category = catName
	}

	return record, nil
}

// exportAmount writes an amount exactly: with two decimal places, or with the
// four that the file stores when the amount has a part of a cent. A float
// rounded such an amount to cents, so the lines of a split could add up to
// another amount than its parent row, and the import refused the split.
func exportAmount(m types.Money) string {
	d := m.Decimal()
	if d.Equal(d.Round(2)) {
		return d.StringFixed(2)
	}
	return d.String()
}

// lookupName gives the name that a lookup read, and "" for a row that is not
// on file. Any other failed read is an error: an export must not write a
// payee, a category or a transfer account as empty because a read failed.
func lookupName(name string, err error) (string, error) {
	if err == nil {
		return name, nil
	}
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); ok {
		return "", nil
	}
	return "", err
}

// resolvePayeeName returns the payee name, using cache.
func (s *ExportService) resolvePayeeName(ctx context.Context, payeeID types.ID, cache map[string]string) (string, error) {
	key := payeeID.String()
	if name, ok := cache[key]; ok {
		return name, nil
	}

	payee, err := s.payees.GetByID(ctx, payeeID)
	if err != nil {
		return "", err
	}

	cache[key] = payee.Name
	return payee.Name, nil
}

// resolveCategoryPath returns the full category path (e.g. "Food:Groceries"), using cache.
func (s *ExportService) resolveCategoryPath(ctx context.Context, categoryID types.ID, cache map[string]string) (string, error) {
	key := categoryID.String()
	if path, ok := cache[key]; ok {
		return path, nil
	}

	cat, parent, err := s.categories.GetWithParent(ctx, categoryID)
	if err != nil {
		return "", err
	}

	path := cat.Name
	if parent != nil {
		path = parent.Name + ":" + cat.Name
	}

	cache[key] = path
	return path, nil
}

// resolveAccountName returns the account name, using cache.
func (s *ExportService) resolveAccountName(ctx context.Context, accountID types.ID, cache map[string]string) (string, error) {
	key := accountID.String()
	if name, ok := cache[key]; ok {
		return name, nil
	}

	acct, err := s.accounts.GetByID(ctx, accountID)
	if err != nil {
		return "", err
	}

	cache[key] = acct.Name
	return acct.Name, nil
}
