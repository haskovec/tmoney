package imexport

import (
	"encoding/csv"
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
)

// asciiTextPieces, notInWindows1252Pieces and windows1252Pieces are the pieces
// of the random texts of the parse property tests. No piece is a "<" (it
// starts the next OFX tag), a "&" (an XML entity) or white space.
var asciiTextPieces = []string{"a", "Z", "m", "q", "7", "0", "#", "-", ".", "'", ">", "/", "("}

// notInWindows1252Pieces are letters that Windows-1252 does not have: letters
// whose strings.ToUpper form has fewer bytes ("ı", "ſ", "ⱥ") or more bytes
// ("ɐ", "ɫ", "ȿ"), and letters that keep their length.
var notInWindows1252Pieces = []string{"ı", "ſ", "ⱥ", "ɐ", "ɫ", "ȿ", "İ", "ﬁ", "\u212a"}

// windows1252Pieces are the letters of Windows-1252 that are not ASCII: each
// letter of the bytes 0x80 to 0x9F (the five that Windows does not define
// too), and some ISO-8859-1 letters. Not U+00A0, which strings.TrimSpace
// takes as a space.
var windows1252Pieces = append(
	[]string{"¡", "£", "©", "°", "½", "É", "é", "ß", "ñ", "Ø", "ÿ"},
	func() []string {
		var s []string
		for _, r := range windows1252TestTable {
			s = append(s, string(r))
		}
		return s
	}()...,
)

// randomParseText gives a text of 1 to maxWords words of 1 to 6 pieces each,
// with one space between two words and no space at the start or the end.
// Half of the pieces are ASCII. With windows1252Only, each other piece is a
// letter of Windows-1252; else it can also be a letter that Windows-1252 does
// not have.
func randomParseText(rng *rand.Rand, maxWords int, windows1252Only bool) string {
	var b strings.Builder
	for w := range 1 + rng.IntN(maxWords) {
		if w > 0 {
			b.WriteByte(' ')
		}
		for range 1 + rng.IntN(6) {
			pieces := asciiTextPieces
			switch {
			case rng.IntN(2) == 0:
			case windows1252Only || rng.IntN(2) == 0:
				pieces = windows1252Pieces
			default:
				pieces = notInWindows1252Pieces
			}
			b.WriteString(pieces[rng.IntN(len(pieces))])
		}
	}
	return b.String()
}

// windows1252Marker starts a text of each file that is also written in
// Windows-1252. The byte of "€" (0x80) after a space is not UTF-8, so the
// Windows-1252 form of the file is never valid UTF-8, and a parse that does
// not know its character set must take it as Windows-1252.
const windows1252Marker = "Shop € "

// randomParseDate gives a random date from 2020 to 2026.
func randomParseDate(rng *rand.Rand) types.Date {
	return types.NewDate(2020+rng.IntN(7), time.Month(1+rng.IntN(12)), 1+rng.IntN(28))
}

// randomParseAmount gives a random amount from -10000.00 to 10000.00 as text.
func randomParseAmount(rng *rand.Rand) string {
	cents := rng.IntN(2_000_001) - 1_000_000
	sign := ""
	if cents < 0 {
		sign, cents = "-", -cents
	}
	return fmt.Sprintf("%s%d.%02d", sign, cents/100, cents%100)
}

// ofxFileShape tells which cases a random OFX file has.
type ofxFileShape struct {
	xml, oneLine, crlf, noCloseTxn, decoy, noName, big bool
	// bom: the UTF-8 form starts with a byte order mark.
	bom bool
	// windows1252: the file is also written in Windows-1252.
	windows1252 bool
	// utf8Declares1252: the header of the UTF-8 form declares Windows-1252
	// or ISO-8859-1, as banks often write it.
	utf8Declares1252 bool
	// windows1252Declares: what the header of the Windows-1252 form
	// declares: "1252" (Windows-1252 or ISO-8859-1), "UTF-8", or "".
	windows1252Declares string
}

