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

// TestDecodeImportText gives the rule of the decode: a UTF-8 BOM at the
// start is removed; text that is valid UTF-8 is UTF-8; any other text is
// Windows-1252.
func TestDecodeImportText(t *testing.T) {
	tests := []struct {
		name string
		data string
		want string
	}{
		{"ASCII", "Shop", "Shop"},
		{"empty", "", ""},
		{"UTF-8", "Café “ok”", "Café “ok”"},
		{"Windows-1252", "Caf\xe9 \x80 \x93ok\x94", "Café € “ok”"},
		{"one byte that is not UTF-8 among UTF-8", "Café \xe9", "CafÃ© é"},
		{"BOM, UTF-8", "\xef\xbb\xbfCafé", "Café"},
		{"BOM, then bytes that are not UTF-8", "\xef\xbb\xbfCaf\xe9", "Café"},
		{"BOM only", "\xef\xbb\xbf", ""},
		{"BOM not at the start", "a\xef\xbb\xbfb", "a\ufeffb"},
		{"two BOMs", "\xef\xbb\xbf\xef\xbb\xbfa", "\ufeffa"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := decodeImportText([]byte(tt.data))
			if got != tt.want {
				t.Errorf("decodeImportText(%q) = %q, want %q", tt.data, got, tt.want)
			}
			if !utf8.ValidString(got) {
				t.Errorf("decodeImportText(%q) = %q, which is not UTF-8", tt.data, got)
			}
		})
	}
}

// TestParseOFX_DeclarationDoesNotChooseTheCharset parses OFX files that
// declare a character set, with the name and the memo in UTF-8 and in
// Windows-1252 bytes: each gives "Café Olé" and "€ 5 “tip”". The parse does
// not read the declaration: a valid UTF-8 file is UTF-8 also under
// CHARSET:1252 (banks often write UTF-8 under that header), and a file that
// is not UTF-8 is Windows-1252 also under ENCODING:UTF-8. Before, the parse
// kept the bytes of a Windows-1252 file, and the dry-run failed with "could
// not bind parameter" (DuckDB refuses text that is not UTF-8).
func TestParseOFX_DeclarationDoesNotChooseTheCharset(t *testing.T) {
	sgml := func(header, name, memo string) string {
		return header + "\n\n<OFX><BANKTRANLIST><STMTTRN><DTPOSTED>20240215<TRNAMT>-4.50<FITID>A1<NAME>" + name + "<MEMO>" + memo + "</STMTTRN></BANKTRANLIST></OFX>"
	}
	xml := func(decl, name, memo string) string {
		return decl + "\n<OFX><BANKTRANLIST><STMTTRN><DTPOSTED>20240215</DTPOSTED><TRNAMT>-4.50</TRNAMT><NAME>" + name + "</NAME><MEMO>" + memo + "</MEMO></STMTTRN></BANKTRANLIST></OFX>"
	}
	const (
		utf8Name, utf8Memo = "Café Olé", "€ 5 “tip”"
		cpName, cpMemo     = "Caf\xe9 Ol\xe9", "\x80 5 \x93tip\x94"
		charset1252        = "OFXHEADER:100\nDATA:OFXSGML\nENCODING:USASCII\nCHARSET:1252"
		encodingUTF8       = "OFXHEADER:100\nDATA:OFXSGML\nENCODING:UTF-8\nCHARSET:NONE"
	)
	for name, input := range map[string]string{
		"CHARSET:1252, UTF-8 bytes":             sgml(charset1252, utf8Name, utf8Memo),
		"CHARSET:1252, Windows-1252 bytes":      sgml(charset1252, cpName, cpMemo),
		"ENCODING:UTF-8, Windows-1252 bytes":    sgml(encodingUTF8, cpName, cpMemo),
		"no header, Windows-1252 bytes":         sgml("", cpName, cpMemo),
		"XML windows-1252, UTF-8 bytes":         xml(`<?xml version="1.0" encoding="windows-1252"?>`, utf8Name, utf8Memo),
		"XML windows-1252, Windows-1252 bytes":  xml(`<?xml version="1.0" encoding="windows-1252"?>`, cpName, cpMemo),
		"XML UTF-8, Windows-1252 bytes":         xml(`<?xml version="1.0" encoding="UTF-8"?>`, cpName, cpMemo),
		"BOM and CHARSET:1252, UTF-8 bytes":     "\xef\xbb\xbf" + sgml(charset1252, utf8Name, utf8Memo),
		"BOM and CHARSET:1252, Windows-1252":    "\xef\xbb\xbf" + sgml(charset1252, cpName, cpMemo),
		"XML ISO-8859-1, Windows-1252 bytes":    xml(`<?xml version="1.0" encoding="ISO-8859-1"?>`, cpName, cpMemo),
		"CHARSET:ISO-8859-1, UTF-8 bytes":       sgml("OFXHEADER:100\nCHARSET:ISO-8859-1", utf8Name, utf8Memo),
		"CHARSET:NONE, Windows-1252 bytes":      sgml("OFXHEADER:100\nENCODING:USASCII\nCHARSET:NONE", cpName, cpMemo),
		"XML no encoding, Windows-1252 bytes":   xml(`<?xml version="1.0"?>`, cpName, cpMemo),
		"XML windows-1252 in quotes ', UTF-8":   xml(`<?xml version='1.0' encoding='windows-1252'?>`, utf8Name, utf8Memo),
		"SGML lower case CHARSET 1252, UTF-8":   sgml("ofxheader:100\ncharset:1252", utf8Name, utf8Memo),
		"SGML CHARSET 1252 with CRLF, UTF-8":    strings.ReplaceAll(sgml(charset1252, utf8Name, utf8Memo), "\n", "\r\n"),
		"SGML CHARSET 1252 one line, cp bytes":  strings.ReplaceAll(sgml(charset1252, cpName, cpMemo), "\n\n<OFX>", "\n<OFX>"),
		"XML windows-1252 and OFX PI, UTF-8":    xml("<?xml version=\"1.0\" encoding=\"windows-1252\"?>\n<?OFX OFXHEADER=\"200\" VERSION=\"220\"?>", utf8Name, utf8Memo),
		"XML windows-1252 and OFX PI, cp bytes": xml("<?xml version=\"1.0\" encoding=\"windows-1252\"?>\n<?OFX OFXHEADER=\"200\" VERSION=\"220\"?>", cpName, cpMemo),
	} {
		t.Run(name, func(t *testing.T) {
			result := parseOFXNoPanic(t, input)
			if result.HasErrors() || len(result.Records) != 1 {
				t.Fatalf("ParseOFX() = %d records, errors %v; want 1 record", len(result.Records), result.Errors)
			}
			if got := result.Records[0].Payee; got != utf8Name {
				t.Errorf("payee = %q, want %q", got, utf8Name)
			}
			if got := result.Records[0].Memo; got != utf8Memo {
				t.Errorf("memo = %q, want %q", got, utf8Memo)
			}
		})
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
