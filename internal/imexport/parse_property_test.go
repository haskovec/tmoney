package imexport

import (
	"fmt"
	"math/rand/v2"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/types"
)

// parseTextPieces are the pieces of the random texts of the parse property
// tests: ASCII, letters whose strings.ToUpper form has fewer bytes ("ı", "ſ",
// "ⱥ") or more bytes ("ɐ", "ɫ", "ȿ"), letters that keep their length, and bytes
// that are not UTF-8 (a Windows-1252 "É" and 0xFF). No piece is a "<" (it
// starts the next OFX tag), a "&" (an XML entity) or white space.
var parseTextPieces = []string{
	"a", "Z", "m", "q", "7", "0", "#", "-", ".", "'", ">", "/", "(",
	"ı", "ſ", "ⱥ", "ɐ", "ɫ", "ȿ",
	"é", "€", "ß", "İ", "ﬁ", "\u212a",
	"\xc9", "\xff",
}

// randomParseText gives a text of 1 to maxWords words of 1 to 6 pieces each,
// with one space between two words and no space at the start or the end.
func randomParseText(rng *rand.Rand, maxWords int) string {
	var b strings.Builder
	for w := range 1 + rng.IntN(maxWords) {
		if w > 0 {
			b.WriteByte(' ')
		}
		for range 1 + rng.IntN(6) {
			b.WriteString(parseTextPieces[rng.IntN(len(parseTextPieces))])
		}
	}
	return b.String()
}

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
}

// randomOFXFile gives a random OFX file and the records that ParseOFX must
// give for it. The file is SGML (OFX 1.x, with a CHARSET:1252 header) or XML
// (OFX 2.x); its tags have letters of random case; its elements are on lines
// of their own (LF, CRLF or LF and a tab) or all on one line; the elements of a
// transaction come in random order, some with no NAME, MEMO, FITID or
// CHECKNUM; an SGML transaction may have no </STMTTRN>. The ORG of the header,
// each NAME and MEMO and the marketing text after the list are random texts
// (randomParseText). A transaction may have an element named FITID with a
// dotless i, which is not a FITID. One file in six is more than 64 KiB: a long
// memo, or many transactions.
func randomOFXFile(rng *rand.Rand) (string, []ImportRecord, ofxFileShape) {
	var shape ofxFileShape
	shape.xml = rng.IntN(2) == 0
	nl := []string{"\n", "\r\n", "", "\n\t"}[rng.IntN(4)]
	shape.oneLine = nl == ""
	shape.crlf = nl == "\r\n"
	shape.big = rng.IntN(6) == 0
	manyTxns := shape.big && rng.IntN(2) == 0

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
	header := []string{"OFXHEADER:100", "DATA:OFXSGML", "VERSION:102", "CHARSET:1252", ""}
	if shape.xml {
		header = []string{`<?xml version="1.0" encoding="UTF-8"?>`, `<?OFX OFXHEADER="200" VERSION="220"?>`}
	}
	for _, line := range header {
		b.WriteString(line)
		b.WriteString(headerNL)
	}
	open("OFX")
	open("SIGNONMSGSRSV1")
	open("SONRS")
	b.WriteString(el("DTSERVER", "20240131120000"))
	open("FI")
	b.WriteString(el("ORG", randomParseText(rng, 4)))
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
	want := make([]ImportRecord, 0, n)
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
			name = randomParseText(rng, 4)
			elements = append(elements, el("NAME", name))
		} else {
			shape.noName = true
		}
		if i == longMemoAt {
			unit := randomParseText(rng, 2) + " "
			memo = strings.Repeat(unit, 70*1024/len(unit)+1) + "end"
			elements = append(elements, el("MEMO", memo))
		} else if rng.IntN(3) != 0 {
			memo = randomParseText(rng, 6)
			elements = append(elements, el("MEMO", memo))
		}
		if rng.IntN(4) == 0 {
			shape.decoy = true
			elements = append(elements, el("FıTID", "DECOY"))
		}
		rng.Shuffle(len(elements), func(a, c int) { elements[a], elements[c] = elements[c], elements[a] })

		// The payee is the NAME, or the MEMO when there is no NAME.
		rec.Payee, rec.Memo = name, memo
		if name == "" {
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
	b.WriteString(el("MKTGINFO", randomParseText(rng, 5)))
	end("STMTRS")
	end("STMTTRNRS")
	end("BANKMSGSRSV1")
	end("OFX")

	content := b.String()
	if shape.big && len(content) <= 64*1024 {
		panic(fmt.Sprintf("a big OFX file has %d bytes", len(content)))
	}
	return content, want, shape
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

// TestParseOFX_Property parses 200 random OFX files (randomOFXFile) and
// compares the records with those of the model. Before HIGH-32, ParseOFX found
// each tag in strings.ToUpper of the file and used that offset in the file, so
// a letter whose upper case has another byte length, or a byte that is not
// UTF-8, before a tag moved each later slice (a value lost its end or got part
// of a tag, or the parse panicked), an element named FITID with a dotless i was
// taken as the FITID, and a line of more than 64 KiB (bufio.Scanner) failed
// the whole file. The parse must never panic.
func TestParseOFX_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(200) {
		rng := rand.New(rand.NewPCG(seed, 32))
		content, want, shape := randomOFXFile(rng)
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			result := parseOFXNoPanic(t, content)
			if result.HasErrors() {
				t.Fatalf("ParseOFX() errors = %v", result.Errors)
			}
			if len(result.Records) != len(want) {
				t.Fatalf("got %d records, want %d", len(result.Records), len(want))
			}
			for i := range want {
				if !sameImportRecord(result.Records[i], want[i]) {
					t.Fatalf("record %d = %+v,\nwant %+v", i, result.Records[i], want[i])
				}
			}
		})
		for name, ok := range map[string]bool{
			"XML form":                          shape.xml,
			"SGML form":                         !shape.xml,
			"no line breaks":                    shape.oneLine,
			"CRLF line breaks":                  shape.crlf,
			"an SGML transaction with no close": shape.noCloseTxn,
			"a transaction with no NAME":        shape.noName,
			"an element named FıTID":            shape.decoy,
			"a file over 64 KiB":                shape.big,
			"a file over 64 KiB on one line":    shape.big && shape.oneLine,
			"text whose upper case is shorter":  strings.ContainsAny(content, "ıſⱥ"),
			"text whose upper case is longer":   strings.ContainsAny(content, "ɐɫȿ"),
			"text that is not UTF-8":            !utf8.ValidString(content),
		} {
			if ok {
				seen[name]++
			}
		}
	}
	for _, name := range []string{
		"XML form", "SGML form", "no line breaks", "CRLF line breaks",
		"an SGML transaction with no close", "a transaction with no NAME",
		"an element named FıTID", "a file over 64 KiB", "a file over 64 KiB on one line",
		"text whose upper case is shorter", "text whose upper case is longer",
		"text that is not UTF-8",
	} {
		if seen[name] == 0 {
			t.Errorf("no case had %s", name)
		}
	}
}

