package imexport

import (
	"bytes"
	"io"
	"strings"
	"unicode/utf8"
)

// importEncoding is the character set that an import file declares for its
// text.
type importEncoding int

const (
	// encodingUndeclared: the file declares no character set, or one that
	// the import does not know.
	encodingUndeclared importEncoding = iota
	// encodingUTF8: the file declares UTF-8.
	encodingUTF8
	// encodingWindows1252: the file declares Windows-1252 or ISO-8859-1.
	encodingWindows1252
)

// utf8BOM is the byte order mark that some programs (Excel, Notepad) write
// at the start of a UTF-8 file.
var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// readImportText reads all of r, a file that declares no character set (a
// CSV or QIF file), and gives its text as UTF-8 (decodeImportText).
func readImportText(r io.Reader) (string, error) {
	data, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	return decodeImportText(data, encodingUndeclared), nil
}

// decodeImportText gives the text of an import file as UTF-8. A UTF-8 byte
// order mark at the start is removed, and it declares UTF-8. A file that
// declares Windows-1252 is decoded as Windows-1252. Any other file is UTF-8
// when its bytes are valid UTF-8, and Windows-1252 when they are not: a file
// that Excel or Quicken saved on Windows has a byte from 0x80 to 0xFF for each
// accented letter, and DuckDB refuses text that is not UTF-8. The result is
// always valid UTF-8.
func decodeImportText(data []byte, declared importEncoding) string {
	if rest, ok := bytes.CutPrefix(data, utf8BOM); ok {
		data, declared = rest, encodingUTF8
	}
	if declared == encodingWindows1252 || !utf8.Valid(data) {
		return decodeWindows1252(data)
	}
	return string(data)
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

// charsetEncoding gives the encoding that a character set name declares:
// UTF-8, Windows-1252 (OFX writes "1252"), or ISO-8859-1 by one of its names,
// which is decoded as Windows-1252, as WHATWG does (each printable
// ISO-8859-1 letter has the same byte in Windows-1252). Each other name
// ("NONE", "US-ASCII", a name the import does not know) is undeclared.
func charsetEncoding(name string) importEncoding {
	switch strings.ToUpper(strings.TrimSpace(name)) {
	case "UTF-8", "UTF8":
		return encodingUTF8
	case "1252", "WINDOWS-1252", "CP1252", "X-CP1252",
		"ISO-8859-1", "ISO8859-1", "ISO88591", "ISO_8859-1", "ISO_8859-1:1987", "8859-1",
		"LATIN1", "LATIN-1", "L1", "CP819", "IBM819", "CSISOLATIN1", "ISO-IR-100":
		return encodingWindows1252
	}
	return encodingUndeclared
}

// ofxDeclaredEncoding gives the encoding that an OFX file declares. An OFX
// 2.x file (XML) declares it in the encoding of its XML declaration
// (<?xml version="1.0" encoding="windows-1252"?>). An OFX 1.x file (SGML)
// declares it in the header lines before its first tag: ENCODING:UTF-8
// declares UTF-8 (the OFX specification then has CHARSET:NONE), and with
// ENCODING:USASCII, CHARSET names the character set (1252, ISO-8859-1 or
// NONE).
func ofxDeclaredEncoding(data []byte) importEncoding {
	data = bytes.TrimPrefix(data, utf8BOM)
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) >= 5 && strings.EqualFold(string(trimmed[:5]), "<?xml") {
		before, _, ok := bytes.Cut(trimmed, []byte("?>"))
		if !ok {
			return encodingUndeclared
		}
		return charsetEncoding(xmlDeclarationEncoding(string(before)))
	}

	header := data
	if i := bytes.IndexByte(data, '<'); i != -1 {
		header = data[:i]
	}
	charset := encodingUndeclared
	for line := range strings.Lines(string(header)) {
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		switch strings.ToUpper(strings.TrimSpace(key)) {
		case "ENCODING":
			if charsetEncoding(value) == encodingUTF8 {
				return encodingUTF8
			}
		case "CHARSET":
			charset = charsetEncoding(value)
		}
	}
	return charset
}

// xmlDeclarationEncoding gives the value of the encoding attribute of an
// XML declaration (the text from "<?xml" to the "?>"), or "" when it has
// none.
func xmlDeclarationEncoding(decl string) string {
	i := strings.Index(strings.ToLower(decl), "encoding")
	if i == -1 {
		return ""
	}
	rest := strings.TrimLeft(decl[i+len("encoding"):], " \t\r\n")
	rest, ok := strings.CutPrefix(rest, "=")
	if !ok {
		return ""
	}
	rest = strings.TrimLeft(rest, " \t\r\n")
	if rest == "" || (rest[0] != '"' && rest[0] != '\'') {
		return ""
	}
	value, _, ok := strings.Cut(rest[1:], rest[:1])
	if !ok {
		return ""
	}
	return value
}
