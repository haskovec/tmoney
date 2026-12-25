package imexport_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/payee"
)

// TestImport_TooLongPayeeRefusesItsRowOnly: a row whose new payee has too long
// a name is refused with an error that names the row and the reason, and
// writes nothing. The other rows go in, and a blank payee is no payee.
func TestImport_TooLongPayeeRefusesItsRowOnly(t *testing.T) {
	long := strings.Repeat("x", payee.MaxNameLength+1)
	e := newImportEnv(t)
	csv := "Date,Payee,Amount\n" +
		"2024-02-01,Fourth Coffee,-4.50\n" +
		"2024-02-02," + long + ",-5.50\n" +
		"2024-02-03, Fourth Coffee ,-6.50\n" +
		"2024-02-04,   ,-7.50\n"
	before := dumpTables(t, e.db)
	result, err := e.importer.Preview(strings.NewReader(csv), imexport.FormatCSV, e.acct.ID, imexport.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after := dumpTables(t, e.db); after != before {
		t.Fatal("the preview changed the file")
	}
	if got := result.NewPayees(); !slices.Equal(got, []string{"Fourth Coffee"}) {
		t.Errorf("NewPayees = %q, want only Fourth Coffee", got)
	}
	if err := e.importer.Execute(result, e.acct.ID); !isRowsFailed(err, 1) {
		t.Fatalf("Execute: %v, want 1 row refused", err)
	}
	want := "row 3: failed to create transaction: invalid payee: name: must be at most 255 characters"
	if result.Created != 3 || !slices.Equal(result.Errors, []string{want}) {
		t.Errorf("Created = %d, Errors = %q; want 3 and %q", result.Created, result.Errors, want)
	}
	if got := e.payeeNames(t); !slices.Equal(got, []string{"Fourth Coffee"}) {
		t.Errorf("payees = %q, want only Fourth Coffee", got)
	}
	rows, err := e.svc.Transaction.ListByAccount(e.acct.ID)
	if err != nil {
		t.Fatal(err)
	}
	withPayee := 0
	for _, r := range rows {
		if r.HasPayee() {
			withPayee++
		}
	}
	if len(rows) != 3 || withPayee != 2 {
		t.Errorf("%d rows, %d with a payee; want 3 and 2", len(rows), withPayee)
	}
}

// TestParseOFX_LongMemoIsNotThePayee: with no NAME, the MEMO is the payee,
// but not when it is too long for a payee name: the row would be refused.
func TestParseOFX_LongMemoIsNotThePayee(t *testing.T) {
	for _, n := range []int{payee.MaxNameLength, payee.MaxNameLength + 1} {
		memo := strings.Repeat("é", n)
		ofx := fmt.Sprintf("<OFX><STMTTRN><DTPOSTED>20240201<TRNAMT>-5.00<FITID>1<MEMO>%s</STMTTRN></OFX>", memo)
		result, err := imexport.ParseOFX(strings.NewReader(ofx))
		if err != nil || len(result.Records) != 1 {
			t.Fatalf("ParseOFX: %v, %+v", err, result)
		}
		wantPayee, wantMemo := memo, ""
		if n > payee.MaxNameLength {
			wantPayee, wantMemo = "", memo
		}
		if r := result.Records[0]; r.Payee != wantPayee || r.Memo != wantMemo {
			t.Errorf("memo of %d characters: payee has %d bytes and memo %d", n, len(r.Payee), len(r.Memo))
		}
	}
}