// randomOFXFile gives a random OFX file written in UTF-8, the same file
// written in Windows-1252 (nil when a letter of the file is not in
// Windows-1252), and the records that ParseOFX must give for each.
//
// The file is SGML (OFX 1.x) or XML (OFX 2.x). Each form gets a random
// header of its own, which the parse does not read: an SGML header with no
// CHARSET, with ENCODING:UTF-8, with CHARSET:NONE, with CHARSET:1252 or
// ISO-8859-1, or with ENCODING:UTF-8 and CHARSET:1252; an XML declaration
// with no encoding, or with encoding UTF-8, windows-1252 or ISO-8859-1. So a
// UTF-8 form can declare Windows-1252, and a Windows-1252 form can declare
// UTF-8. One UTF-8 form in six starts with a BOM. Its tags have letters of
// random case; its elements are on lines of their own (LF,
// CRLF or LF and a tab) or all on one line; the elements of a transaction
// come in random order, some with no NAME, MEMO, FITID or CHECKNUM; an SGML
// transaction may have no </STMTTRN>. The ORG of the header, each NAME and
// MEMO and the marketing text after the list are random texts
// (randomParseText). A transaction of a file in UTF-8 only may have an
// element named FITID with a dotless i, which is not a FITID. One file in
// six is more than 64 KiB: a long memo, or many transactions.
func randomOFXFile(rng *rand.Rand) (utf8Form, windows1252Form []byte, want []ImportRecord, shape ofxFileShape) {
	shape.xml = rng.IntN(2) == 0
	nl := []string{"\n", "\r\n", "", "\n\t"}[rng.IntN(4)]
	shape.oneLine = nl == ""
	shape.crlf = nl == "\r\n"
	shape.big = rng.IntN(6) == 0
	shape.bom = rng.IntN(6) == 0
	shape.windows1252 = rng.IntN(2) == 0
	manyTxns := shape.big && rng.IntN(2) == 0
	text := func(maxWords int) string { return randomParseText(rng, maxWords, shape.windows1252) }

	// tag gives name with each letter in random case.
	tag := func(name string) string {
		b := []byte(name)
		for i, c := range b {
			if 'A' <= c && c <= 'Z' && rng.IntN(2) == 0 {
				b[i] = c + ('a' - 'A')
			}
		}
		return string(b)
	}
	var b strings.Builder
	open := func(name string) { fmt.Fprintf(&b, "<%s>%s", tag(name), nl) }
	end := func(name string) { fmt.Fprintf(&b, "</%s>%s", tag(name), nl) }
	el := func(name, value string) string {
		if shape.xml {
			return "<" + tag(name) + ">" + value + "</" + tag(name) + ">" + nl
		}
		return "<" + tag(name) + ">" + value + nl
	}

	headerNL := nl
	if headerNL != "\r\n" {
		headerNL = "\n"
	}
	header := func(lines ...string) string { return strings.Join(lines, headerNL) + headerNL }
	const ofxPI = `<?OFX OFXHEADER="200" VERSION="220"?>`
	var randomHeader func() string
	if shape.xml {
		randomHeader = func() string {
			decl := []string{
				`<?xml version="1.0"?>`,
				`<?xml version="1.0" encoding="UTF-8"?>`,
				`<?xml version='1.0' encoding='utf-8' standalone='no'?>`,
				`<?xml version="1.0" encoding="windows-1252"?>`,
				`<?xml version="1.0" encoding='ISO-8859-1'?>`,
			}[rng.IntN(5)]
			return header(decl, ofxPI)
		}
	} else {
		randomHeader = func() string {
			lines := [][]string{
				nil,
				{"ENCODING:UTF-8", "CHARSET:NONE"},
				{"ENCODING:USASCII", "CHARSET:NONE"},
				{"ENCODING:USASCII", "CHARSET:1252"},
				{"ENCODING:USASCII", "CHARSET:ISO-8859-1"},
				{"ENCODING:UTF-8", "CHARSET:1252"},
			}[rng.IntN(6)]
			all := append(append([]string{"OFXHEADER:100", "DATA:OFXSGML", "VERSION:102"}, lines...), "")
			return header(all...)
		}
	}
	declares := func(h string) string {
		switch {
		case strings.Contains(h, "1252") || strings.Contains(h, "8859-1"):
			return "1252"
		case strings.Contains(strings.ToUpper(h), "UTF-8"):
			return "UTF-8"
		}
		return ""
	}
	utf8Header, windows1252Header := randomHeader(), randomHeader()
	shape.utf8Declares1252 = declares(utf8Header) == "1252"
	if shape.windows1252 {
		shape.windows1252Declares = declares(windows1252Header)
	}

	org := text(4)
	if shape.windows1252 {
		org = windows1252Marker + text(3)
	}
	open("OFX")
	open("SIGNONMSGSRSV1")
	open("SONRS")
	b.WriteString(el("DTSERVER", "20240131120000"))
	open("FI")
	b.WriteString(el("ORG", org))
	end("FI")
	end("SONRS")
	end("SIGNONMSGSRSV1")
	open("BANKMSGSRSV1")
	open("STMTTRNRS")
	b.WriteString(el("TRNUID", "1001"))
	open("STMTRS")
	b.WriteString(el("CURDEF", "USD"))
	open("BANKTRANLIST")
	b.WriteString(el("DTSTART", "20200101"))

	n := 1 + rng.IntN(6)
	if manyTxns {
		n = 700 + rng.IntN(300)
	}
	longMemoAt := -1
	if shape.big && !manyTxns {
		longMemoAt = rng.IntN(n)
	}
	want = make([]ImportRecord, 0, n)
	for i := range n {
		date := randomParseDate(rng)
		d := date.Time().Format("20060102")
		posted := []string{d, d + "120000", d + "093015.000[-5:EST]", d + "[0:GMT]"}[rng.IntN(4)]
		amount := randomParseAmount(rng)
		rec := ImportRecord{
			Date:       date,
			Amount:     types.MustNewMoney(amount),
			Status:     "U",
			SourceLine: i + 1,
		}
		elements := []string{
			el("TRNTYPE", []string{"DEBIT", "CREDIT", "CHECK"}[rng.IntN(3)]),
			el("DTPOSTED", posted),
			el("TRNAMT", amount),
		}
		if rng.IntN(8) != 0 {
			rec.BankReferenceID = fmt.Sprintf("FIT%d-%d", rng.IntN(100000), i)
			elements = append(elements, el("FITID", rec.BankReferenceID))
		}
		if rng.IntN(4) == 0 {
			rec.CheckNumber = fmt.Sprint(1000 + rng.IntN(9000))
			elements = append(elements, el("CHECKNUM", rec.CheckNumber))
		}
		name, memo := "", ""
		if rng.IntN(5) != 0 {
			name = text(4)
			elements = append(elements, el("NAME", name))
		} else {
			shape.noName = true
		}
		if i == longMemoAt {
			unit := text(2) + " "
			memo = strings.Repeat(unit, 70*1024/len(unit)+1) + "end"
			elements = append(elements, el("MEMO", memo))
		} else if rng.IntN(3) != 0 {
			memo = text(6)
			elements = append(elements, el("MEMO", memo))
		}
		if !shape.windows1252 && rng.IntN(4) == 0 { // "ı" is not in Windows-1252
			shape.decoy = true
			elements = append(elements, el("FıTID", "DECOY"))
		}
		rng.Shuffle(len(elements), func(a, c int) { elements[a], elements[c] = elements[c], elements[a] })

		// The payee is the NAME, or the MEMO when there is no NAME and the MEMO
		// is not too long for a payee name.
		rec.Payee, rec.Memo = name, memo
		if name == "" && utf8.RuneCountInString(memo) <= payee.MaxNameLength {
			rec.Payee, rec.Memo = memo, ""
		}
		want = append(want, rec)

		open("STMTTRN")
		for _, e := range elements {
			b.WriteString(e)
		}
		if !shape.xml && rng.IntN(3) == 0 {
			shape.noCloseTxn = true
		} else {
			end("STMTTRN")
		}
	}
	end("BANKTRANLIST")
	open("LEDGERBAL")
	b.WriteString(el("BALAMT", randomParseAmount(rng)))
	b.WriteString(el("DTASOF", "20240131"))
	end("LEDGERBAL")
	b.WriteString(el("MKTGINFO", text(5)))
	end("STMTRS")
	end("STMTTRNRS")
	end("BANKMSGSRSV1")
	end("OFX")

	body := b.String()
	if shape.big && len(body) <= 64*1024 {
		panic(fmt.Sprintf("a big OFX file has %d bytes", len(body)))
	}
	utf8Form = []byte(utf8Header + body)
	if shape.bom {
		utf8Form = append(append([]byte{}, utf8BOM...), utf8Form...)
	}
	if shape.windows1252 {
		windows1252Form = encodeWindows1252(windows1252Header + body)
	}
	return utf8Form, windows1252Form, want, shape
}

