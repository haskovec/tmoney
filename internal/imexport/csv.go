package imexport

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/haskovec/tmoney/internal/types"
)

// CSV column headers as defined in the spec.
const (
	csvColDate            = "Date"
	csvColAccount         = "Account"
	csvColPayee           = "Payee"
	csvColCategory        = "Category"
	csvColAmount          = "Amount"
	csvColMemo            = "Memo"
	csvColCheckNumber     = "Check Number"
	csvColStatus          = "Status"
	csvColTransferAccount = "Transfer Account"
	csvColSplit           = "Split"
)

// csvSplitLine is the value of the Split column on a row that is a line of a
// split transaction. The parent row, and a row that is not part of a split,
// have no value there.
const csvSplitLine = "S"

// csvHeaders is the standard column order for export.
var csvHeaders = []string{
	csvColDate,
	csvColAccount,
	csvColPayee,
	csvColCategory,
	csvColAmount,
	csvColMemo,
	csvColCheckNumber,
	csvColStatus,
	csvColTransferAccount,
	csvColSplit,
}

// columnMap maps header names to their column index.
type columnMap map[string]int

// buildColumnMap creates a case-insensitive mapping from header names to column indices.
func buildColumnMap(headers []string) columnMap {
	m := make(columnMap, len(headers))
	for i, h := range headers {
		m[strings.ToLower(strings.TrimSpace(h))] = i
	}
	return m
}

// get returns the value at the named column, or empty string if not present.
func (cm columnMap) get(row []string, name string) string {
	idx, ok := cm[strings.ToLower(name)]
	if !ok || idx >= len(row) {
		return ""
	}
	return strings.TrimSpace(row[idx])
}

// ParseCSV reads a CSV file from r and returns parsed import records.
// The CSV must have a header row. Columns are matched by name (case-insensitive).
// Unknown columns are ignored. Missing optional columns are allowed.
//
// A file with a Split column (each export since HIGH-31 has one) marks each
// line of a split transaction, and the lines fold into the row before them
// (see markedFolder). A file without it gets the shape rules of shapeFolder.
func ParseCSV(r io.Reader) (*ParseResult, error) {
	// The text is UTF-8 or Windows-1252 (readImportText).
	text, err := readImportText(r)
	if err != nil {
		return nil, fmt.Errorf("reading CSV file: %w", err)
	}
	reader := csv.NewReader(strings.NewReader(text))
	reader.FieldsPerRecord = -1 // Allow variable field count
	reader.LazyQuotes = true    // Be lenient with quoting

	result := &ParseResult{}

	// Read header row
	headers, err := reader.Read()
	if err != nil {
		if errors.Is(err, io.EOF) {
			return nil, fmt.Errorf("empty CSV file: no header row")
		}
		return nil, fmt.Errorf("reading CSV header: %w", err)
	}

	cm := buildColumnMap(headers)

	// Verify at minimum Date and Amount columns exist
	if _, ok := cm[strings.ToLower(csvColDate)]; !ok {
		return nil, fmt.Errorf("CSV missing required column: %s", csvColDate)
	}
	if _, ok := cm[strings.ToLower(csvColAmount)]; !ok {
		return nil, fmt.Errorf("CSV missing required column: %s", csvColAmount)
	}

	var folder csvFolder = &shapeFolder{result: result}
	if _, ok := cm[strings.ToLower(csvColSplit)]; ok {
		folder = &markedFolder{cm: cm, result: result}
	}

	lineNum := 1 // Header is line 1
	for {
		lineNum++
		row, err := reader.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			folder.row(nil, nil, &ParseError{
				Line:    lineNum,
				Message: fmt.Sprintf("reading row: %v", err),
			})
			continue
		}

		record, parseErr := parseCSVRow(cm, row, lineNum)
		folder.row(row, record, parseErr)
	}
	folder.end()

	return result, nil
}

// csvFolder takes the data rows of a CSV file in order and gives the records
// to the parse result, with the lines of each split transaction folded into
// their parent row.
type csvFolder interface {
	// row takes one data row: raw is its fields (nil when the row could not
	// be read), and record is the row parsed, or nil with the error of the
	// row in parseErr.
	row(raw []string, record *ImportRecord, parseErr *ParseError)
	// end takes the end of the file.
	end()
}

