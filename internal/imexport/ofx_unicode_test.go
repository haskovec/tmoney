package imexport

import (
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/types"
)

// lengthChangingTexts are texts whose strings.ToUpper form has another byte
// length than the text: "ı" (2 bytes) becomes "I" (1 byte), "ɐ" (2 bytes)
// becomes "Ɐ" (3 bytes), and a byte that is not UTF-8 (0xC9, an "É" in a
// Windows-1252 file) becomes U+FFFD (3 bytes). An SGML OFX file in
// CHARSET:1252 gives the last case for each accented letter. Since the parse
// decodes such a file as Windows-1252 before it finds the tags, want gives
// the decoded text; for each other text it is the text.
var lengthChangingTexts = []struct {
	name string
	text string
	want string
}{
	{"dotless i (shorter)", "Kıyı Cafe", ""},
	{"long s (shorter)", "Paſs Shop", ""},
	{"a with stroke (shorter)", "Bⱥker", ""},
	{"turned a (longer)", "Sɐle Store", ""},
	{"l with middle tilde (longer)", "Caɫe Bar", ""},
	{"s with swash tail (longer)", "Shoȿ Mart", ""},
	{"Windows-1252 byte (longer)", "CAF\xc9 PARIS", "CAFÉ PARIS"},
	{"many longer runes", strings.Repeat("ɐ", 40), ""},
	{"many shorter runes", strings.Repeat("ı", 40), ""},
}

// TestParseOFX_TextWhoseUpperCaseHasAnotherLength puts each length-changing
// text in the header of the file, in the NAME and in the MEMO of a
// transaction, in SGML and in XML form. Before HIGH-32, ParseOFX found each tag
// in strings.ToUpper(content) and used that offset in content, so a text before
// a tag moved the slice: the parse lost the end of a name, put part of a tag in
// a memo, or panicked with a slice out of range.
func TestParseOFX_TextWhoseUpperCaseHasAnotherLength(t *testing.T) {
	for _, tc := range lengthChangingTexts {
		for _, form := range []string{"SGML", "XML"} {
			t.Run(tc.name+"/"+form, func(t *testing.T) {
				el := func(tag, value string) string {
					if form == "XML" {
						return "<" + tag + ">" + value + "</" + tag + ">\n"
					}
					return "<" + tag + ">" + value + "\n"
				}
				var b strings.Builder
				b.WriteString("<OFX><SIGNONMSGSRSV1><SONRS><FI>")
				b.WriteString(el("ORG", tc.text))
				b.WriteString("</FI></SONRS></SIGNONMSGSRSV1>\n")
				b.WriteString("<BANKMSGSRSV1><STMTTRNRS><STMTRS><BANKTRANLIST>\n")
				for i := range 3 {
					b.WriteString("<STMTTRN>\n")
					b.WriteString(el("DTPOSTED", fmt.Sprintf("2024011%d", i+1)))
					b.WriteString(el("TRNAMT", fmt.Sprintf("-%d.25", i+1)))
					b.WriteString(el("FITID", fmt.Sprintf("FIT%d", i)))
					b.WriteString(el("NAME", tc.text+fmt.Sprint(i)))
					b.WriteString(el("MEMO", "memo "+tc.text))
					b.WriteString("</STMTTRN>\n")
				}
				b.WriteString("</BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>\n")

				result := parseOFXNoPanic(t, b.String())
				if result.HasErrors() {
					t.Fatalf("ParseOFX() errors = %v", result.Errors)
				}
				if len(result.Records) != 3 {
					t.Fatalf("got %d records, want 3", len(result.Records))
				}
				for i, rec := range result.Records {
					wantText := tc.want
					if wantText == "" {
						wantText = tc.text
					}
					if want := wantText + fmt.Sprint(i); rec.Payee != want {
						t.Errorf("record %d payee = %q, want %q", i, rec.Payee, want)
					}
					if want := "memo " + wantText; rec.Memo != want {
						t.Errorf("record %d memo = %q, want %q", i, rec.Memo, want)
					}
					if want := fmt.Sprintf("FIT%d", i); rec.BankReferenceID != want {
						t.Errorf("record %d FITID = %q, want %q", i, rec.BankReferenceID, want)
					}
					if want := types.MustNewMoney(fmt.Sprintf("-%d.25", i+1)); !rec.Amount.Equal(want) {
						t.Errorf("record %d amount = %v, want %v", i, rec.Amount, want)
					}
				}
			})
		}
	}
}

// TestParseOFX_TagWithANonASCIILetterIsNotATag gives a transaction an element
// whose name is FITID with a dotless i. strings.ToUpper makes that name FITID,
// so before HIGH-32 the parse took its value as the bank reference ID. A tag
// name is ASCII, and only ASCII letters fold.
func TestParseOFX_TagWithANonASCIILetterIsNotATag(t *testing.T) {
	input := "<OFX><BANKTRANLIST><STMTTRN>\n<FıTID>DECOY\n<DTPOSTED>20240115\n<TRNAMT>-1.00\n<FITID>REAL\n<NAME>Shop\n</STMTTRN></BANKTRANLIST></OFX>"
	result := parseOFXNoPanic(t, input)
	if result.HasErrors() || len(result.Records) != 1 {
		t.Fatalf("ParseOFX() = %d records, errors %v; want 1 record", len(result.Records), result.Errors)
	}
	if got := result.Records[0].BankReferenceID; got != "REAL" {
		t.Errorf("FITID = %q, want %q", got, "REAL")
	}
}

