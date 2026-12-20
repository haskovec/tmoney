package imexport

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf8"
)

// utf8BOM is the byte order mark that some programs (Excel, Notepad) write
// at the start of a UTF-8 file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// readImportText reads all of r, an import file (CSV, QIF, OFX or price
// CSV), and gives its text as UTF-8 (decodeImportText).
func readImportText(r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	return decodeImportText(data), nil
}

// decodeImportText gives the text of an import file as UTF-8. A UTF-8 byte
// order mark at the start is removed. Text that is valid UTF-8 is UTF-8, and
// any other text is decoded as Windows-1252: a file that Excel or Quicken
// saved on Windows has a byte from 0x80 to 0xFF for each accented letter, and
// DuckDB refuses text that is not UTF-8. The result is always valid UTF-8.
//
// A character set that the file declares (the CHARSET of an OFX header, the
// encoding of an XML declaration) is not read: banks often write UTF-8 under
// CHARSET:1252, and Windows-1252 text that is also valid UTF-8 with bytes
// from 0x80 to 0xFF (such as a literal "Ã©") almost never occurs.
func decodeImportText(data []byte) string {
	data = bytes.TrimPrefix(data, utf8BOM)
	if utf8.Valid(data) {
		return string(data)
	}
	return decodeWindows1252(data)
}

// decodeWindows1252 decodes data as Windows-1252, as WHATWG defines it: each
// byte from 0x00 to 0x7F and from 0xA0 to 0xFF is the code point of the same
// number (ISO-8859-1), and the bytes from 0x80 to 0x9F are the letters of
// windows1252High.
func decodeWindows1252(data []byte) string {
	var b strings.Builder
	b.Grow(len(data) + len(data)/2)
	for _, c := range data {
		switch {
		case c < 0x80:
			b.WriteByte(c)
		case c < 0xA0:
			b.WriteRune(windows1252High[c-0x80])
		default:
			b.WriteRune(rune(c))
		}
	}
	return b.String()
}

// windows1252High gives the code point of each byte from 0x80 to 0x9F in
// Windows-1252. The five bytes that Windows does not define (0x81, 0x8D,
// 0x8F, 0x90 and 0x9D) are the C1 control of the same number, as in WHATWG.
var windows1252High = [32]rune{
	0x20AC, 0x0081, 0x201A, 0x0192, 0x201E, 0x2026, 0x2020, 0x2021, // 0x80-0x87
	0x02C6, 0x2030, 0x0160, 0x2039, 0x0152, 0x008D, 0x017D, 0x008F, // 0x88-0x8F
	0x0090, 0x2018, 0x2019, 0x201C, 0x201D, 0x2022, 0x2013, 0x2014, // 0x90-0x97
	0x02DC, 0x2122, 0x0161, 0x203A, 0x0153, 0x009D, 0x017E, 0x0178, // 0x98-0x9F
}