// sameImportRecord tells whether got is want, field by field.
func sameImportRecord(got, want ImportRecord) bool {
	return got.Date.Equal(want.Date) &&
		got.Account == want.Account &&
		got.Payee == want.Payee &&
		got.Category == want.Category &&
		got.Amount.Equal(want.Amount) &&
		got.Memo == want.Memo &&
		got.CheckNumber == want.CheckNumber &&
		got.Status == want.Status &&
		got.TransferAccount == want.TransferAccount &&
		len(got.Splits) == 0 && len(want.Splits) == 0 &&
		got.BankReferenceID == want.BankReferenceID &&
		got.SourceLine == want.SourceLine
}

// checkParsedRecords fails the test when got is not want.
func checkParsedRecords(t *testing.T, form string, got, want []ImportRecord) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("%s form: got %d records, want %d", form, len(got), len(want))
	}
	for i := range want {
		if !sameImportRecord(got[i], want[i]) {
			t.Fatalf("%s form: record %d = %+v,\nwant %+v", form, i, got[i], want[i])
		}
	}
}

// requireParseCases fails the test for each name that no case had.
func requireParseCases(t *testing.T, seen map[string]int, names ...string) {
	t.Helper()
	for _, name := range names {
		if seen[name] == 0 {
			t.Errorf("no case had %s", name)
		}
	}
}

