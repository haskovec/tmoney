package imexport

import (
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// ImportAction represents the action to take for an imported transaction.
type ImportAction string

const (
	// ImportActionNew creates a new transaction.
	ImportActionNew ImportAction = "new"
	// ImportActionMatch updates an existing matched transaction.
	ImportActionMatch ImportAction = "match"
	// ImportActionSkip skips the imported row.
	ImportActionSkip ImportAction = "skip"
	// ImportActionReview requires user review (low-confidence match).
	ImportActionReview ImportAction = "review"
)

// ImportRow represents a single row in the import review, combining the
// parsed record, match result, and the user-chosen action.
type ImportRow struct {
	Record     *ImportRecord
	Match      MatchResult
	Action     ImportAction
	CategoryID types.NullableID
	PayeeID    types.NullableID
	// NewPayee is true when the record names a payee that is not on file (no
	// name and no alias matches it). The preview writes nothing, so it does
	// not create the payee: Execute creates it with the row.
	NewPayee bool
	// UnknownCategory is true when the record of a row that is not a split
	// names a category that is not on file. Execute writes the row with no
	// category; UnknownCategories lists such names for the summary.
	UnknownCategory bool
	// Failed is true when Execute could not write the row (Errors names it).
	Failed bool
	// categoryErr refuses the row in Execute: its category is the path of
	// more than one category (AmbiguousCategoryError). A split line with
	// such a category refuses its row the same way.
	categoryErr error
}

// UnknownCategory is a category name that rows of an import give but that is
// not on file. Rows counts those rows; each goes in with no category.
type UnknownCategory struct {
	Name string
	Rows int
}

// String gives the name and its row count, as "Groceries (3 rows)".
func (u UnknownCategory) String() string {
	if u.Rows == 1 {
		return fmt.Sprintf("%s (1 row)", u.Name)
	}
	return fmt.Sprintf("%s (%d rows)", u.Name, u.Rows)
}

// UnknownCategoriesText joins the list for a one-line summary, as
// "Groceries (3 rows), Fuel (1 row)".
func UnknownCategoriesText(list []UnknownCategory) string {
	parts := make([]string, len(list))
	for i, u := range list {
		parts[i] = u.String()
	}
	return strings.Join(parts, ", ")
}

// ImportResult holds the summary of an import operation. Execute sets the
// counts: each row of Rows counts once, in Created, Updated, Unchanged, Skipped
// or Failed.
type ImportResult struct {
	Rows    []ImportRow
	Created int
	// Updated counts the matched rows that Execute changed (see
	// TransactionCreator.MarkMatched).
	Updated int
	// Unchanged counts the matched rows that needed no change: already
	// cleared with a bank reference ID, reconciled or void.
	Unchanged int
	Skipped   int
	// Failed counts the rows that Execute could not write. Errors names each.
	Failed   int
	Errors   []string
	DateFrom types.Date
	DateTo   types.Date
}

// TotalAmount returns the total amount of non-skipped rows.
func (r *ImportResult) TotalAmount() types.Money {
	total := types.ZeroMoney
	for _, row := range r.Rows {
		if row.Action != ImportActionSkip {
			total = total.Add(row.Record.Amount)
		}
	}
	return total
}

// NewCount returns the number of new rows.
func (r *ImportResult) NewCount() int {
	count := 0
	for _, row := range r.Rows {
		if row.Action == ImportActionNew {
			count++
		}
	}
	return count
}

// MatchCount returns the number of matched rows.
func (r *ImportResult) MatchCount() int {
	count := 0
	for _, row := range r.Rows {
		if row.Action == ImportActionMatch {
			count++
		}
	}
	return count
}

// SkipCount returns the number of skipped rows.
func (r *ImportResult) SkipCount() int {
	count := 0
	for _, row := range r.Rows {
		if row.Action == ImportActionSkip {
			count++
		}
	}
	return count
}

// NewPayees returns the payees that Execute will create, in the order of
// their first row: the names of the rows that it creates (new and review
// rows) whose payee is not on file. Each name comes once, as the first row
// that names it creates the payee and the next rows find it by its name.
func (r *ImportResult) NewPayees() []string {
	var names []string
	seen := make(map[string]bool)
	for _, row := range r.Rows {
		if !row.NewPayee || seen[row.Record.Payee] {
			continue
		}
		if row.Action != ImportActionNew && row.Action != ImportActionReview {
			continue
		}
		seen[row.Record.Payee] = true
		names = append(names, row.Record.Payee)
	}
	return names
}

// UnknownCategories gives each category name that is not on file, with the
// number of rows that name it, in the order of the first such row. It counts
// the rows that go in with no category: the rows that Execute creates (new
// and review rows), and after Execute only the rows that did not fail. A
// split row is not counted: a line whose category is not on file refuses it.
func (r *ImportResult) UnknownCategories() []UnknownCategory {
	var list []UnknownCategory
	index := make(map[string]int)
	for _, row := range r.Rows {
		if !row.UnknownCategory || row.Failed {
			continue
		}
		if row.Action != ImportActionNew && row.Action != ImportActionReview {
			continue
		}
		name := strings.TrimSpace(row.Record.Category)
		i, ok := index[name]
		if !ok {
			i = len(list)
			index[name] = i
			list = append(list, UnknownCategory{Name: name})
		}
		list[i].Rows++
	}
	return list
}

// ReviewCount returns the number of rows requiring review.
func (r *ImportResult) ReviewCount() int {
	count := 0
	for _, row := range r.Rows {
		if row.Action == ImportActionReview {
			count++
		}
	}
	return count
}

// DuplicateHandling specifies how to treat matched transactions.
type DuplicateHandling string

const (
	// DuplicateHandlingSkip skips matched rows (don't import duplicates).
	DuplicateHandlingSkip DuplicateHandling = "skip"
	// DuplicateHandlingUpdate updates existing matched transactions.
	DuplicateHandlingUpdate DuplicateHandling = "update"
	// DuplicateHandlingNone disables duplicate detection entirely.
	DuplicateHandlingNone DuplicateHandling = "none"
)

// ImportOptions configures the import behavior.
type ImportOptions struct {
	// Format overrides the auto-detected file format.
	Format Format
	// DuplicateHandling specifies how matched transactions are treated.
	DuplicateHandling DuplicateHandling
}

// CategoryResolver looks up a category by its hierarchical name (e.g.
// "Food:Groceries"). It only reads. A name that names no category gives the
// nil ID and no error; a failed read is an error, so that the preview does not
// show a row with no category when the category is on file.
type CategoryResolver interface {
	ResolveCategoryByName(name string) (types.ID, error)
}

// PayeeFinder finds the payee that an imported name names: by its name, then
// by an alias pattern. It returns the payee ID and its default category ID (if
// any). It only reads, so a preview writes nothing: Execute creates a payee
// that it does not find (see TransactionCreator). A name that names no payee
// gives the nil ID and no error; a failed read is an error, so that the
// preview does not show a payee on file as a new payee.
type PayeeFinder interface {
	FindPayee(name string) (payeeID types.ID, defaultCategoryID types.NullableID, err error)
}

// TransactionStore provides access to existing transactions for matching.
type TransactionStore interface {
	ListByAccount(accountID types.ID) ([]*transaction.Transaction, error)
	// GetPayeeName returns the name of a payee, or "" for the nil ID. A failed
	// read is an error: an empty name could hide a duplicate from the matcher.
	GetPayeeName(payeeID types.ID) (string, error)
	GetBankReferenceID(txn *transaction.Transaction) string
}

// TransactionCreator creates or updates transactions during import execution.
// Only Execute calls it.
type TransactionCreator interface {
	// CreateTransaction writes txn with its splits (none for a plain row).
	// When newPayee is not "", it first gives txn the payee of that name,
	// which it finds or creates, in the database transaction of the row: a
	// row that is refused leaves no new payee.
	CreateTransaction(txn *transaction.Transaction, splits []*transaction.Split, newPayee string) error
	// MarkMatched marks the row on file that an imported row matched, as it
	// is now in the database: an uncleared row becomes cleared, and a row
	// with no bank reference ID gets bankReferenceID. It writes nothing else,
	// and leaves a void or a reconciled row as it is. It returns true when it
	// changed the row (see transaction.Service.MarkImportMatch).
	MarkMatched(id types.ID, bankReferenceID string) (changed bool, err error)
}

// RowsFailedError is the error of an Execute that could not write each row
// that it was to write. Each row is written in a database transaction of its
// own, so the rows that it wrote stay written, and the result counts them;
// ImportResult.Errors names each row that failed.
type RowsFailedError struct {
	// Failed is the number of rows that were not written.
	Failed int
	// Total is the number of rows that Execute was to write: each row that
	// it did not skip.
	Total int
}

// Error implements the error interface.
func (e *RowsFailedError) Error() string {
	return fmt.Sprintf("%d of %d rows were not imported", e.Failed, e.Total)
}

// MissingSplitCategoryError refuses a split row whose line names a category
// that is not on file. Execute does not drop the line: the other lines would
// not add up to the row's amount, and with no line left the row would go in as
// a plain row with no category.
type MissingSplitCategoryError struct {
	Category string
}

// Error implements the error interface.
func (e *MissingSplitCategoryError) Error() string {
	if e.Category == "" {
		return "a split line has no category"
	}
	return fmt.Sprintf("the category %q of a split line is not on file; create it, then import the row again", e.Category)
}

// TransferSplitLineError refuses a split row with a transfer line (a line
// with a TransferAccount). The import does not write a transfer line, so it
// does not write the row: without the line, the other lines would not add up
// to the row's amount, and with no line left the row would go in as a plain
// row with no category.
type TransferSplitLineError struct {
	Account string
}

// Error implements the error interface.
func (e *TransferSplitLineError) Error() string {
	return fmt.Sprintf("a split line is a transfer to %q, and the import cannot write a transfer line; enter the row by hand", e.Account)
}

// ImportService orchestrates the import workflow: parse, match, categorize, and apply.
type ImportService struct {
	categoryResolver   CategoryResolver
	payeeFinder        PayeeFinder
	transactionStore   TransactionStore
	transactionCreator TransactionCreator
	matcher            *Matcher
}

// NewImportService creates a new ImportService.
func NewImportService(
	categoryResolver CategoryResolver,
	payeeFinder PayeeFinder,
	transactionStore TransactionStore,
	transactionCreator TransactionCreator,
) *ImportService {
	return &ImportService{
		categoryResolver:   categoryResolver,
		payeeFinder:        payeeFinder,
		transactionStore:   transactionStore,
		transactionCreator: transactionCreator,
		matcher:            NewDefaultMatcher(),
	}
}

// Parse reads and parses an import file, returning the intermediate records.
func (s *ImportService) Parse(r io.Reader, format Format) (*ParseResult, error) {
	switch format {
	case FormatCSV:
		return ParseCSV(r)
	case FormatQIF:
		return ParseQIF(r)
	case FormatOFX:
		return ParseOFX(r)
	default:
		return nil, fmt.Errorf("unsupported import format: %s", format)
	}
}

// Preview parses the file, runs matching and auto-categorization, and returns
// the import result ready for user review. It only reads: it writes nothing to
// the database, so a cancel after it leaves the file as it was. A payee that
// is not on file is marked NewPayee, and Execute creates it.
//
// Callers that need to inspect or filter the parsed records before running
// the preview (e.g. picking one source account out of a multi-account CSV)
// should use Parse + PreviewRecords instead.
func (s *ImportService) Preview(r io.Reader, format Format, accountID types.ID, opts ImportOptions) (*ImportResult, error) {
	parseResult, err := s.Parse(r, format)
	if err != nil {
		return nil, fmt.Errorf("failed to parse import file: %w", err)
	}
	return s.PreviewRecords(parseResult, accountID, opts)
}

// PreviewRecords runs matching and auto-categorization against an already
// parsed (and optionally filtered) ParseResult. Like Preview, it writes
// nothing. A failed read of a payee or a category is an error.
func (s *ImportService) PreviewRecords(parseResult *ParseResult, accountID types.ID, opts ImportOptions) (*ImportResult, error) {
	if parseResult == nil {
		return nil, fmt.Errorf("parseResult is nil")
	}

	if len(parseResult.Records) == 0 && !parseResult.HasErrors() {
		return nil, fmt.Errorf("no transactions found in import file")
	}

	result := &ImportResult{}

	// Collect parse errors
	for _, pe := range parseResult.Errors {
		result.Errors = append(result.Errors, pe.Error())
	}

	if len(parseResult.Records) == 0 {
		return result, nil
	}

	// Get existing transactions for matching
	var matchResults []MatchResult
	if opts.DuplicateHandling != DuplicateHandlingNone {
		existing, err := s.buildExistingTransactions(accountID)
		if err != nil {
			return nil, fmt.Errorf("failed to load existing transactions: %w", err)
		}
		matchResults = s.matcher.MatchAll(parseResult.Records, existing)
	} else {
		// No matching - all records are new
		matchResults = make([]MatchResult, len(parseResult.Records))
		for i := range parseResult.Records {
			matchResults[i] = MatchResult{
				ImportRecord: &parseResult.Records[i],
				Confidence:   MatchConfidenceNone,
			}
		}
	}

	// Build import rows with actions and auto-categorization
	result.Rows = make([]ImportRow, len(matchResults))
	for i, mr := range matchResults {
		row := ImportRow{
			Record: mr.ImportRecord,
			Match:  mr,
		}

		// Determine action based on match confidence and duplicate handling
		switch {
		case mr.Confidence == MatchConfidenceNone:
			row.Action = ImportActionNew
		case mr.Confidence == MatchConfidenceHigh && opts.DuplicateHandling == DuplicateHandlingSkip:
			row.Action = ImportActionSkip
		case mr.Confidence == MatchConfidenceHigh && opts.DuplicateHandling == DuplicateHandlingUpdate:
			row.Action = ImportActionMatch
		case mr.Confidence == MatchConfidenceLow:
			row.Action = ImportActionReview
		default:
			row.Action = ImportActionNew
		}

		// Auto-categorize and resolve payee
		if err := s.autoCategorize(&row); err != nil {
			return nil, err
		}

		result.Rows[i] = row
	}

	// Calculate date range
	s.calculateDateRange(result)

	return result, nil
}

// Execute applies the import actions to the database: it creates the new and
// the review rows, and marks the matched rows (see TransactionCreator). Each
// row is written in a database transaction of its own, and a row that fails
// does not stop the next rows. Each row counts once in the result: Created,
// Updated, Unchanged, Skipped or Failed. When a row fails, Execute returns a
// *RowsFailedError, and Errors names the row; the rows that it wrote stay
// written.
func (s *ImportService) Execute(result *ImportResult, accountID types.ID) error {
	result.Created = 0
	result.Updated = 0
	result.Unchanged = 0
	result.Skipped = 0
	result.Failed = 0

	for i := range result.Rows {
		result.Rows[i].Failed = false
	}
	fail := func(row *ImportRow, format string, args ...any) {
		row.Failed = true
		result.Failed++
		result.Errors = append(result.Errors,
			fmt.Sprintf("row %d: ", row.Record.SourceLine)+fmt.Sprintf(format, args...))
	}

	for i := range result.Rows {
		row := &result.Rows[i]

		switch row.Action {
		case ImportActionSkip:
			result.Skipped++

		case ImportActionNew, ImportActionReview:
			txn, splits, err := s.buildTransaction(row, accountID)
			if err != nil {
				fail(row, "failed to build transaction: %v", err)
				continue
			}

			newPayee := ""
			if row.NewPayee {
				newPayee = row.Record.Payee
			}
			if err := s.transactionCreator.CreateTransaction(txn, splits, newPayee); err != nil {
				kind := "transaction"
				if len(splits) > 0 {
					kind = "split transaction"
				}
				fail(row, "failed to create %s: %v", kind, err)
				continue
			}
			result.Created++

		case ImportActionMatch:
			if row.Match.MatchedTransaction == nil {
				fail(row, "match action but no matched transaction")
				continue
			}
			changed, err := s.transactionCreator.MarkMatched(row.Match.MatchedTransaction.ID, row.Record.BankReferenceID)
			if err != nil {
				fail(row, "failed to update matched transaction: %v", err)
				continue
			}
			if changed {
				result.Updated++
			} else {
				result.Unchanged++
			}

		default:
			fail(row, "unknown import action %q", row.Action)
		}
	}

	if result.Failed > 0 {
		return &RowsFailedError{Failed: result.Failed, Total: len(result.Rows) - result.Skipped}
	}
	return nil
}

// buildExistingTransactions loads existing transactions and wraps them for matching.
func (s *ImportService) buildExistingTransactions(accountID types.ID) ([]ExistingTransaction, error) {
	txns, err := s.transactionStore.ListByAccount(accountID)
	if err != nil {
		return nil, err
	}

	existing := make([]ExistingTransaction, len(txns))
	for i, txn := range txns {
		payeeName, err := s.transactionStore.GetPayeeName(txn.PayeeID.ID)
		if err != nil {
			return nil, err
		}
		existing[i] = ExistingTransaction{
			Transaction:     txn,
			PayeeName:       payeeName,
			BankReferenceID: s.transactionStore.GetBankReferenceID(txn),
		}
	}

	return existing, nil
}

// autoCategorize finds the payee and the category of an import row. It only
// reads: a payee that is not on file is marked NewPayee for Execute to create.
func (s *ImportService) autoCategorize(row *ImportRow) error {
	// Find the payee
	if row.Record.Payee != "" && s.payeeFinder != nil {
		payeeID, defaultCatID, err := s.payeeFinder.FindPayee(row.Record.Payee)
		if err != nil {
			return fmt.Errorf("row %d: failed to find payee %q: %w", row.Record.SourceLine, row.Record.Payee, err)
		}
		if payeeID.IsNil() {
			row.NewPayee = true
		} else {
			row.PayeeID = types.NullableID{ID: payeeID, Valid: true}

			// Use payee's default category if no category specified
			if row.Record.Category == "" && !row.Record.IsSplit() && defaultCatID.Valid {
				row.CategoryID = defaultCatID
			}
		}
	}

	// Resolve explicit category from import record. Only a row that Execute
	// creates (a new or a review row) is written with its category, so a
	// skipped or matched row does not need it.
	creates := row.Action == ImportActionNew || row.Action == ImportActionReview
	if creates && row.Record.Category != "" && !row.Record.IsSplit() && s.categoryResolver != nil {
		catID, err := s.categoryResolver.ResolveCategoryByName(row.Record.Category)
		if _, ambiguous := errors.AsType[*AmbiguousCategoryError](err); ambiguous {
			// The row alone is refused, in Execute, as a split row is.
			row.categoryErr = err
			return nil
		}
		if err != nil {
			return fmt.Errorf("row %d: failed to find category %q: %w", row.Record.SourceLine, row.Record.Category, err)
		}
		if catID.IsNil() {
			row.UnknownCategory = true
		} else {
			row.CategoryID = types.NullableID{ID: catID, Valid: true}
		}
	}
	return nil
}

// buildTransaction creates a transaction.Transaction from an import row.
func (s *ImportService) buildTransaction(row *ImportRow, accountID types.ID) (*transaction.Transaction, []*transaction.Split, error) {
	if row.categoryErr != nil {
		return nil, nil, fmt.Errorf("failed to find category %q: %w", row.Record.Category, row.categoryErr)
	}
	txn := transaction.NewTransaction(accountID, row.Record.Date, row.Record.Amount)

	// Set payee
	if row.PayeeID.Valid {
		txn.SetPayee(row.PayeeID.ID)
	}

	// Set category (only for non-split transactions)
	if row.CategoryID.Valid && !row.Record.IsSplit() {
		txn.SetCategory(row.CategoryID.ID)
	}

	// Set memo
	if row.Record.Memo != "" {
		txn.SetMemo(row.Record.Memo)
	}

	// Set check number
	if row.Record.CheckNumber != "" {
		txn.SetCheckNumber(row.Record.CheckNumber)
	}

	// Set bank reference ID
	if row.Record.BankReferenceID != "" {
		txn.SetBankReferenceID(row.Record.BankReferenceID)
	}

	// Set status from import
	if row.Record.Status != "" {
		status := parseImportStatus(row.Record.Status)
		txn.SetStatus(status)
	}

	if !row.Record.IsSplit() {
		return txn, nil, nil
	}

	// Each line of a split row needs its category. A line is never dropped:
	// the other lines would not add up to the row's amount, and with no line
	// left the row would go in as a plain row with no category. So a line
	// whose category is not on file refuses the row, and so does a transfer
	// line, which the import does not write.
	if s.categoryResolver == nil {
		return nil, nil, fmt.Errorf("no category resolver for the split lines")
	}
	splits := make([]*transaction.Split, 0, len(row.Record.Splits))
	for _, importSplit := range row.Record.Splits {
		if importSplit.TransferAccount != "" {
			return nil, nil, &TransferSplitLineError{Account: importSplit.TransferAccount}
		}
		catID, err := s.categoryResolver.ResolveCategoryByName(importSplit.Category)
		if err != nil {
			// A failed read is not a missing category.
			return nil, nil, fmt.Errorf("failed to find category %q of a split: %w", importSplit.Category, err)
		}
		if catID.IsNil() {
			return nil, nil, &MissingSplitCategoryError{Category: importSplit.Category}
		}

		split := transaction.NewSplit(txn.ID, catID, importSplit.Amount)
		if importSplit.Memo != "" {
			split.SetMemo(importSplit.Memo)
		}
		splits = append(splits, split)
	}
	// The category is on the lines, not on the parent.
	txn.ClearCategory()

	return txn, splits, nil
}

// calculateDateRange sets the date range on the import result.
func (s *ImportService) calculateDateRange(result *ImportResult) {
	if len(result.Rows) == 0 {
		return
	}

	first := true
	for _, row := range result.Rows {
		if first {
			result.DateFrom = row.Record.Date
			result.DateTo = row.Record.Date
			first = false
			continue
		}
		if row.Record.Date.Before(result.DateFrom) {
			result.DateFrom = row.Record.Date
		}
		if row.Record.Date.After(result.DateTo) {
			result.DateTo = row.Record.Date
		}
	}
}

// parseImportStatus converts a status code from an import file to a
// TransactionStatus. It accepts TMoney's own codes (C, R, U — what the QIF
// parser and the CSV exporter emit) and Quicken's raw marks, where `*` is
// cleared and `X` is reconciled (see qifStatusToImport).
func parseImportStatus(status string) transaction.Status {
	switch strings.ToUpper(strings.TrimSpace(status)) {
	case "C", "*":
		return transaction.StatusCleared
	case "R", "X":
		return transaction.StatusReconciled
	default:
		return transaction.StatusUncleared
	}
}
