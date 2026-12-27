package imexport

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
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
	// ImportActionOtherSide is a transfer that is on file: an import of the
	// other account's rows, or the user, wrote both of its legs. Execute gives
	// the leg in this account the fields that only this row has, and writes no
	// second transfer.
	ImportActionOtherSide ImportAction = "other-side"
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
	// TransferAccountID is the account on the other side of a row that is a
	// transfer. A split row has its accounts on its lines instead.
	TransferAccountID types.NullableID
	// UnknownTransferAccount is true when the record of a row that is not a
	// split names a transfer account that is not on file. Execute writes the
	// row as a plain row: its own account is right, and there is no other
	// account to write to.
	UnknownTransferAccount bool
	// Failed is true when Execute could not write the row (Errors names it).
	Failed bool
	// Refusal is why Execute will not write the row, as the preview found it, or
	// nil. Execute checks the row again: the file can change between the two.
	Refusal error
	// keepsPayee is true when the row is the leg of a transfer on file that
	// takes no payee from it, so Execute does not create its new payee.
	keepsPayee bool
	// categoryErr refuses the row in Execute: its category is the path of
	// more than one category (AmbiguousCategoryError). A split line with
	// such a category refuses its row the same way.
	categoryErr error
	// transferErr refuses the row in Execute: a transfer on file can be the
	// same one as the row's, or as one of its split lines
	// (SimilarTransferError).
	transferErr error
}

// creates reports whether the row is to go in as a new transaction. A refused
// row does not (see refused).
func (r *ImportRow) creates() bool {
	return r.Action == ImportActionNew || r.Action == ImportActionReview
}

// refused reports whether the row does not go in: the preview found that
// Execute will refuse it, or Execute did not write it.
func (r *ImportRow) refused() bool {
	return r.Refusal != nil || r.Failed
}

// newPayee gives the name of the payee that Execute creates with the row, or
// "" for none.
func (r *ImportRow) newPayee() string {
	if r.NewPayee {
		return r.Record.Payee
	}
	return ""
}

// UnknownCategory is a category name, or the name of a transfer account, that
// rows of an import give but that is not on file. Rows counts those rows; each
// goes in with no category, or as a plain row that is not a transfer.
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

// TotalAmount returns the total amount of the rows that are not skipped and
// not refused.
func (r *ImportResult) TotalAmount() types.Money {
	total := types.ZeroMoney
	for _, row := range r.Rows {
		if row.Action != ImportActionSkip && !row.refused() {
			total = total.Add(row.Record.Amount)
		}
	}
	return total
}

// Refusals gives, for each row that the preview found Execute will refuse, its
// row number and the reason, in the order of the rows. After Execute it is
// empty: Errors names the rows that failed.
func (r *ImportResult) Refusals() []string {
	var list []string
	for _, row := range r.Rows {
		if row.Refusal != nil {
			list = append(list, fmt.Sprintf("row %d: %v", row.Record.SourceLine, row.Refusal))
		}
	}
	return list
}

// NewCount returns the number of new rows that go in. A refused row counts only
// in Refusals, as in MatchCount and ReviewCount.
func (r *ImportResult) NewCount() int {
	count := 0
	for _, row := range r.Rows {
		if row.Action == ImportActionNew && !row.refused() {
			count++
		}
	}
	return count
}