// shapeFolder folds a file that has no Split column: the rows that have the
// SHAPE the exporter wrote for a split before HIGH-31 (a parent row with a
// blank category, then one row per split line repeating the parent's date,
// account and payee) fold, when their amounts sum to the parent's amount.
type shapeFolder struct {
	result  *ParseResult
	pending *splitCandidate
}

func (f *shapeFolder) row(_ []string, record *ImportRecord, parseErr *ParseError) {
	if parseErr != nil {
		f.result.Errors = append(f.result.Errors, *parseErr)
		return
	}

	if f.pending != nil && isSplitContinuation(f.pending.parent, *record) {
		f.pending.lines = append(f.pending.lines, *record)
		return
	}

	f.end()

	// A row with no category is the only thing that can open a split run.
	if record.Category == "" {
		f.pending = &splitCandidate{parent: *record}
		return
	}
	f.result.Records = append(f.result.Records, *record)
}

func (f *shapeFolder) end() {
	if f.pending != nil {
		f.result.Records = f.pending.flush(f.result.Records)
		f.pending = nil
	}
}

// splitCandidate is a run of rows that has the shape of a split transaction:
// a parent row with a blank category, then rows with the parent's date,
// account and payee that each have a category.
type splitCandidate struct {
	parent ImportRecord
	lines  []ImportRecord
}

// flush appends the run to records: the parent with the lines that fold into
// it (see foldLength) as its splits, then the other lines as independent
// records. When no lines fold, each row is an independent record. Same date,
// account and payee alone are not evidence of a split, and a single line
// equal to the parent is indistinguishable from a second purchase of the same
// amount, so both are kept separate.
func (c *splitCandidate) flush(records []ImportRecord) []ImportRecord {
	k := c.foldLength()
	if k == 0 {
		records = append(records, c.parent)
		return append(records, c.lines...)
	}

	parent := c.parent
	parent.Splits = make([]ImportSplit, 0, k)
	for _, line := range c.lines[:k] {
		parent.Splits = append(parent.Splits, splitOf(line))
	}
	records = append(records, parent)
	return append(records, c.lines[k:]...)
}

// foldLength gives the number of lines that fold into the parent: the longest
// run of two or more lines, from the first line, whose amounts sum to the
// parent's amount, or 0 when no such run is there. The lines after it are
// rows of their own. Before HIGH-31 the run had to be all of the lines, so a
// split followed by a row of the same date, account and payee (a second
// purchase in the same shop) did not fold, and its lines came in as rows of
// their own beside the parent, which counted their amounts twice.
func (c *splitCandidate) foldLength() int {
	k := 0
	sum := types.ZeroMoney
	for i, line := range c.lines {
		sum = sum.Add(line.Amount)
		if i >= 1 && sum.Equal(c.parent.Amount) {
			k = i + 1
		}
	}
	return k
}

// splitOf gives the split line that the row of a split line names.
func splitOf(line ImportRecord) ImportSplit {
	return ImportSplit{
		Category:        line.Category,
		Amount:          line.Amount,
		Memo:            line.Memo,
		TransferAccount: line.TransferAccount,
	}
}

// markedFolder folds a file with a Split column. A row marked S there is a
// line of the split transaction whose parent is the last row before it that
// is not marked. The parent must have no category and no transfer account,
// each line must repeat the parent's date, account and payee and have a
// category or a transfer account (a transfer line can have no category), and
// the lines must sum to the parent's amount. A split that fails a check, or
// that has a row with an error, gives an error and no record: a parent
// without some of its lines, or lines without their parent, would count an
// amount twice or not at all.
type markedFolder struct {
	cm     columnMap
	result *ParseResult
	run    *markedRun
}

// markedRun is the last row that is not a split line, and the split lines
// after it.
type markedRun struct {
	// parent is the row, or nil when the row has an error or the lines come
	// first in the file. parentLine is the line of the row, 0 for no row.
	parent     *ImportRecord
	parentLine int
	// lines are the split lines that parsed. firstLine and lastLine are the
	// lines of the first and the last split line, also of one with an
	// error; firstLine is 0 when the row has no split lines.
	lines     []ImportRecord
	firstLine int
	lastLine  int
	// fault tells why the run gives no record; "" when it gives one.
	fault string
}

