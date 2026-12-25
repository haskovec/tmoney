package imexport

import (
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

// ParseOFX reads an OFX/QFX file from r and returns parsed import records.
// OFX files use SGML-like markup. This parser handles both OFX 1.x (SGML)
// and OFX 2.x (XML) formats by finding the tags in the whole file. It reads
// the whole file, with no limit on the length of a line: an SGML file often
// has no line breaks. The text is UTF-8 or Windows-1252 (readImportText).
func ParseOFX(r io.Reader) (*ParseResult, error) {
	content, err := readImportText(r)
	if err != nil {
		return nil, fmt.Errorf("reading OFX file: %w", err)
	}
	result := &ParseResult{}

	// Extract all STMTTRN blocks (statement transactions)
	transactions := extractOFXBlocks(content, "STMTTRN")
	if len(transactions) == 0 {
		return result, nil
	}

	for i, txnBlock := range transactions {
		record, parseErr := parseOFXTransaction(txnBlock, i+1)
		if parseErr != nil {
			result.Errors = append(result.Errors, *parseErr)
			continue
		}
		result.Records = append(result.Records, *record)
	}

	return result, nil
}

// parseOFXTransaction parses a single STMTTRN block into an ImportRecord.
func parseOFXTransaction(block string, index int) (*ImportRecord, *ParseError) {
	dtPosted := extractOFXValue(block, "DTPOSTED")
	trnAmt := extractOFXValue(block, "TRNAMT")
	name := unescapeOFX(extractOFXValue(block, "NAME"))
	memo := unescapeOFX(extractOFXValue(block, "MEMO"))
	// The FITID is a key, not text: it stays as the file writes it, so it
	// still matches the one that an earlier import put on file.
	fitID := extractOFXValue(block, "FITID")
	checkNum := unescapeOFX(extractOFXValue(block, "CHECKNUM"))

	// Date is required
	if dtPosted == "" {
		return nil, &ParseError{
			Line:    index,
			Message: "missing DTPOSTED in transaction",
		}
	}

	date, err := parseOFXDate(dtPosted)
	if err != nil {
		return nil, &ParseError{
			Line:    index,
			Message: fmt.Sprintf("invalid date %q: %v", dtPosted, err),
		}
	}

	// Amount is required
	if trnAmt == "" {
		return nil, &ParseError{
			Line:    index,
			Message: "missing TRNAMT in transaction",
		}
	}

	amount, err := types.NewMoney(trnAmt)
	if err != nil {
		return nil, &ParseError{
			Line:    index,
			Message: fmt.Sprintf("invalid amount %q: %v", trnAmt, err),
		}
	}

	// Use NAME for payee; fall back to MEMO if NAME is empty. A MEMO that is
	// too long for a payee name stays the memo: as the payee, it would refuse
	// the row.
	payeeName := name
	payeeMemo := memo
	if payeeName == "" && utf8.RuneCountInString(memo) <= payee.MaxNameLength {
		payeeName = memo
		payeeMemo = ""
	}

	return &ImportRecord{
		Date:            date,
		Payee:           payeeName,
		Amount:          amount,
		Memo:            payeeMemo,
		CheckNumber:     checkNum,
		Status:          "U", // OFX imports are uncleared
		BankReferenceID: fitID,
		SourceLine:      index,
	}, nil
}

// extractOFXBlocks extracts all content blocks between <tag> and </tag>.
// For SGML-style OFX where closing tags may be absent, it extracts content
// between consecutive opening <tag> markers or until the parent closing tag.
func extractOFXBlocks(content, tag string) []string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	upper := asciiUpper(content)
	openTagUpper := asciiUpper(openTag)
	closeTagUpper := asciiUpper(closeTag)

	var blocks []string
	searchFrom := 0

	for {
		// Find opening tag (case-insensitive)
		startIdx := indexCaseInsensitive(upper, openTagUpper, searchFrom)
		if startIdx == -1 {
			break
		}

		blockStart := startIdx + len(openTag)

		// Look for closing tag first
		closeIdx := indexCaseInsensitive(upper, closeTagUpper, blockStart)

		// Also look for next opening tag (SGML style may not have closing tags)
		nextOpenIdx := indexCaseInsensitive(upper, openTagUpper, blockStart)

		var blockEnd int
		if closeIdx != -1 && (nextOpenIdx == -1 || closeIdx < nextOpenIdx) {
			blockEnd = closeIdx
			searchFrom = closeIdx + len(closeTag)
		} else if nextOpenIdx != -1 {
			blockEnd = nextOpenIdx
			searchFrom = nextOpenIdx
		} else {
			// Take everything to end
			blockEnd = len(content)
			searchFrom = blockEnd
		}

		blocks = append(blocks, content[blockStart:blockEnd])
	}

	return blocks
}

