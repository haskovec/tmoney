package imexport

import (
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/iotest"
	"unicode/utf8"

	"github.com/haskovec/tmoney/internal/types"
)

// windows1252TestTable gives the letter of each byte from 0x80 to 0x9F in
// Windows-1252, as WHATWG defines it, written as letters here apart from the
// table of the code (windows1252High). The five bytes that Windows does not
// define (0x81, 0x8D, 0x8F, 0x90, 0x9D) are the C1 control of the same number.
var windows1252TestTable = [32]rune{
	'€', '\u0081', '‚', 'ƒ', '„', '…', '†', '‡', // 0x80-0x87
	'ˆ', '‰', 'Š', '‹', 'Œ', '\u008d', 'Ž', '\u008f', // 0x88-0x8F
	'\u0090', '‘', '’', '“', '”', '•', '–', '—', // 0x90-0x97
	'˜', '™', 'š', '›', 'œ', '\u009d', 'ž', 'Ÿ', // 0x98-0x9F
}

// encodeWindows1252 gives s in Windows-1252, by windows1252TestTable. It
// panics on a letter that Windows-1252 does not have.
func encodeWindows1252(s string) []byte {
	out := make([]byte, 0, len(s))
	for _, r := range s {
		switch {
		case r < 0x80 || (0xA0 <= r && r <= 0xFF):
			out = append(out, byte(r))
		default:
			i := slices.Index(windows1252TestTable[:], r)
			if i < 0 {
				panic(fmt.Sprintf("%q is not in Windows-1252", r))
			}
			out = append(out, byte(0x80+i))
		}
	}
	return out
}

// TestDecodeWindows1252_EachByte decodes each of the 32 bytes from 0x80 to
// 0x9F and compares it with the table of WHATWG; decodes some ISO-8859-1
// bytes and ASCII; and decodes each of the 256 bytes, which must give valid
// UTF-8 that encodes back to the byte.
func TestDecodeWindows1252_EachByte(t *testing.T) {
	for i, want := range windows1252TestTable {
		b := byte(0x80 + i)
		if got := decodeWindows1252([]byte{b}); got != string(want) {
			t.Errorf("byte 0x%02X = %q (U+%04X), want %q (U+%04X)", b, got, []rune(got)[0], string(want), want)
		}
	}
	for b, want := range map[byte]string{0xA0: "\u00a0", 0xA3: "£", 0xB0: "°", 0xC9: "É", 0xE9: "é", 0xF1: "ñ", 0xFF: "ÿ", 'a': "a", '<': "<", 0x00: "\x00"} {
		if got := decodeWindows1252([]byte{b}); got != want {
			t.Errorf("byte 0x%02X = %q, want %q", b, got, want)
		}
	}
	for b := range 256 {
		got := decodeWindows1252([]byte{byte(b)})
		if !utf8.ValidString(got) {
			t.Errorf("byte 0x%02X gives %q, which is not UTF-8", b, got)
			continue
		}
		if back := encodeWindows1252(got); len(back) != 1 || back[0] != byte(b) {
			t.Errorf("byte 0x%02X gives %q, which encodes back to % X", b, got, back)
		}
	}
	if got, want := decodeWindows1252([]byte("Caf\xe9 \x80 5 \x93ok\x94")), "Café € 5 “ok”"; got != want {
		t.Errorf("text = %q, want %q", got, want)
	}
}

