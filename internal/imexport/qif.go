package imexport

import (
	"bufio"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/haskovec/tmoney/internal/types"
)

// QIF account type headers mapped from TMoney account types.
const (
	qifTypeBank  = "Bank"
	qifTypeCCard = "CCard"
	qifTypeInvst = "Invst"
	qifTypeCash  = "Cash"
	qifTypeOthL  = "Oth L"
	qifTypeOthA  = "Oth A"
)

// qifDateFormats lists the date formats to try when parsing QIF dates.
var qifDateFormats = []string{
	"01/02/2006", // MM/DD/YYYY (most common)
	"1/2/2006",   // M/D/YYYY
	"01/02/06",   // MM/DD/YY
	"1/2/06",     // M/D/YY
	"01-02-2006", // MM-DD-YYYY
	"1-2-2006",   // M-D-YYYY
	"01/02'2006", // MM/DD'YYYY (Quicken variant)
	"1/2'2006",   // M/D'YYYY
	"2006-01-02", // YYYY-MM-DD (ISO)
	"01/02'06",   // MM/DD'YY
	"1/2'06",     // M/D'YY
}

// QIF field code prefixes.
const (
	qifFieldTypeHeader = "!Type:"
	qifFieldDate       = "D"
	qifFieldAmount     = "T"
	qifFieldPayee      = "P"
	qifFieldCategory   = "L"
	qifFieldMemo       = "M"
	qifFieldCleared    = "C"
	qifFieldCheckNum   = "N"
	qifFieldSplitCat   = "S"
	qifFieldSplitAmt   = "$"
	qifFieldSplitMemo  = "E"
	qifRecordEnd       = "^"

	// The fields of an !Account record.
	qifAccountHeader    = "!Account"
	qifFieldAccountName = "N"
	qifFieldAccountType = "T"

	// The fields that only an investment record has.
	qifFieldSecurity = "Y"
	qifFieldPrice    = "I"
	qifFieldQuantity = "Q"
)

// parseQIFDate tries multiple date formats to parse a QIF date string.
func parseQIFDate(s string) (types.Date, error) {
	s = strings.TrimSpace(s)
	for _, format := range qifDateFormats {
		t, err := time.Parse(format, s)
		if err == nil {
			return types.Date(t), nil
		}
	}
	return types.ZeroDate, fmt.Errorf("unable to parse QIF date %q", s)
}

// formatQIFDate formats a date string from YYYY-MM-DD to MM/DD/YYYY for QIF output.
func formatQIFDate(isoDate string) string {
	t, err := time.Parse("2006-01-02", isoDate)
	if err != nil {
		return isoDate
	}
	return t.Format("01/02/2006")
}

// qifStatusToImport converts a QIF `C` field to an import status code, following
// Quicken: `*`, `c` or `C` is cleared; `X` or `R` is reconciled.
func qifStatusToImport(s string) string {
	switch strings.TrimSpace(s) {
	case "*", "c", "C":
		return "C" // Cleared
	case "X", "x", "R", "r":
		return "R" // Reconciled
	default:
		return "U" // Uncleared
	}
}

// exportStatusToQIF converts an export status code to a QIF `C` field value.
// See qifStatusToImport for the convention.
func exportStatusToQIF(s string) string {
	switch s {
	case "C":
		return "*"
	case "R":
		return "X"
	default:
		return ""
	}
}

// ParseQIF reads a QIF file from r and returns parsed import records.
// QIF records are delimited by ^ characters. Field codes are single-character
// prefixes on each line (D=date, T=amount, P=payee, etc.).
//
// A line that starts with "!" starts a new section (see qifParser.header). A
// file of one account has one !Type: section, or no header. A file of many
// accounts has an !Account section with the name of the account before the
// transactions of each one, and each record gets that name as its Account.
func ParseQIF(r io.Reader) (*ParseResult, error) {
	// The whole file, not a bufio.Scanner: a Scanner refuses a line longer
	// than 64 KiB, and a QIF line (a long memo) has no limit. The text is
	// UTF-8 or Windows-1252 (readImportText).
	text, err := readImportText(r)
	if err != nil {
		return nil, fmt.Errorf("reading QIF file: %w", err)
	}

	p := &qifParser{result: &ParseResult{}}
	lineNum := 0
	for raw := range strings.Lines(text) {
		lineNum++
		line := strings.TrimRight(strings.TrimSuffix(raw, "\n"), "\r")
		switch {
		case strings.TrimSpace(line) == "":
		case line[0] == '!':
			p.finishRecord() // a record without its ^
			p.header(line, lineNum)
		case strings.TrimSpace(line) == qifRecordEnd:
			p.finishRecord()
		default:
			p.field(line, lineNum)
		}
	}
	p.finishRecord() // a last record without its ^

	return p.result, nil
}