// TestParseOFX_Property parses 200 random OFX files (randomOFXFile), in UTF-8
// and, when each letter is in Windows-1252, also in Windows-1252: each form
// must give the records of the model. Before HIGH-32, ParseOFX found each tag
// in strings.ToUpper of the file and used that offset in the file, so a
// letter whose upper case has another byte length, or a byte that is not
// UTF-8, before a tag moved each later slice (a value lost its end or got
// part of a tag, or the parse panicked); an element named FITID with a
// dotless i was taken as the FITID; a line of more than 64 KiB
// (bufio.Scanner) failed the whole file; and a Windows-1252 file kept its
// bytes, which DuckDB refuses. A header that declares a character set
// changes nothing. The parse must never panic.
func TestParseOFX_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 32))
		utf8Form, windows1252Form, want, shape := randomOFXFile(rng)
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			result := parseOFXNoPanic(t, string(utf8Form))
			if result.HasErrors() {
				t.Fatalf("UTF-8 form: ParseOFX() errors = %v", result.Errors)
			}
			checkParsedRecords(t, "UTF-8", result.Records, want)
			if windows1252Form != nil {
				result := parseOFXNoPanic(t, string(windows1252Form))
				if result.HasErrors() {
					t.Fatalf("Windows-1252 form: ParseOFX() errors = %v", result.Errors)
				}
				checkParsedRecords(t, "Windows-1252", result.Records, want)
			}
		})
		text := string(utf8Form)
		for name, ok := range map[string]bool{
			"XML form":                             shape.xml,
			"SGML form":                            !shape.xml,
			"no line breaks":                       shape.oneLine,
			"CRLF line breaks":                     shape.crlf,
			"an SGML transaction with no close":    shape.noCloseTxn,
			"a transaction with no NAME":           shape.noName,
			"an element named FıTID":               shape.decoy,
			"a file over 64 KiB":                   shape.big,
			"a file over 64 KiB on one line":       shape.big && shape.oneLine,
			"text whose upper case is shorter":     strings.ContainsAny(text, "ıſⱥ"),
			"text whose upper case is longer":      strings.ContainsAny(text, "ɐɫȿ"),
			"a UTF-8 file with a BOM":              shape.bom,
			"a UTF-8 SGML file that declares 1252": shape.utf8Declares1252 && !shape.xml,
			"a UTF-8 XML file that declares 1252":  shape.utf8Declares1252 && shape.xml,
			"an SGML file in Windows-1252":         shape.windows1252 && !shape.xml,
			"an XML file in Windows-1252":          shape.windows1252 && shape.xml,
			"a Windows-1252 file that says 1252":   shape.windows1252Declares == "1252",
			"a Windows-1252 file that says UTF-8":  shape.windows1252 && shape.windows1252Declares == "UTF-8",
			"a Windows-1252 file that says none":   shape.windows1252 && shape.windows1252Declares == "",
			"a letter of the bytes 0x80-0x9F":      strings.ContainsAny(text, "‚ƒ„…†‡ˆ‰Š‹ŒŽ‘’“”•–—˜™š›œžŸ"),
			"a byte that Windows does not define":  strings.ContainsAny(text, "\u0081\u008d\u008f\u0090\u009d"),
			"a Windows-1252 file over 64 KiB":      shape.windows1252 && shape.big,
		} {
			if ok {
				seen[name]++
			}
		}
	}
	requireParseCases(t, seen,
		"XML form", "SGML form", "no line breaks", "CRLF line breaks",
		"an SGML transaction with no close", "a transaction with no NAME",
		"an element named FıTID", "a file over 64 KiB", "a file over 64 KiB on one line",
		"text whose upper case is shorter", "text whose upper case is longer",
		"a UTF-8 file with a BOM",
		"a UTF-8 SGML file that declares 1252", "a UTF-8 XML file that declares 1252",
		"an SGML file in Windows-1252", "an XML file in Windows-1252",
		"a Windows-1252 file that says 1252", "a Windows-1252 file that says UTF-8", "a Windows-1252 file that says none",
		"a letter of the bytes 0x80-0x9F", "a byte that Windows does not define",
		"a Windows-1252 file over 64 KiB",
	)
}