// MatchCount returns the number of matched rows, with the rows whose transfer
// is on file (ImportActionOtherSide).
func (r *ImportResult) MatchCount() int {
	count := 0
	for _, row := range r.Rows {
		if (row.Action == ImportActionMatch || row.Action == ImportActionOtherSide) && !row.refused() {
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
// rows), or whose transfer is on file with a leg that takes a payee, whose
// payee is not on file. A refused row creates no payee. Each name
// comes once, as the first row that names it creates the payee and the next
// rows find it by its name.
func (r *ImportResult) NewPayees() []string {
	var names []string
	seen := make(map[string]bool)
	for _, row := range r.Rows {
		if !row.NewPayee || row.keepsPayee || row.refused() || seen[row.Record.Payee] {
			continue
		}
		if !row.creates() && row.Action != ImportActionOtherSide {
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
// and review rows), without the refused ones. A
// split row is not counted: a line whose category is not on file refuses it.
func (r *ImportResult) UnknownCategories() []UnknownCategory {
	return r.unknownNames(func(row *ImportRow) (string, bool) {
		return row.Record.Category, row.UnknownCategory
	})
}

// UnknownTransferAccounts gives each transfer account that is not on file,
// with the number of rows that name it, by the rules of UnknownCategories.
// Those rows go in as plain rows, not as transfers.
func (r *ImportResult) UnknownTransferAccounts() []UnknownCategory {
	return r.unknownNames(func(row *ImportRow) (string, bool) {
		return row.Record.TransferAccount, row.UnknownTransferAccount
	})
}

// unknownNames counts the created rows by the name that nameOf gives, for the
// rows where it reports true, in the order of the first row of each name.
func (r *ImportResult) unknownNames(nameOf func(*ImportRow) (string, bool)) []UnknownCategory {
	var list []UnknownCategory
	index := make(map[string]int)
	for ri := range r.Rows {
		row := &r.Rows[ri]
		name, unknown := nameOf(row)
		if !unknown || row.refused() || !row.creates() {
			continue
		}
		name = strings.TrimSpace(name)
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
		if row.Action == ImportActionReview && !row.refused() {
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
	ResolveCategoryByName(ctx context.Context, name string) (types.ID, error)
}

// AccountResolver looks up an account by its name. It only reads. A name that
// names no account gives the nil ID and no error; a failed read is an error, so
// that a transfer does not go in as a plain row because a read failed.
type AccountResolver interface {
	ResolveAccountByName(ctx context.Context, name string) (types.ID, error)
}

// PayeeFinder finds the payee that an imported name names: by its name, then
// by an alias pattern. It returns the payee ID and its default category ID (if
// any). It only reads, so a preview writes nothing: Execute creates a payee
// that it does not find (see TransactionCreator). A name that names no payee
// gives the nil ID and no error; a failed read is an error, so that the
// preview does not show a payee on file as a new payee.
type PayeeFinder interface {
	FindPayee(ctx context.Context, name string) (payeeID types.ID, defaultCategoryID types.NullableID, err error)
}

// TransactionStore provides access to existing transactions for matching.
type TransactionStore interface {
	ListByAccount(ctx context.Context, accountID types.ID) ([]*transaction.Transaction, error)
	// GetPayeeName returns the name of a payee, or "" for the nil ID. A failed
	// read is an error: an empty name could hide a duplicate from the matcher.
	GetPayeeName(ctx context.Context, payeeID types.ID) (string, error)
	GetBankReferenceID(txn *transaction.Transaction) string
	GetSplits(ctx context.Context, transactionID types.ID) ([]*transaction.Split, error)
}

// TransactionCreator creates or updates transactions during import execution.
// Only Execute calls the methods that write.
//
// Each of them has a Check method that gives the error that the write gives for
// the row as the file is now, or nil. The preview calls it, so it only reads.
// The write makes the same checks again, in its database transaction. A Check
// does not see what only the database refuses at the write (such as an amount
// that its column cannot hold). taken holds the rows on file that the rows
// before this one take as the other side of their transfers.
type TransactionCreator interface {
	// CreateTransaction writes txn with its splits (none for a plain row).
	// When newPayee is not "", it first gives txn the payee of that name,
	// which it finds or creates, in the database transaction of the row: a
	// row that is refused leaves no new payee.
	CreateTransaction(ctx context.Context, txn *transaction.Transaction, splits []*transaction.Split, newPayee string) error
	// CreateTransferRow writes txn as one leg of a transfer with
	// otherAccountID, with the other leg, in one database transaction (see
	// transfer.Service.CreateFromRow). newPayee is as in CreateTransaction.
	CreateTransferRow(ctx context.Context, txn *transaction.Transaction, otherAccountID types.ID, newPayee string) error
	// FillTransferRow gives the leg id of a transfer on file the fields of txn
	// that it does not have (see transaction.Service.FillImportLeg). It
	// returns true when it changed the leg. newPayee is as in
	// CreateTransaction.
	FillTransferRow(ctx context.Context, id types.ID, txn *transaction.Transaction, newPayee string) (changed bool, err error)
	// MarkMatched marks the row on file that an imported row matched, as it
	// is now in the database: an uncleared row becomes cleared, and a row
	// with no bank reference ID gets bankReferenceID. It writes nothing else,
	// and leaves a void or a reconciled row as it is. It returns true when it
	// changed the row (see transaction.Service.MarkImportMatch).
	MarkMatched(ctx context.Context, id types.ID, bankReferenceID string) (changed bool, err error)

	// CheckTransaction is the check of CreateTransaction.
	CheckTransaction(ctx context.Context, txn *transaction.Transaction, splits []*transaction.Split, newPayee string, taken map[types.ID]bool) error
	// CheckTransferRow is the check of CreateTransferRow. partner is the row on
	// file that becomes the other side, or the nil ID when there is none.
	CheckTransferRow(ctx context.Context, txn *transaction.Transaction, otherAccountID types.ID, newPayee string, taken map[types.ID]bool) (partner types.ID, err error)
	// CheckFillTransferRow is the check of FillTransferRow. leg is the row on
	// file as the preview read it. takesPayee is true when the leg gets newPayee.
	CheckFillTransferRow(ctx context.Context, leg, txn *transaction.Transaction, newPayee string) (takesPayee bool, err error)
	// CheckMarkMatched is the check of MarkMatched. matched is the row on file as
	// the preview read it.
	CheckMarkMatched(ctx context.Context, matched *transaction.Transaction, bankReferenceID string) error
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

// TransferSplitLineError refuses a split row with a transfer line to an
// account that is not on file. Without the line, the other lines would not add
// up to the row's amount.
type TransferSplitLineError struct {
	Account string
}

// Error implements the error interface.
func (e *TransferSplitLineError) Error() string {
	return fmt.Sprintf("a split line is a transfer to %q, which is not an account on file; create it, then import the row again", e.Account)
}

// SimilarTransferError refuses a row, or a split row with a transfer line,
// because a transfer on file with the same amount and the same two accounts is
// dated near it, and no other row of the file is that transfer. It can be the
// same transfer: one that `transfer link` made of two rows with different
// dates, or the other side of the split line, which an import of the other
// account wrote as a transfer of its own. A second one would count the money
// two times in both accounts.
type SimilarTransferError struct {
	Account string
	Amount  types.Money
	Date    types.Date
	Line    bool // a split line, not the whole row
}

// Error implements the error interface.
func (e *SimilarTransferError) Error() string {
	if e.Line {
		return fmt.Sprintf("a transfer of %s with %q on %s is on file, and can be a split line of this row; "+
			"if it is, delete that transfer, then import the row again", e.Amount, e.Account, e.Date)
	}
	return fmt.Sprintf("a transfer of %s with %q on %s is on file, and can be this one; "+
		"if it is not, enter this transfer by hand", e.Amount, e.Account, e.Date)
}

// ImportService orchestrates the import workflow: parse, match, categorize, and apply.
type ImportService struct {
	accountResolver    AccountResolver
	categoryResolver   CategoryResolver
	payeeFinder        PayeeFinder
	transactionStore   TransactionStore
	transactionCreator TransactionCreator
	matcher            *Matcher
}

// NewImportService creates a new ImportService.
func NewImportService(
	accountResolver AccountResolver,
	categoryResolver CategoryResolver,
	payeeFinder PayeeFinder,
	transactionStore TransactionStore,
	transactionCreator TransactionCreator,
) *ImportService {
	return &ImportService{
		accountResolver:    accountResolver,
		categoryResolver:   categoryResolver,
		payeeFinder:        payeeFinder,
		transactionStore:   transactionStore,
		transactionCreator: transactionCreator,
		matcher:            NewDefaultMatcher(),
	}
}

// readsOnce is a dependency of the import service, of the interface T, that can
// give a copy of itself for one preview: the copy reads the accounts, the
// payees and the rows on file one time, not again for each row of the file.
type readsOnce[T any] interface {
	ReadOnce() T
}

// readOnce gives the ReadOnce copy of dep, or dep when it has none.
func readOnce[T any](dep T) T {
	if r, ok := any(dep).(readsOnce[T]); ok {
		return r.ReadOnce()
	}
	return dep
}

// forPreview gives a copy of the service whose dependencies read once. Each
// preview gets a new one, so it sees the file as it is then. Execute does not
// use one: its checks run in the database transaction of each row, and must see
// the rows that it wrote before.
func (s *ImportService) forPreview() *ImportService {
	c := *s
	c.accountResolver = readOnce(s.accountResolver)
	c.payeeFinder = readOnce(s.payeeFinder)
	c.transactionStore = readOnce(s.transactionStore)
	c.transactionCreator = readOnce(s.transactionCreator)
	return &c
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
// is not on file is marked NewPayee, and Execute creates it. A row that Execute
// will refuse has its Refusal set.
//
// Callers that need to inspect or filter the parsed records before running
// the preview (e.g. picking one source account out of a multi-account CSV)
// should use Parse + PreviewRecords instead.
func (s *ImportService) Preview(ctx context.Context, r io.Reader, format Format, accountID types.ID, opts ImportOptions) (*ImportResult, error) {
	parseResult, err := s.Parse(r, format)
	if err != nil {
		return nil, fmt.Errorf("failed to parse import file: %w", err)
	}
	return s.PreviewRecords(ctx, parseResult, accountID, opts)
}

// PreviewRecords runs matching and auto-categorization against an already
// parsed (and optionally filtered) ParseResult. Like Preview, it writes
// nothing. A failed read of a payee or a category is an error.
func (s *ImportService) PreviewRecords(ctx context.Context, parseResult *ParseResult, accountID types.ID, opts ImportOptions) (*ImportResult, error) {
	if parseResult == nil {
		return nil, fmt.Errorf("parseResult is nil")
	}

	if len(parseResult.Records) == 0 && !parseResult.HasErrors() {
		return nil, fmt.Errorf("no transactions found in import file")
	}

	s = s.forPreview()
	result := &ImportResult{}

	// Collect parse errors
	for _, pe := range parseResult.Errors {
		result.Errors = append(result.Errors, pe.Error())
	}

	if len(parseResult.Records) == 0 {
		return result, nil
	}

	// The spaces around a payee name are no part of it. The preview, the
	// duplicate check and Execute all read the name from these records.
	records := slices.Clone(parseResult.Records)
	for i := range records {
		records[i].Payee = strings.TrimSpace(records[i].Payee)
	}

	transfers, err := s.resolveTransfers(ctx, records, accountID)
	if err != nil {
		return nil, err
	}

	// Get existing transactions for matching. The transfers need them also
	// with no duplicate detection (see matchTransferLegs).
	var existing []ExistingTransaction
	if opts.DuplicateHandling != DuplicateHandlingNone || transfers.any() {
		existing, err = s.buildExistingTransactions(ctx, accountID)
		if err != nil {
			return nil, fmt.Errorf("failed to load existing transactions: %w", err)
		}
	}
	matchResults, onFile, err := s.matchRecords(ctx, records, transfers, existing, opts.DuplicateHandling)
	if err != nil {
		return nil, err
	}

	// Build import rows with actions and auto-categorization
	result.Rows = make([]ImportRow, len(matchResults))
	for i, mr := range matchResults {
		row := ImportRow{
			Record:                 mr.ImportRecord,
			Match:                  mr,
			TransferAccountID:      transfers.other[i],
			UnknownTransferAccount: transfers.unknown[i],
		}

		// Determine action based on match confidence and duplicate handling
		switch {
		case onFile[i] && opts.DuplicateHandling == DuplicateHandlingNone:
			row.Action = ImportActionOtherSide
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
		if err := s.autoCategorize(ctx, &row); err != nil {
			return nil, err
		}

		result.Rows[i] = row
	}
	refuseSimilarTransfers(result.Rows, transfers, existing)
	s.findRefusals(ctx, result.Rows, accountID)

	// Calculate date range
	s.calculateDateRange(result)

	return result, nil
}

// findRefusals sets the Refusal of each row that Execute will not write. It
// builds each row as Execute does, and asks the check of the write that
// Execute makes (see TransactionCreator). It goes through the rows in the order
// of Execute, because a row that takes a row on file as its other side takes it
// from the rows after it.
func (s *ImportService) findRefusals(ctx context.Context, rows []ImportRow, accountID types.ID) {
	taken := make(map[types.ID]bool)
	for i := range rows {
		row := &rows[i]
		switch row.Action {
		case ImportActionNew, ImportActionReview:
			txn, splits, err := s.buildTransaction(ctx, row, accountID)
			switch {
			case err != nil:
				row.Refusal = err
			case row.TransferAccountID.Valid:
				var partner types.ID
				partner, row.Refusal = s.transactionCreator.CheckTransferRow(ctx, txn, row.TransferAccountID.ID, row.newPayee(), taken)
				if row.Refusal == nil && !partner.IsNil() {
					taken[partner] = true
				}
			default:
				row.Refusal = s.transactionCreator.CheckTransaction(ctx, txn, splits, row.newPayee(), taken)
			}
		case ImportActionOtherSide:
			txn, _, err := s.buildTransaction(ctx, row, accountID)
			if err != nil {
				row.Refusal = err
				continue
			}
			takesPayee, err := s.transactionCreator.CheckFillTransferRow(ctx, row.Match.MatchedTransaction, txn, row.newPayee())
			row.Refusal, row.keepsPayee = err, !takesPayee
		case ImportActionMatch:
			row.Refusal = s.transactionCreator.CheckMarkMatched(ctx, row.Match.MatchedTransaction, row.Record.BankReferenceID)
		}
	}
}

// Execute applies the import actions to the database: it creates the new and
// the review rows, and marks the matched rows (see TransactionCreator). Each
// row is written in a database transaction of its own, and a row that fails
// does not stop the next rows. Each row counts once in the result: Created,
// Updated, Unchanged, Skipped or Failed. When a row fails, Execute returns a
// *RowsFailedError, and Errors names the row; the rows that it wrote stay
// written.
//
// A cancel of ctx stops Execute before the next row. The error then wraps that
// of ctx, and the result counts only the rows before the stop.
func (s *ImportService) Execute(ctx context.Context, result *ImportResult, accountID types.ID) error {
	result.Created = 0
	result.Updated = 0
	result.Unchanged = 0
	result.Skipped = 0
	result.Failed = 0

	for i := range result.Rows {
		result.Rows[i].Failed = false
		result.Rows[i].Refusal = nil // each row is checked again
	}
	fail := func(row *ImportRow, format string, args ...any) {
		if ctx.Err() != nil {
			return // stopped, not refused
		}
		row.Failed = true
		result.Failed++
		result.Errors = append(result.Errors,
			fmt.Sprintf("row %d: ", row.Record.SourceLine)+fmt.Sprintf(format, args...))
	}

	for i := range result.Rows {
		if ctx.Err() != nil {
			break
		}
		row := &result.Rows[i]

		switch row.Action {
		case ImportActionSkip:
			result.Skipped++

		case ImportActionNew, ImportActionReview:
			txn, splits, err := s.buildTransaction(ctx, row, accountID)
			if err != nil {
				fail(row, "failed to build transaction: %v", err)
				continue
			}
			kind := "transaction"
			if row.TransferAccountID.Valid {
				kind = "transfer"
				err = s.transactionCreator.CreateTransferRow(ctx, txn, row.TransferAccountID.ID, row.newPayee())
			} else {
				if len(splits) > 0 {
					kind = "split transaction"
				}
				err = s.transactionCreator.CreateTransaction(ctx, txn, splits, row.newPayee())
			}
			if err != nil {
				fail(row, "failed to create %s: %v", kind, err)
				continue
			}
			result.Created++

		case ImportActionOtherSide:
			if row.Match.MatchedTransaction == nil {
				fail(row, "transfer on file but no matched transaction")
				continue
			}
			txn, _, err := s.buildTransaction(ctx, row, accountID)
			if err != nil {
				fail(row, "failed to build transaction: %v", err)
				continue
			}
			changed, err := s.transactionCreator.FillTransferRow(ctx, row.Match.MatchedTransaction.ID, txn, row.newPayee())
			if err != nil {
				fail(row, "failed to update the transfer on file: %v", err)
				continue
			}
			if changed {
				result.Updated++
			} else {
				result.Unchanged++
			}

		case ImportActionMatch:
			if row.Match.MatchedTransaction == nil {
				fail(row, "match action but no matched transaction")
				continue
			}
			changed, err := s.transactionCreator.MarkMatched(ctx, row.Match.MatchedTransaction.ID, row.Record.BankReferenceID)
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

	done := result.Created + result.Updated + result.Unchanged + result.Skipped + result.Failed
	if err := ctx.Err(); err != nil && done < len(result.Rows) {
		return fmt.Errorf("stopped after %d of %d rows: %w", done, len(result.Rows), err)
	}
	if result.Failed > 0 {
		return &RowsFailedError{Failed: result.Failed, Total: len(result.Rows) - result.Skipped}
	}
	return nil
}

// buildExistingTransactions loads existing transactions and wraps them for matching.
func (s *ImportService) buildExistingTransactions(ctx context.Context, accountID types.ID) ([]ExistingTransaction, error) {
	txns, err := s.transactionStore.ListByAccount(ctx, accountID)
	if err != nil {
		return nil, err
	}

	existing := make([]ExistingTransaction, len(txns))
	for i, txn := range txns {
		payeeName, err := s.transactionStore.GetPayeeName(ctx, txn.PayeeID.ID)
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
func (s *ImportService) autoCategorize(ctx context.Context, row *ImportRow) error {
	// Find the payee
	if row.Record.Payee != "" && s.payeeFinder != nil {
		payeeID, defaultCatID, err := s.payeeFinder.FindPayee(ctx, row.Record.Payee)
		if err != nil {
			return fmt.Errorf("row %d: failed to find payee %q: %w", row.Record.SourceLine, row.Record.Payee, err)
		}
		if payeeID.IsNil() {
			row.NewPayee = true
		} else {
			row.PayeeID = types.NullableID{ID: payeeID, Valid: true}

			// Use payee's default category if no category specified. A
			// transfer gets none: a category on a transfer is the user's
			// choice, and the reports count a categorized transfer.
			if row.Record.Category == "" && !row.Record.IsSplit() && !row.TransferAccountID.Valid && defaultCatID.Valid {
				row.CategoryID = defaultCatID
			}
		}
	}

	// Resolve explicit category from import record. Only a row that Execute
	// creates (a new or a review row) is written with its category, so a
	// skipped or matched row does not need it.
	if row.creates() && row.Record.Category != "" && !row.Record.IsSplit() && s.categoryResolver != nil {
		catID, err := s.categoryResolver.ResolveCategoryByName(ctx, row.Record.Category)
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
func (s *ImportService) buildTransaction(ctx context.Context, row *ImportRow, accountID types.ID) (*transaction.Transaction, []*transaction.Split, error) {
	if row.categoryErr != nil {
		return nil, nil, fmt.Errorf("failed to find category %q: %w", row.Record.Category, row.categoryErr)
	}
	if row.transferErr != nil {
		return nil, nil, row.transferErr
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
	// whose category or transfer account is not on file refuses the row.
	if s.categoryResolver == nil {
		return nil, nil, fmt.Errorf("no category resolver for the split lines")
	}
	splits := make([]*transaction.Split, 0, len(row.Record.Splits))
	for _, importSplit := range row.Record.Splits {
		var target types.NullableID
		if importSplit.TransferAccount != "" {
			var err error
			target, err = s.resolveTransferAccount(ctx, importSplit.TransferAccount)
			if err != nil {
				return nil, nil, err
			}
			if !target.Valid {
				return nil, nil, &TransferSplitLineError{Account: importSplit.TransferAccount}
			}
		}

		// A transfer line can have no category. Any other line needs one.
		catID := types.NilID
		if importSplit.Category != "" || !target.Valid {
			var err error
			catID, err = s.categoryResolver.ResolveCategoryByName(ctx, importSplit.Category)
			if err != nil {
				// A failed read is not a missing category.
				return nil, nil, fmt.Errorf("failed to find category %q of a split: %w", importSplit.Category, err)
			}
			if catID.IsNil() {
				return nil, nil, &MissingSplitCategoryError{Category: importSplit.Category}
			}
		}

		split := transaction.NewSplit(txn.ID, catID, importSplit.Amount)
		split.TransferAccountID = target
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