// qifSection is the kind of the section that the parser is in.
type qifSection int

const (
	// qifSectionTransactions holds the transactions of a bank, cash, credit
	// card, asset or liability account. It is the section of a file with no
	// header.
	qifSectionTransactions qifSection = iota
	// qifSectionInvestment holds the transactions of an investment account.
	// The import writes only cash rows, so it refuses a record that is an
	// investment action.
	qifSectionInvestment
	// qifSectionAccount holds the accounts of an !Account header. The last
	// one is the account of the transactions that follow.
	qifSectionAccount
	// qifSectionSkip holds a list that is not transactions (categories,
	// securities, prices) or a type that is not known.
	qifSectionSkip
)

// qifParser holds the state of ParseQIF.
type qifParser struct {
	result  *ParseResult
	section qifSection
	account string // the account of the last !Account record
	rec     *qifRecord
}

// qifRecord is the record that the parser reads, as text.
type qifRecord struct {
	line                          int // of its first field
	date, amount, payee, category string
	memo, cleared, number         string
	security                      bool // it has a Y, I or Q field
	splits                        []qifSplit
}

// qifSplit is one split line of a record, as text. line is the line of its
// first field.
type qifSplit struct {
	line                   int
	category, amount, memo string
}

// header starts the section that a "!" line names. An option (!Option:,
// !Clear:) does not change the section.
func (p *qifParser) header(line string, lineNum int) {
	name := strings.ToLower(strings.TrimSpace(line))
	if name == "!account" {
		p.section = qifSectionAccount
		return
	}
	qifType, ok := strings.CutPrefix(name, "!type:")
	if !ok {
		return
	}
	switch strings.TrimSpace(qifType) {
	case "bank", "cash", "ccard", "oth a", "oth l":
		p.section = qifSectionTransactions
	case "invst":
		p.section = qifSectionInvestment
	case "cat", "class", "memorized", "security", "prices", "budget", "tag", "template":
		p.section = qifSectionSkip
	default:
		p.section = qifSectionSkip
		p.fail(lineNum, fmt.Sprintf("unknown section %q; its records are not imported", strings.TrimSpace(line)))
	}
}

// field reads one field line of a record.
func (p *qifParser) field(line string, lineNum int) {
	code, value := line[:1], strings.TrimSpace(line[1:])

	switch p.section {
	case qifSectionSkip:
		return
	case qifSectionAccount:
		if code == qifFieldAccountName {
			p.account = value
		}
		return
	}

	if p.rec == nil {
		p.rec = &qifRecord{line: lineNum}
	}
	rec := p.rec
	// setSplit sets a field of the last split line. A line with no category can
	// come without its S, so a $ or an E before the first S, or one that the
	// last line already has, starts a line of its own: a value that is replaced
	// would hide an amount.
	setSplit := func(field func(*qifSplit) *string, value string) {
		if n := len(rec.splits); n == 0 || *field(&rec.splits[n-1]) != "" {
			rec.splits = append(rec.splits, qifSplit{line: lineNum})
		}
		*field(&rec.splits[len(rec.splits)-1]) = value
	}
	switch code {
	case qifFieldDate:
		rec.date = value
	case qifFieldAmount:
		// Strip commas from amounts (e.g., "1,500.00" -> "1500.00")
		rec.amount = strings.ReplaceAll(value, ",", "")
	case qifFieldPayee:
		rec.payee = value
	case qifFieldCategory:
		rec.category = value
	case qifFieldMemo:
		rec.memo = value
	case qifFieldCleared:
		rec.cleared = value
	case qifFieldCheckNum:
		rec.number = value
	case qifFieldSplitCat:
		rec.splits = append(rec.splits, qifSplit{line: lineNum, category: value})
	case qifFieldSplitAmt:
		setSplit(func(s *qifSplit) *string { return &s.amount }, strings.ReplaceAll(value, ",", ""))
	case qifFieldSplitMemo:
		setSplit(func(s *qifSplit) *string { return &s.memo }, value)
	case qifFieldSecurity, qifFieldPrice, qifFieldQuantity:
		rec.security = true
	}
}