// TestDecodeImportText gives the rule of the decode: a UTF-8 BOM is removed
// and declares UTF-8; a file that declares Windows-1252 is Windows-1252; any
// other file is UTF-8 when it is valid UTF-8, else Windows-1252.
func TestDecodeImportText(t *testing.T) {
	tests := []struct {
		name     string
		data     string
		declared importEncoding
		want     string
	}{
		{"ASCII", "Shop", encodingUndeclared, "Shop"},
		{"empty", "", encodingUndeclared, ""},
		{"UTF-8, undeclared", "Café", encodingUndeclared, "Café"},
		{"UTF-8, declared", "Café", encodingUTF8, "Café"},
		{"Windows-1252, undeclared", "Caf\xe9", encodingUndeclared, "Café"},
		{"Windows-1252, declared", "Caf\xe9 \x80", encodingWindows1252, "Café €"},
		{"Windows-1252, declared UTF-8", "Caf\xe9", encodingUTF8, "Café"},
		{"UTF-8 bytes, declared Windows-1252", "Caf\xc3\xa9", encodingWindows1252, "CafÃ©"},
		{"BOM, UTF-8", "\xef\xbb\xbfCafé", encodingUndeclared, "Café"},
		{"BOM, declared Windows-1252", "\xef\xbb\xbfCafé", encodingWindows1252, "Café"},
		{"BOM, then bytes that are not UTF-8", "\xef\xbb\xbfCaf\xe9", encodingUndeclared, "Café"},
		{"BOM only", "\xef\xbb\xbf", encodingUndeclared, ""},
		{"BOM not at the start", "a\xef\xbb\xbfb", encodingUndeclared, "a\ufeffb"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decodeImportText([]byte(tt.data), tt.declared)
			if got != tt.want {
				t.Errorf("decodeImportText(%q) = %q, want %q", tt.data, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("decodeImportText(%q) = %q, which is not UTF-8", tt.data, got)
			}
		})
	}
}

// TestOFXDeclaredEncoding reads the character set that an OFX file declares:
// the CHARSET and ENCODING header lines of an SGML file, and the encoding of
// the XML declaration of an XML file.
func TestOFXDeclaredEncoding(t *testing.T) {
	tests := []struct {
		name string
		data string
		want importEncoding
	}{
		{"SGML CHARSET:1252", "OFXHEADER:100\nDATA:OFXSGML\nENCODING:USASCII\nCHARSET:1252\n\n<OFX>", encodingWindows1252},
		{"SGML CHARSET:ISO-8859-1, CRLF", "OFXHEADER:100\r\nENCODING:USASCII\r\nCHARSET:ISO-8859-1\r\n\r\n<OFX>", encodingWindows1252},
		{"SGML CHARSET 8859-1 with spaces and lower case", "ofxheader:100\ncharset : 8859-1 \n<OFX>", encodingWindows1252},
		{"SGML CHARSET:NONE", "OFXHEADER:100\nENCODING:USASCII\nCHARSET:NONE\n<OFX>", encodingUndeclared},
		{"SGML ENCODING:UTF-8", "OFXHEADER:100\nENCODING:UTF-8\nCHARSET:NONE\n<OFX>", encodingUTF8},
		{"SGML ENCODING:UTF-8 wins over CHARSET:1252", "OFXHEADER:100\nENCODING:UTF-8\nCHARSET:1252\n<OFX>", encodingUTF8},
		{"SGML CHARSET before ENCODING:UTF-8", "CHARSET:1252\nENCODING:UTF-8\n<OFX>", encodingUTF8},
		{"SGML no header", "<OFX><STMTTRN>", encodingUndeclared},
		{"SGML header with a BOM", "\xef\xbb\xbfOFXHEADER:100\nCHARSET:1252\n<OFX>", encodingWindows1252},
		{"SGML CHARSET after the first tag", "<OFX>\nCHARSET:1252\n", encodingUndeclared},
		{"SGML unknown CHARSET", "CHARSET:437\n<OFX>", encodingUndeclared},
		{"XML windows-1252", `<?xml version="1.0" encoding="windows-1252"?><OFX>`, encodingWindows1252},
		{"XML ISO-8859-1, single quotes", `<?xml version='1.0' encoding='ISO-8859-1'?><OFX>`, encodingWindows1252},
		{"XML UTF-8, spaces around =", "<?xml version=\"1.0\" encoding = \"utf-8\" standalone=\"no\"?>\n<OFX>", encodingUTF8},
		{"XML no encoding", `<?xml version="1.0"?><OFX>`, encodingUndeclared},
		{"XML BOM and white space first", "\xef\xbb\xbf \n<?xml version=\"1.0\" encoding=\"cp1252\"?><OFX>", encodingWindows1252},
		{"XML declaration with no end", `<?xml version="1.0" encoding="windows-1252"`, encodingUndeclared},
		{"XML unknown encoding", `<?xml version="1.0" encoding="UTF-16"?><OFX>`, encodingUndeclared},
		{"XML CHARSET text is not the declaration", "<?xml version=\"1.0\"?>\nCHARSET:1252\n<OFX>", encodingUndeclared},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ofxDeclaredEncoding([]byte(tt.data)); got != tt.want {
				t.Errorf("ofxDeclaredEncoding(%q) = %v, want %v", tt.data, got, tt.want)
			}
		})
	}
}