// TestParseOFX_LineOver64KiB parses files with a line longer than the 64 KiB
// token limit of bufio.Scanner: an SGML file with no line breaks (as some banks
// send it) and a file with a long memo. Before HIGH-32, ParseOFX read the file
// with a bufio.Scanner and refused each such file with "token too long".
func TestParseOFX_LineOver64KiB(t *testing.T) {
	t.Run("one line, many transactions", func(t *testing.T) {
		var b strings.Builder
		b.WriteString("OFXHEADER:100\r\nDATA:OFXSGML\r\n\r\n<OFX><BANKMSGSRSV1><STMTTRNRS><STMTRS><BANKTRANLIST>")
		const n = 1500
		for i := range n {
			fmt.Fprintf(&b, "<STMTTRN><TRNTYPE>DEBIT<DTPOSTED>20240115<TRNAMT>-%d.00<FITID>F%05d<NAME>Payee %d<MEMO>Memo %d</STMTTRN>", i+1, i, i, i)
		}
		b.WriteString("</BANKTRANLIST></STMTRS></STMTTRNRS></BANKMSGSRSV1></OFX>")
		if b.Len() <= 64*1024 {
			t.Fatalf("test file is %d bytes, want more than 64 KiB", b.Len())
		}

		result := parseOFXNoPanic(t, b.String())
		if result.HasErrors() {
			t.Fatalf("ParseOFX() errors = %v", result.Errors)
		}
		if len(result.Records) != n {
			t.Fatalf("got %d records, want %d", len(result.Records), n)
		}
		last := result.Records[n-1]
		if last.Payee != fmt.Sprintf("Payee %d", n-1) || last.BankReferenceID != fmt.Sprintf("F%05d", n-1) {
			t.Errorf("last record = %+v", last)
		}
	})

	t.Run("long memo", func(t *testing.T) {
		memo := strings.Repeat("m", 200*1024)
		input := "<OFX><BANKTRANLIST>\r\n<STMTTRN>\r\n<DTPOSTED>20240115\r\n<TRNAMT>-1.00\r\n<NAME>Shop\r\n<MEMO>" + memo + "\r\n</STMTTRN>\r\n</BANKTRANLIST></OFX>"
		result := parseOFXNoPanic(t, input)
		if result.HasErrors() || len(result.Records) != 1 {
			t.Fatalf("ParseOFX() = %d records, errors %v; want 1 record", len(result.Records), result.Errors)
		}
		if result.Records[0].Memo != memo {
			t.Errorf("memo has %d bytes, want %d", len(result.Records[0].Memo), len(memo))
		}
	})
}

// TestParseQIF_LineOver64KiB parses a QIF file with a memo line longer than the
// 64 KiB token limit of bufio.Scanner, with LF and with CRLF line ends, and
// with and without a line end after the last line. Before HIGH-32, ParseQIF
// read the file with a bufio.Scanner and refused it with "token too long".
func TestParseQIF_LineOver64KiB(t *testing.T) {
	memo := strings.Repeat("q", 100*1024)
	for _, eol := range []string{"\n", "\r\n"} {
		for _, lastEOL := range []bool{true, false} {
			t.Run(fmt.Sprintf("eol %q last %v", eol, lastEOL), func(t *testing.T) {
				lines := []string{"!Type:Bank", "D01/15/2024", "T-1.00", "PShop", "M" + memo, "^", "D01/16/2024", "T-2.00", "PStore", "^"}
				input := strings.Join(lines, eol)
				if lastEOL {
					input += eol
				}
				result, err := ParseQIF(strings.NewReader(input))
				if err != nil {
					t.Fatalf("ParseQIF() error = %v", err)
				}
				if result.HasErrors() || len(result.Records) != 2 {
					t.Fatalf("ParseQIF() = %d records, errors %v; want 2 records", len(result.Records), result.Errors)
				}
				if result.Records[0].Memo != memo {
					t.Errorf("memo has %d bytes, want %d", len(result.Records[0].Memo), len(memo))
				}
				if got := result.Records[1].SourceLine; got != 7 {
					t.Errorf("second record SourceLine = %d, want 7", got)
				}
			})
		}
	}
}

// parseOFXNoPanic parses input and fails the test, with no panic, when the
// parse returns an error or panics.
func parseOFXNoPanic(t *testing.T, input string) (result *ParseResult) {
	t.Helper()
	defer func() {
		if r := recover(); r != nil {
			t.Fatalf("ParseOFX() panicked: %v", r)
		}
	}()
	result, err := ParseOFX(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseOFX() error = %v", err)
	}
	return result
}