// fail adds an error for the line.
func (p *qifParser) fail(line int, message string) {
	p.result.Errors = append(p.result.Errors, ParseError{Line: line, Message: message})
}

// finishRecord ends the record that the parser reads, if there is one: it
// gives a record, or an error and no record.
func (p *qifParser) finishRecord() {
	raw := p.rec
	p.rec = nil
	if raw == nil {
		return
	}
	if p.section == qifSectionInvestment && raw.isInvestmentAction() {
		p.fail(raw.line, "an investment transaction is not imported; enter it by hand")
		return
	}
	rec, err := raw.record()
	if err != nil {
		p.fail(raw.line, err.Error())
		return
	}
	rec.Account = p.account
	p.result.Records = append(p.result.Records, *rec)
}

// isInvestmentAction reports whether a record of an investment section is
// more than a cash row: it has a security, a price or a quantity, or its N
// field is an action (such as Buy, Div or ShrsIn) and not a check number.
func (r *qifRecord) isInvestmentAction() bool {
	if r.security {
		return true
	}
	return strings.ContainsFunc(r.number, func(c rune) bool { return c < '0' || c > '9' })
}

// record reads the text of r. A field that is wrong is an error of the whole
// record, also in a split line: a line with the amount 0 in place of a bad one
// hid the error, and the other lines did not add up to the record's amount.
func (r *qifRecord) record() (*ImportRecord, error) {
	if r.date == "" {
		return nil, fmt.Errorf("missing date")
	}
	date, err := parseQIFDate(r.date)
	if err != nil {
		return nil, fmt.Errorf("invalid date %q: %w", r.date, err)
	}
	if r.amount == "" {
		return nil, fmt.Errorf("missing amount")
	}
	amount, err := types.NewMoney(r.amount)
	if err != nil {
		return nil, fmt.Errorf("invalid amount %q: %w", r.amount, err)
	}

	rec := &ImportRecord{
		Date:        date,
		Payee:       r.payee,
		Amount:      amount,
		Memo:        r.memo,
		CheckNumber: r.number,
		Status:      qifStatusToImport(r.cleared),
		SourceLine:  r.line,
	}
	if len(r.splits) == 0 {
		// Detect transfers: category like [Account Name]
		rec.Category, rec.TransferAccount = qifCategoryOrTransfer(r.category)
		return rec, nil
	}

	// The parent of a split has no category: the lines have them.
	for _, line := range r.splits {
		if line.amount == "" {
			return nil, fmt.Errorf("the split line at line %d has no amount", line.line)
		}
		lineAmount, err := types.NewMoney(line.amount)
		if err != nil {
			return nil, fmt.Errorf("the split line at line %d has an invalid amount %q: %w", line.line, line.amount, err)
		}
		// A transfer line names its target account as [Account Name], as the
		// L field of a transfer does.
		split := ImportSplit{Amount: lineAmount, Memo: line.memo}
		split.Category, split.TransferAccount = qifCategoryOrTransfer(line.category)
		rec.Splits = append(rec.Splits, split)
	}
	return rec, nil
}

// WriteQIF writes the records of one account to w in QIF format: a type
// header, then each record with its field codes, ended by ^.
func WriteQIF(w io.Writer, records []ExportRecord, accountType string) error {
	return writeQIFLines(w, func(line func(code, value string)) {
		line(qifFieldTypeHeader, accountTypeToQIF(accountType))
		for _, rec := range records {
			writeQIFRecord(line, rec)
		}
	})
}