// TestParseOFX_DeclaredCharset parses an SGML file with CHARSET:1252 whose
// bytes are Windows-1252 (and so not UTF-8), the same file with no CHARSET,
// and an XML file with encoding="windows-1252": each gives "Café". Before,
// the parse kept the byte 0xE9 as it was, and the dry-run failed with "could
// not bind parameter" (DuckDB refuses text that is not UTF-8).
func TestParseOFX_DeclaredCharset(t *testing.T) {
	body := "<OFX><BANKTRANLIST><STMTTRN><DTPOSTED>20240215<TRNAMT>-4.50<FITID>A1<NAME>Caf\xe9 Ol\xe9<MEMO>\x80 5 \x93tip\x94</STMTTRN></BANKTRANLIST></OFX>"
	for name, input := range map[string]string{
		"SGML CHARSET:1252":                    "OFXHEADER:100\nDATA:OFXSGML\nENCODING:USASCII\nCHARSET:1252\n\n" + body,
		"SGML no CHARSET":                      "OFXHEADER:100\nDATA:OFXSGML\n\n" + body,
		"XML windows-1252":                     "<?xml version=\"1.0\" encoding=\"windows-1252\"?>\n" + strings.ReplaceAll(strings.ReplaceAll(body, "<MEMO>", "</NAME><MEMO>"), "</STMTTRN>", "</MEMO></STMTTRN>"),
		"SGML ENCODING:UTF-8, bytes not UTF-8": "OFXHEADER:100\nENCODING:UTF-8\nCHARSET:NONE\n\n" + body,
	} {
		t.Run(name, func(t *testing.T) {
			result := parseOFXNoPanic(t, input)
			if result.HasErrors() || len(result.Records) != 1 {
				t.Fatalf("ParseOFX() = %d records, errors %v; want 1 record", len(result.Records), result.Errors)
			}
			if got := result.Records[0].Payee; got != "Café Olé" {
				t.Errorf("payee = %q, want %q", got, "Café Olé")
			}
			if got := result.Records[0].Memo; got != "€ 5 “tip”" {
				t.Errorf("memo = %q, want %q", got, "€ 5 “tip”")
			}
		})
	}
}

// TestParseOFX_CharsetHeaderWinsOverValidUTF8 parses an SGML file that
// declares CHARSET:1252 and whose bytes are also valid UTF-8: the file is
// Windows-1252, as it declares, so the two bytes of a UTF-8 "é" are two
// letters.
func TestParseOFX_CharsetHeaderWinsOverValidUTF8(t *testing.T) {
	input := "OFXHEADER:100\nENCODING:USASCII\nCHARSET:1252\n\n<OFX><STMTTRN><DTPOSTED>20240215<TRNAMT>-1.00<NAME>Caf\xc3\xa9</STMTTRN></OFX>"
	result := parseOFXNoPanic(t, input)
	if len(result.Records) != 1 || result.Records[0].Payee != "CafÃ©" {
		t.Fatalf("records = %+v, want one with payee %q", result.Records, "CafÃ©")
	}
}