// TestParseQIF_Property parses 150 random QIF files and compares the records
// with those of the model: LF or CRLF line ends, a line end after the last
// line or not, a "^" after the last record or not, blank lines between
// records, and in one file in five a memo of more than 64 KiB. Each record
// must also give the number of its first line. Half of the files have only
// letters of Windows-1252, and are parsed in UTF-8 and in Windows-1252; one
// UTF-8 form in four starts with a BOM. Before HIGH-32, ParseQIF read the
// lines with a bufio.Scanner, which refuses a line of more than 64 KiB, kept
// the bytes of a Windows-1252 file (which DuckDB refuses), and took a BOM as
// the field code of the first line.
func TestParseQIF_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(150) {
		rng := rand.New(rand.NewPCG(seed, 32))
		eol := []string{"\n", "\r\n"}[rng.IntN(2)]
		lastEOL := rng.IntN(2) == 0
		lastCaret := rng.IntN(3) != 0
		long := rng.IntN(5) == 0
		windows1252 := rng.IntN(2) == 0
		bom := rng.IntN(4) == 0
		text := func(maxWords int) string { return randomParseText(rng, maxWords, windows1252) }

		var lines []string
		if rng.IntN(2) == 0 {
			lines = append(lines, "!Type:Bank")
		}
		n := 1 + rng.IntN(5)
		longAt := rng.IntN(n)
		blank := false
		want := make([]ImportRecord, 0, n)
		for i := range n {
			if rng.IntN(3) == 0 {
				lines = append(lines, "")
				blank = true
			}
			date := randomParseDate(rng)
			amount := randomParseAmount(rng)
			rec := ImportRecord{
				Date:       date,
				Amount:     types.MustNewMoney(amount),
				Status:     "U",
				SourceLine: len(lines) + 1,
			}
			lines = append(lines, "D"+date.Time().Format("01/02/2006"), "T"+amount)
			switch {
			case windows1252 && i == 0:
				rec.Payee = windows1252Marker + text(3)
			case rng.IntN(5) != 0:
				rec.Payee = text(4)
			}
			if rec.Payee != "" {
				lines = append(lines, "P"+rec.Payee)
			}
			if long && i == longAt {
				rec.Memo = strings.Repeat("memo ", 70*1024/5) + text(3)
			} else if rng.IntN(2) == 0 {
				rec.Memo = text(6)
			}
			if rec.Memo != "" {
				lines = append(lines, "M"+rec.Memo)
			}
			if rng.IntN(2) == 0 {
				rec.Category = text(2)
				lines = append(lines, "L"+rec.Category)
			}
			if rng.IntN(4) == 0 {
				rec.CheckNumber = fmt.Sprint(100 + rng.IntN(900))
				lines = append(lines, "N"+rec.CheckNumber)
			}
			switch rng.IntN(3) {
			case 1:
				lines = append(lines, "C*")
				rec.Status = "C"
			case 2:
				lines = append(lines, "CX")
				rec.Status = "R"
			}
			if i < n-1 || lastCaret {
				lines = append(lines, "^")
			}
			want = append(want, rec)
		}
		input := strings.Join(lines, eol)
		if lastEOL {
			input += eol
		}
		forms := map[string][]byte{"UTF-8": []byte(input)}
		if bom {
			forms["UTF-8"] = append(append([]byte{}, utf8BOM...), input...)
		}
		if windows1252 {
			forms["Windows-1252"] = encodeWindows1252(input)
		}

		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			for form, data := range forms {
				result, err := ParseQIF(strings.NewReader(string(data)))
				if err != nil {
					t.Fatalf("%s form: ParseQIF() error = %v", form, err)
				}
				if result.HasErrors() {
					t.Fatalf("%s form: ParseQIF() errors = %v", form, result.Errors)
				}
				checkParsedRecords(t, form, result.Records, want)
			}
		})
		for name, ok := range map[string]bool{
			"LF line ends":                 eol == "\n",
			"CRLF line ends":               eol == "\r\n",
			"no line end after the last":   !lastEOL,
			"no ^ after the last record":   !lastCaret,
			"a blank line between records": blank,
			"a line over 64 KiB":           long,
			"a Windows-1252 file":          windows1252,
			"a UTF-8 file with a BOM":      bom,
		} {
			if ok {
				seen[name]++
			}
		}
	}
	requireParseCases(t, seen,
		"LF line ends", "CRLF line ends", "no line end after the last",
		"no ^ after the last record", "a blank line between records", "a line over 64 KiB",
		"a Windows-1252 file", "a UTF-8 file with a BOM",
	)
}