// extractOFXValue extracts the value of a simple OFX tag from a block.
// Handles both SGML-style (<TAG>value) and XML-style (<TAG>value</TAG>).
func extractOFXValue(block, tag string) string {
	openTag := "<" + tag + ">"
	closeTag := "</" + tag + ">"
	upper := asciiUpper(block)
	openTagUpper := asciiUpper(openTag)
	closeTagUpper := asciiUpper(closeTag)

	startIdx := indexCaseInsensitive(upper, openTagUpper, 0)
	if startIdx == -1 {
		return ""
	}

	valueStart := startIdx + len(openTag)

	// Check for XML-style closing tag
	closeIdx := indexCaseInsensitive(upper, closeTagUpper, valueStart)

	// Also check for next opening tag (end of SGML value)
	nextTagIdx := strings.Index(upper[valueStart:], "<")
	if nextTagIdx != -1 {
		nextTagIdx += valueStart
	}

	var valueEnd int
	if closeIdx != -1 && (nextTagIdx == -1 || closeIdx <= nextTagIdx) {
		valueEnd = closeIdx
	} else if nextTagIdx != -1 {
		valueEnd = nextTagIdx
	} else {
		// Value goes to end of block
		valueEnd = len(block)
	}

	value := strings.TrimSpace(block[valueStart:valueEnd])

	// Strip any newlines within the value
	value = strings.ReplaceAll(value, "\n", "")
	value = strings.ReplaceAll(value, "\r", "")

	return value
}

// ofxEntity finds the entities that unescapeOFX reads: the five of XML, the
// &nbsp; that OFX adds, and a character number.
var ofxEntity = regexp.MustCompile(`&(?:amp|lt|gt|quot|apos|nbsp|#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6});`)

// unescapeOFX replaces the entities in the text of an OFX value, so that
// "AT&amp;T" becomes "AT&T". It reads each entity once ("&amp;lt;" becomes
// "&lt;"), and leaves any other "&" as it is: many banks write a plain "&" in
// an SGML file. html.UnescapeString is not used, because it also reads names
// with no ";", and would change the plain "&" of "A&copy". A control character
// or a space other than " " becomes a space.
func unescapeOFX(s string) string {
	if !strings.Contains(s, "&") {
		return s
	}
	s = ofxEntity.ReplaceAllStringFunc(s, func(entity string) string {
		switch name := entity[1 : len(entity)-1]; name {
		case "amp":
			return "&"
		case "lt":
			return "<"
		case "gt":
			return ">"
		case "quot":
			return `"`
		case "apos":
			return "'"
		case "nbsp":
			return " "
		default:
			digits, base := name[1:], 10
			if digits[0] == 'x' || digits[0] == 'X' {
				digits, base = digits[1:], 16
			}
			n, err := strconv.ParseInt(digits, base, 32)
			if err != nil || !utf8.ValidRune(rune(n)) {
				return entity // not a character
			}
			if n < 0x20 || (n >= 0x7f && n <= 0xa0) {
				return " "
			}
			return string(rune(n))
		}
	})
	return strings.TrimSpace(s)
}

// asciiUpper returns s with each ASCII letter a-z in upper case and each other
// byte as it is. The result has the length of s, and each byte stays at its
// offset, so an offset found in the result is the same offset in s. OFX tag
// names are ASCII. Do not use strings.ToUpper here: it also changes letters
// outside ASCII and replaces each byte that is not UTF-8 with U+FFFD, which
// changes the byte length ("ı" becomes "I", "ɐ" becomes "Ɐ", and a
// Windows-1252 "É" byte becomes 3 bytes), and it makes a tag of a name such
// as "FıTID" match FITID.
func asciiUpper(s string) string {
	b := []byte(s)
	for i, c := range b {
		if 'a' <= c && c <= 'z' {
			b[i] = c - ('a' - 'A')
		}
	}
	return string(b)
}

// indexCaseInsensitive finds the first occurrence of substr in s starting at fromIndex.
// Both s and substr must already be in upper case by asciiUpper, so that an
// offset in s is the same offset in the text that s came from.
func indexCaseInsensitive(s, substr string, fromIndex int) int {
	if fromIndex >= len(s) {
		return -1
	}
	idx := strings.Index(s[fromIndex:], substr)
	if idx == -1 {
		return -1
	}
	return fromIndex + idx
}

// parseOFXDate parses OFX date formats.
// OFX dates can be:
//   - YYYYMMDD
//   - YYYYMMDDHHMMSS
//   - YYYYMMDDHHMMSS.XXX (with milliseconds)
//   - YYYYMMDDHHMMSS.XXX[TZ:TZNAME] (with timezone)
//   - YYYYMMDD[TZ:TZNAME]
func parseOFXDate(s string) (types.Date, error) {
	s = strings.TrimSpace(s)

	// Strip timezone info in brackets: [GMT-5:EST]
	if bracketIdx := strings.Index(s, "["); bracketIdx != -1 {
		s = s[:bracketIdx]
	}

	// Strip fractional seconds
	if dotIdx := strings.Index(s, "."); dotIdx != -1 {
		s = s[:dotIdx]
	}

	s = strings.TrimSpace(s)

	// Try YYYYMMDDHHMMSS — truncate to date only
	if len(s) >= 14 {
		_, err := time.Parse("20060102150405", s[:14])
		if err == nil {
			// Parse date-only portion to get a clean date without time
			t, _ := time.Parse("20060102", s[:8])
			return types.Date(t), nil
		}
	}

	// Try YYYYMMDD
	if len(s) >= 8 {
		t, err := time.Parse("20060102", s[:8])
		if err == nil {
			return types.Date(t), nil
		}
	}

	return types.ZeroDate, fmt.Errorf("unable to parse OFX date %q", s)
}