// TestParseQIF_Property parses 150 random QIF files and compares the records
// with those of the model: LF or CRLF line ends, a line end after the last
// line or not, a "^" after the last record or not, blank lines between
// records, and in one file in five a memo of more than 64 KiB. Each record
// must also give the number of its first line. Before HIGH-32, ParseQIF read
// the lines with a bufio.Scanner, which refuses a line of more than 64 KiB.
func TestParseQIF_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(150) {
		rng := rand.New(rand.NewPCG(seed, 32))
		eol := []string{"\n", "\r\n"}[rng.IntN(2)]
		lastEOL := rng.IntN(2) == 0
		lastCaret := rng.IntN(3) != 0
		long := rng.IntN(5) == 0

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
			if rng.IntN(5) != 0 {
				rec.Payee = randomParseText(rng, 4)
				lines = append(lines, "P"+rec.Payee)
			}
			if long && i == longAt {
				rec.Memo = strings.Repeat("memo ", 70*1024/5) + randomParseText(rng, 3)
			} else if rng.IntN(2) == 0 {
				rec.Memo = randomParseText(rng, 6)
			}
			if rec.Memo != "" {
				lines = append(lines, "M"+rec.Memo)
			}
			if rng.IntN(2) == 0 {
				rec.Category = randomParseText(rng, 2)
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

		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			result, err := ParseQIF(strings.NewReader(input))
			if err != nil {
				t.Fatalf("ParseQIF() error = %v", err)
			}
			if result.HasErrors() {
				t.Fatalf("ParseQIF() errors = %v", result.Errors)
			}
			if len(result.Records) != len(want) {
				t.Fatalf("got %d records, want %d", len(result.Records), len(want))
			}
			for i := range want {
				if !sameImportRecord(result.Records[i], want[i]) {
					t.Fatalf("record %d = %+v,\nwant %+v", i, result.Records[i], want[i])
				}
			}
		})
		for name, ok := range map[string]bool{
			"LF line ends":                 eol == "\n",
			"CRLF line ends":               eol == "\r\n",
			"no line end after the last":   !lastEOL,
			"no ^ after the last record":   !lastCaret,
			"a blank line between records": blank,
			"a line over 64 KiB":           long,
		} {
			if ok {
				seen[name]++
			}
		}
	}
	for _, name := range []string{
		"LF line ends", "CRLF line ends", "no line end after the last",
		"no ^ after the last record", "a blank line between records", "a line over 64 KiB",
	} {
		if seen[name] == 0 {
			t.Errorf("no case had %s", name)
		}
	}
}