// TestParseCSV_UTF8BOM parses a CSV file that starts with a UTF-8 byte order
// mark, as Excel writes it. Before, the BOM was part of the first header
// name, so the parse refused the file: "CSV missing required column: Date"
// (the BOM part of MED-16).
func TestParseCSV_UTF8BOM(t *testing.T) {
	input := "\xef\xbb\xbfDate,Payee,Category,Amount\r\n2024-03-01,Café,Dining,-4.50\r\n"
	result, err := ParseCSV(strings.NewReader(input))
	if err != nil {
		t.Fatalf("ParseCSV() error = %v", err)
	}
	if result.HasErrors() || len(result.Records) != 1 {
		t.Fatalf("ParseCSV() = %d records, errors %v; want 1 record", len(result.Records), result.Errors)
	}
	rec := result.Records[0]
	if rec.Payee != "Café" || rec.Category != "Dining" || !rec.Amount.Equal(types.MustNewMoney("-4.50")) {
		t.Errorf("record = %+v", rec)
	}
}

// TestParsePriceCSV_Encoding parses a price CSV file with a UTF-8 byte order
// mark, and one in Windows-1252 with an accented letter in a column that the
// parse does not read and in the ticker: both must parse, and the ticker
// must be UTF-8. Before, the BOM made the parse refuse the file (no Date
// column), and the byte 0xC9 stayed in the ticker.
func TestParsePriceCSV_Encoding(t *testing.T) {
	for name, input := range map[string]string{
		"BOM":          "\xef\xbb\xbfDate,Ticker,Price\n2024-03-01,cafÉ,12.34\n",
		"Windows-1252": "Date,Ticker,Name,Price\n2024-03-01,caf\xc9,Soci\xe9t\xe9 G\xe9n\xe9rale,12.34\n",
	} {
		t.Run(name, func(t *testing.T) {
			result, err := ParsePriceCSV(strings.NewReader(input))
			if err != nil {
				t.Fatalf("ParsePriceCSV() error = %v", err)
			}
			if result.HasErrors() || len(result.Records) != 1 {
				t.Fatalf("ParsePriceCSV() = %d records, errors %v; want 1 record", len(result.Records), result.Errors)
			}
			if got := result.Records[0].Ticker; got != "CAFÉ" {
				t.Errorf("ticker = %q, want %q", got, "CAFÉ")
			}
		})
	}
}

// TestParsers_ReadErrorIsReturned gives each parser a reader that fails after
// part of a file: each must return an error that wraps the reader's error,
// and no records.
func TestParsers_ReadErrorIsReturned(t *testing.T) {
	errDisk := errors.New("input/output error")
	parsers := map[string]struct {
		start string
		parse func(io.Reader) (any, error)
	}{
		"CSV":       {"Date,Amount\n2024-01-01,1.00\n", func(r io.Reader) (any, error) { return ParseCSV(r) }},
		"QIF":       {"!Type:Bank\nD01/01/2024\nT1.00\n^\n", func(r io.Reader) (any, error) { return ParseQIF(r) }},
		"OFX":       {"<OFX><STMTTRN><DTPOSTED>20240101<TRNAMT>1.00</STMTTRN>", func(r io.Reader) (any, error) { return ParseOFX(r) }},
		"price CSV": {"Date,Ticker,Price\n2024-01-01,ABC,1.00\n", func(r io.Reader) (any, error) { return ParsePriceCSV(r) }},
	}
	for name, p := range parsers {
		t.Run(name, func(t *testing.T) {
			r := io.MultiReader(strings.NewReader(p.start), iotest.ErrReader(errDisk))
			got, err := p.parse(r)
			if !errors.Is(err, errDisk) {
				t.Fatalf("error = %v, want one that wraps %v", err, errDisk)
			}
			if !reflect.ValueOf(got).IsNil() {
				t.Errorf("result = %+v, want nil", got)
			}
		})
	}
}
