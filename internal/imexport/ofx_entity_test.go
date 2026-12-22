package imexport

import (
	"strings"
	"testing"
)

// TestParseOFX_Entities: the entities in the text of a value are read once,
// and any other "&" stays. Before, a payee came in as "AT&amp;T" (MED-16). The
// FITID is a key and stays as the file writes it.
func TestParseOFX_Entities(t *testing.T) {
	for in, want := range map[string]string{
		"AT&amp;T":                  "AT&T",
		"A &lt;B&gt; &quot;C&quot;": `A <B> "C"`,
		"Fourth&apos;s":             "Fourth's",
		"Caf&#233; Ol&#xE9;":        "Café Olé",
		"&amp;lt;":                  "&lt;",
		"AT&T &copy &unknown; & x":  "AT&T &copy &unknown; & x",
		"A&nbsp;B&#10;C&#13;":       "A B C",
		"&#xD800;&#9999999;":        "&#xD800;&#9999999;",
	} {
		ofx := "<STMTTRN><DTPOSTED>20240115<TRNAMT>-1.00<FITID>F&amp;1<NAME>" + in + "<MEMO>" + in + "<CHECKNUM>" + in + "</STMTTRN>"
		res, err := ParseOFX(strings.NewReader(ofx))
		if err != nil || len(res.Records) != 1 {
			t.Fatalf("%q: ParseOFX = %+v, %v", in, res, err)
		}
		rec := res.Records[0]
		if rec.Payee != want || rec.Memo != want || rec.CheckNumber != want {
			t.Errorf("%q: payee %q, memo %q, check number %q; want %q", in, rec.Payee, rec.Memo, rec.CheckNumber, want)
		}
		if rec.BankReferenceID != "F&amp;1" {
			t.Errorf("FITID = %q, want it as the file writes it", rec.BankReferenceID)
		}
	}
}
