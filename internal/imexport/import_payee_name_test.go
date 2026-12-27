package imexport_test

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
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
	result, err := e.importer.Preview(t.Context(), strings.NewReader(csv), imexport.FormatCSV, e.acct.ID, imexport.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if after := dumpTables(t, e.db); after != before {
		t.Fatal("the preview changed the file")
	}
	if got := result.NewPayees(); !slices.Equal(got, []string{"Fourth Coffee"}) {
		t.Errorf("NewPayees = %q, want only Fourth Coffee", got)
	}
	if err := e.importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, 1) {
		t.Fatalf("Execute: %v, want 1 row refused", err)
	}
	want := "row 3: failed to create transaction: invalid payee: name: must be at most 255 characters"
	if result.Created != 3 || !slices.Equal(result.Errors, []string{want}) {
		t.Errorf("Created = %d, Errors = %q; want 3 and %q", result.Created, result.Errors, want)
	}
	if got := e.payeeNames(t); !slices.Equal(got, []string{"Fourth Coffee"}) {
		t.Errorf("payees = %q, want only Fourth Coffee", got)
	}
	rows, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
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

// TestImport_NewPayeesAreThePayeesThatExecuteCreates_Property gives the
// preview random records whose payees have spaces around them, are blank, or
// are near the length limit. NewPayees must list exactly the payees that
// Execute then creates, and Execute refuses only the rows with a name that is
// too long. A blank payee is no payee.
func TestImport_NewPayeesAreThePayeesThatExecuteCreates_Property(t *testing.T) {
	limit := strings.Repeat("x", payee.MaxNameLength)
	tooLong := limit + "x"
	cores := []string{"", "Shop", "Corner Shop", "On File", limit, tooLong}
	spaces := []string{"", " ", "\t", "  "}
	for seed := range uint64(15) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 5))
			e := newImportEnv(t)
			e.createPayee(t, "On File", types.NullableID{})
			records := make([]imexport.ImportRecord, 12)
			refused := 0
			for i := range records {
				core := cores[r.IntN(len(cores))]
				if core == tooLong {
					refused++
				}
				records[i] = imexport.ImportRecord{
					Date:       openDate.AddDays(i),
					Payee:      spaces[r.IntN(len(spaces))] + core + spaces[r.IntN(len(spaces))],
					Amount:     types.MustNewMoney("-5.00"),
					SourceLine: i + 2,
				}
			}
			before := e.payeeNames(t)
			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{})
			if err != nil {
				t.Fatal(err)
			}
			want := append(before, result.NewPayees()...)
			slices.Sort(want)
			if err := e.importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, refused) {
				t.Fatalf("Execute: %v (%q), want %d rows refused", err, result.Errors, refused)
			}
			if got := e.payeeNames(t); !slices.Equal(got, want) {
				t.Errorf("payees after the import = %q, want those of the preview %q", got, want)
			}
		})
	}
}

// TestImport_BlankPayeeMatchesARowWithNoPayee: a payee of only spaces is no
// payee for the duplicate check too.
func TestImport_BlankPayeeMatchesARowWithNoPayee(t *testing.T) {
	e := newImportEnv(t)
	if err := e.svc.Transaction.Create(t.Context(), transaction.NewTransaction(e.acct.ID, openDate, types.MustNewMoney("-5.00"))); err != nil {
		t.Fatal(err)
	}
	records := []imexport.ImportRecord{{Date: openDate, Payee: "  ", Amount: types.MustNewMoney("-5.00")}}
	result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
		imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingSkip})
	if err != nil {
		t.Fatal(err)
	}
	if got := result.SkipCount(); got != 1 {
		t.Errorf("skipped %d rows, want the row as a duplicate", got)
	}
}