// TestParseCSV_Encoding_Property parses 150 random CSV files, with their
// columns in random order, LF or CRLF line ends, and fields that CSV must
// quote. Half of the files have only letters of Windows-1252 and are parsed
// in UTF-8 and in Windows-1252; one UTF-8 form in four starts with a BOM, as
// Excel writes it. Each form must give the records of the model. Before
// HIGH-32, a Windows-1252 file kept its bytes, which DuckDB refuses, and a
// BOM made the parse refuse the file (the first column name was not "Date").
func TestParseCSV_Encoding_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(150) {
		rng := rand.New(rand.NewPCG(seed, 32))
		windows1252 := rng.IntN(2) == 0
		bom := rng.IntN(4) == 0
		crlf := rng.IntN(2) == 0
		quoted := false
		text := func(maxWords int) string {
			s := randomParseText(rng, maxWords, windows1252)
			switch rng.IntN(6) {
			case 0:
				s += ", Inc"
			case 1:
				s = `"` + s + `" store`
			}
			return s
		}

		columns := []string{"Date", "Payee", "Category", "Amount", "Memo", "Check Number"}
		rng.Shuffle(len(columns), func(a, c int) { columns[a], columns[c] = columns[c], columns[a] })
		var buf strings.Builder
		w := csv.NewWriter(&buf)
		w.UseCRLF = crlf
		if err := w.Write(columns); err != nil {
			t.Fatal(err)
		}
		n := 1 + rng.IntN(8)
		want := make([]ImportRecord, 0, n)
		for i := range n {
			date := randomParseDate(rng)
			amount := randomParseAmount(rng)
			rec := ImportRecord{
				Date:       date,
				Amount:     types.MustNewMoney(amount),
				Payee:      text(3),
				Category:   text(2), // a row with no category can start a split
				SourceLine: i + 2,
			}
			if windows1252 && i == 0 {
				rec.Payee = windows1252Marker + text(2)
			}
			if rng.IntN(2) == 0 {
				rec.Memo = text(5)
			}
			if rng.IntN(4) == 0 {
				rec.CheckNumber = fmt.Sprint(100 + rng.IntN(900))
			}
			want = append(want, rec)
			fields := map[string]string{
				"Date": date.String(), "Payee": rec.Payee, "Category": rec.Category,
				"Amount": amount, "Memo": rec.Memo, "Check Number": rec.CheckNumber,
			}
			row := make([]string, len(columns))
			for c, col := range columns {
				row[c] = fields[col]
				quoted = quoted || strings.ContainsAny(row[c], `,"`)
			}
			if err := w.Write(row); err != nil {
				t.Fatal(err)
			}
		}
		w.Flush()
		input := buf.String()
		forms := map[string][]byte{"UTF-8": []byte(input)}
		if bom {
			forms["UTF-8"] = append(append([]byte{}, utf8BOM...), input...)
		}
		if windows1252 {
			forms["Windows-1252"] = encodeWindows1252(input)
		}

		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			for form, data := range forms {
				result, err := ParseCSV(strings.NewReader(string(data)))
				if err != nil {
					t.Fatalf("%s form: ParseCSV() error = %v", form, err)
				}
				if result.HasErrors() {
					t.Fatalf("%s form: ParseCSV() errors = %v", form, result.Errors)
				}
				checkParsedRecords(t, form, result.Records, want)
			}
		})
		for name, ok := range map[string]bool{
			"a Windows-1252 file":         windows1252,
			"a UTF-8 file with a BOM":     bom,
			"a Windows-1252 file in CRLF": windows1252 && crlf,
			"a field that CSV quotes":     quoted,
			"the Date column not first":   columns[0] != "Date",
		} {
			if ok {
				seen[name]++
			}
		}
	}
	requireParseCases(t, seen,
		"a Windows-1252 file", "a UTF-8 file with a BOM", "a Windows-1252 file in CRLF",
		"a field that CSV quotes", "the Date column not first",
	)
}