func (f *markedFolder) row(raw []string, record *ImportRecord, parseErr *ParseError) {
	isLine, markErr := false, error(nil)
	if raw != nil {
		isLine, markErr = splitMark(f.cm.get(raw, csvColSplit))
	}
	line := 0
	switch {
	case record != nil:
		line = record.SourceLine
	case parseErr != nil:
		line = parseErr.Line
	}

	if !isLine {
		// A row that is not a split line ends the run before it. A row that
		// could not be read, or whose mark is not known, may be a line or
		// a parent, so the lines after it have no parent that imports.
		f.end()
		if parseErr != nil {
			f.result.Errors = append(f.result.Errors, *parseErr)
		}
		if markErr != nil {
			f.result.Errors = append(f.result.Errors, ParseError{Line: line, Message: markErr.Error()})
		}
		if parseErr != nil || markErr != nil {
			f.run = &markedRun{parentLine: line}
			return
		}
		f.run = &markedRun{parent: record, parentLine: line}
		return
	}

	if f.run == nil {
		f.run = &markedRun{}
	}
	run := f.run
	if run.firstLine == 0 {
		run.firstLine = line
	}
	run.lastLine = line
	if parseErr != nil {
		f.result.Errors = append(f.result.Errors, *parseErr)
		run.setFault(fmt.Sprintf("its line %d has an error", line))
		return
	}
	if run.parent != nil {
		p := run.parent
		if !p.Date.Equal(record.Date) || p.Account != record.Account || p.Payee != record.Payee {
			run.setFault(fmt.Sprintf("its line %d has a date, an account or a payee that is not the parent's", line))
		}
	}
	if record.Category == "" && record.TransferAccount == "" {
		run.setFault(fmt.Sprintf("its line %d has no category and no transfer account", line))
	}
	run.lines = append(run.lines, *record)
}

func (f *markedFolder) end() {
	run := f.run
	f.run = nil
	if run == nil {
		return
	}
	if run.parent == nil {
		if run.firstLine == 0 {
			return // a row with an error and no lines: its error is given
		}
		f.result.Errors = append(f.result.Errors, ParseError{
			Line:    run.firstLine,
			Message: fmt.Sprintf("split lines %d-%d have no parent row that imports; they are not imported", run.firstLine, run.lastLine),
		})
		return
	}
	if run.firstLine == 0 {
		f.result.Records = append(f.result.Records, *run.parent)
		return
	}

	parent := *run.parent
	if parent.Category != "" {
		run.setFault("its parent row has a category")
	}
	if parent.TransferAccount != "" {
		run.setFault("its parent row has a transfer account")
	}
	sum := types.ZeroMoney
	for _, line := range run.lines {
		sum = sum.Add(line.Amount)
	}
	if run.fault == "" && !sum.Equal(parent.Amount) {
		run.setFault(fmt.Sprintf("its lines sum to %s, not to the amount %s of the parent row", sum, parent.Amount))
	}
	if run.fault != "" {
		f.result.Errors = append(f.result.Errors, ParseError{
			Line:    run.parentLine,
			Message: fmt.Sprintf("split transaction on lines %d-%d is not imported: %s", run.parentLine, run.lastLine, run.fault),
		})
		return
	}

	parent.Splits = make([]ImportSplit, 0, len(run.lines))
	for _, line := range run.lines {
		parent.Splits = append(parent.Splits, splitOf(line))
	}
	f.result.Records = append(f.result.Records, parent)
}

// setFault keeps the first fault of the run.
func (r *markedRun) setFault(fault string) {
	if r.fault == "" {
		r.fault = fault
	}
}

// splitMark reads the Split column of a row: S (in any case) is a split
// line, and no value is a row that is not a line.
func splitMark(value string) (bool, error) {
	switch {
	case value == "":
		return false, nil
	case strings.EqualFold(value, csvSplitLine):
		return true, nil
	default:
		return false, fmt.Errorf("unknown %s value %q (want %q or no value)", csvColSplit, value, csvSplitLine)
	}
}