// WriteQIFAccounts writes the records of many accounts to w: an !Account
// header with the name and the type of the account before the records of each
// one, as Quicken writes and reads a file of many accounts. The records of one
// account must come together. accountTypes gives the TMoney type of each
// account by its name.
func WriteQIFAccounts(w io.Writer, records []ExportRecord, accountTypes map[string]string) error {
	return writeQIFLines(w, func(line func(code, value string)) {
		for i, rec := range records {
			if i == 0 || rec.Account != records[i-1].Account {
				qifType := accountTypeToQIF(accountTypes[rec.Account])
				line(qifAccountHeader, "")
				line(qifFieldAccountName, rec.Account)
				line(qifFieldAccountType, qifType)
				line(qifRecordEnd, "")
				line(qifFieldTypeHeader, qifType)
			}
			writeQIFRecord(line, rec)
		}
	})
}

// writeQIFLines runs write with a function that writes one line, and gives
// the first error of the lines.
//
// A field is one line, so a line break in a value (a memo can have one)
// becomes a space. Written as it is, the rest of the value was a line of its
// own, and a reader took it as a field: a memo with "\nT-999.00" in it changed
// the amount of its record.
func writeQIFLines(w io.Writer, write func(line func(code, value string))) error {
	bw := bufio.NewWriter(w)
	write(func(code, value string) {
		// A bufio.Writer keeps its first error, and Flush returns it.
		_, _ = fmt.Fprintf(bw, "%s%s\n", code, qifOneLine.Replace(value))
	})
	if err := bw.Flush(); err != nil {
		return fmt.Errorf("writing QIF: %w", err)
	}
	return nil
}

// qifOneLine replaces each line break with a space.
var qifOneLine = strings.NewReplacer("\r\n", " ", "\n", " ", "\r", " ")

// writeQIFRecord writes one record, with a line for each field that has a
// value.
func writeQIFRecord(line func(code, value string), rec ExportRecord) {
	optional := func(code, value string) {
		if value != "" {
			line(code, value)
		}
	}
	line(qifFieldDate, formatQIFDate(rec.Date))
	line(qifFieldAmount, rec.Amount)
	optional(qifFieldPayee, rec.Payee)
	optional(qifFieldCategory, qifCategoryField(rec.Category, rec.TransferAccount))
	optional(qifFieldMemo, rec.Memo)
	optional(qifFieldCleared, exportStatusToQIF(rec.Status))
	optional(qifFieldCheckNum, rec.CheckNumber)

	// A transfer line is written [Account Name], as the L field of a
	// transfer: the transfer marker wins over a category.
	for _, split := range rec.Splits {
		line(qifFieldSplitCat, qifCategoryField(split.Category, split.TransferAccount))
		line(qifFieldSplitAmt, split.Amount)
		optional(qifFieldSplitMemo, split.Memo)
	}
	line(qifRecordEnd, "")
}

// qifCategoryField gives the L or S field of a row or a split line: the
// transfer account as [Account Name] when there is one, else the category. A
// QIF field holds one of the two, so a categorized transfer loses its
// category.
func qifCategoryField(category, transferAccount string) string {
	if transferAccount != "" {
		return "[" + transferAccount + "]"
	}
	return category
}

// qifCategoryOrTransfer reads an L or S field: [Account Name] is a transfer
// to that account, and anything else is a category.
func qifCategoryOrTransfer(field string) (category, transferAccount string) {
	if strings.HasPrefix(field, "[") && strings.HasSuffix(field, "]") {
		return "", field[1 : len(field)-1]
	}
	return field, ""
}

// accountTypeToQIF maps TMoney account types to QIF type headers.
func accountTypeToQIF(accountType string) string {
	switch strings.ToLower(accountType) {
	case "credit_card":
		return qifTypeCCard
	case "investment":
		return qifTypeInvst
	case "cash":
		return qifTypeCash
	case "loan":
		return qifTypeOthL
	case "asset":
		return qifTypeOthA
	default:
		// checking, savings, and anything else default to Bank
		return qifTypeBank
	}
}