// parseCSVRow parses a single CSV data row into an ImportRecord.
func parseCSVRow(cm columnMap, row []string, lineNum int) (*ImportRecord, *ParseError) {
	dateStr := cm.get(row, csvColDate)
	amountStr := cm.get(row, csvColAmount)

	// Date is required
	if dateStr == "" {
		return nil, &ParseError{Line: lineNum, Message: "missing date"}
	}

	date, err := types.ParseDate(dateStr)
	if err != nil {
		return nil, &ParseError{Line: lineNum, Message: fmt.Sprintf("invalid date %q: %v", dateStr, err)}
	}

	// Amount is required
	if amountStr == "" {
		return nil, &ParseError{Line: lineNum, Message: "missing amount"}
	}

	amount, err := types.NewMoney(amountStr)
	if err != nil {
		return nil, &ParseError{Line: lineNum, Message: fmt.Sprintf("invalid amount %q: %v", amountStr, err)}
	}

	return &ImportRecord{
		Date:            date,
		Account:         cm.get(row, csvColAccount),
		Payee:           cm.get(row, csvColPayee),
		Category:        cm.get(row, csvColCategory),
		Amount:          amount,
		Memo:            cm.get(row, csvColMemo),
		CheckNumber:     cm.get(row, csvColCheckNumber),
		Status:          cm.get(row, csvColStatus),
		TransferAccount: cm.get(row, csvColTransferAccount),
		SourceLine:      lineNum,
	}, nil
}

// isSplitContinuation returns true if record has the shape of a split line
// under parent: the same date, account and payee, and a category of its own.
// The count and sum checks run over the whole run in splitCandidate.flush.
func isSplitContinuation(parent ImportRecord, record ImportRecord) bool {
	if record.Category == "" {
		return false
	}
	if !parent.Date.Equal(record.Date) {
		return false
	}
	if parent.Account != record.Account {
		return false
	}
	if parent.Payee != record.Payee {
		return false
	}
	return true
}

// WriteCSV writes export records to w in CSV format with a header row.
// Split transactions are written as multiple rows: the parent row with
// empty category, followed by one row per split with the split's category,
// amount, memo and transfer account, and S in the Split column. Parent fields
// (date, payee, account) are repeated.
//
// The csv.Writer keeps up to 4 KiB in a buffer, and a write to w that fails
// shows only when the buffer goes to w. So WriteCSV flushes before it
// returns, and returns the error of that flush: an output that fits in the
// buffer reaches w only at the flush.
func WriteCSV(w io.Writer, records []ExportRecord) error {
	writer := csv.NewWriter(w)

	// Write header
	if err := writer.Write(csvHeaders); err != nil {
		return fmt.Errorf("writing CSV header: %w", err)
	}

	for _, rec := range records {
		if len(rec.Splits) > 0 {
			// Write parent row with empty category
			if err := writer.Write(exportRecordToRow(rec, "", rec.Amount, rec.Memo, rec.TransferAccount, "")); err != nil {
				return fmt.Errorf("writing CSV row: %w", err)
			}
			// Write split rows
			for _, split := range rec.Splits {
				if err := writer.Write(exportRecordToRow(rec, split.Category, split.Amount, split.Memo, split.TransferAccount, csvSplitLine)); err != nil {
					return fmt.Errorf("writing CSV split row: %w", err)
				}
			}
		} else {
			if err := writer.Write(exportRecordToRow(rec, rec.Category, rec.Amount, rec.Memo, rec.TransferAccount, "")); err != nil {
				return fmt.Errorf("writing CSV row: %w", err)
			}
		}
	}

	writer.Flush()
	if err := writer.Error(); err != nil {
		return fmt.Errorf("flushing CSV: %w", err)
	}
	return nil
}

// exportRecordToRow converts an ExportRecord to a CSV row with the given
// category, amount, memo, transfer account and Split mark (to support split
// rows).
func exportRecordToRow(rec ExportRecord, category, amount, memo, transferAccount, split string) []string {
	return []string{
		rec.Date,
		rec.Account,
		rec.Payee,
		category,
		amount,
		memo,
		rec.CheckNumber,
		rec.Status,
		transferAccount,
		split,
	}
}
