package imexport

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
)

// parseQIFText parses text and gives the records, flat, and the errors.
func parseQIFText(t *testing.T, text string) (records, errs []string) {
	t.Helper()
	res, err := ParseQIF(strings.NewReader(text))
	if err != nil {
		t.Fatalf("ParseQIF: %v", err)
	}
	for _, e := range res.Errors {
		errs = append(errs, e.Error())
	}
	return flatRecords(res.Records), errs
}

// TestParseQIF_BadSplitRefusesTheRecord: a split line with a wrong amount, or
// with none, refuses its record, and the error names the line. Before, the
// line came in with the amount 0 (MED-16).
func TestParseQIF_BadSplitRefusesTheRecord(t *testing.T) {
	for name, tt := range map[string]struct{ lines, want string }{
		"a wrong amount":                     {"SFood\n$-4.00\nSRent\n$-6.x0\n", `line 2: the split line at line 6 has an invalid amount "-6.x0"`},
		"no amount":                          {"SFood\n$-10.00\nSRent\nEnote\n", "line 2: the split line at line 6 has no amount"},
		"a second memo with no amount":       {"SFood\n$-10.00\nEa\nEb\n", "line 2: the split line at line 7 has no amount"},
		"a wrong amount with no S before it": {"$abc\n", `line 2: the split line at line 4 has an invalid amount "abc"`},
	} {
		t.Run(name, func(t *testing.T) {
			records, errs := parseQIFText(t, "!Type:Bank\nD01/15/2024\nT-10.00\n"+tt.lines+"^\nD01/16/2024\nT-2.00\n^\n")
			if len(errs) != 1 || !strings.HasPrefix(errs[0], tt.want) {
				t.Errorf("errors = %q, want one that starts with %q", errs, tt.want)
			}
			if len(records) != 1 || !strings.HasPrefix(records[0], "2024-01-16|") {
				t.Errorf("records = %q, want only the good one", records)
			}
		})
	}
}

// TestParseQIF_SplitLinesWithoutS: a split field that the last split line
// already has starts a new line, so no amount is lost. Before, a second $
// replaced the first one (MED-16).
func TestParseQIF_SplitLinesWithoutS(t *testing.T) {
	for name, tt := range map[string]struct{ lines, want string }{
		"a second amount":              {"SFood\n$-30.00\n$-20.00\n", `{"Food" -30.00 "" ""} {"" -20.00 "" ""}`},
		"three amounts":                {"SFood\n$-30.00\n$-15.00\n$-5.00\n", `{"Food" -30.00 "" ""} {"" -15.00 "" ""} {"" -5.00 "" ""}`},
		"an amount before the first S": {"$-20.00\nSFood\n$-30.00\n", `{"" -20.00 "" ""} {"Food" -30.00 "" ""}`},
		"amounts before the first S":   {"$-20.00\n$-10.00\nSFood\n$-20.00\n", `{"" -20.00 "" ""} {"" -10.00 "" ""} {"Food" -20.00 "" ""}`},
		"a second memo and amount":     {"SFood\nEa\n$-30.00\nEb\n$-20.00\n", `{"Food" -30.00 "a" ""} {"" -20.00 "b" ""}`},
		"a memo after its amount":      {"SFood\n$-30.00\nEa\n$-20.00\nEb\n", `{"Food" -30.00 "a" ""} {"" -20.00 "b" ""}`},
	} {
		t.Run(name, func(t *testing.T) {
			records, errs := parseQIFText(t, "!Type:Bank\nD01/15/2024\nT-50.00\n"+tt.lines+"^\n")
			want := `2024-01-15||""|""|-50.00|""||U|"" ` + tt.want
			if len(errs) > 0 || !slices.Equal(records, []string{want}) {
				t.Errorf("records = %q, errors %q\nwant %q", records, errs, want)
			}
		})
	}
}

// TestParseQIF_Sections: only the records of a transaction section are
// transactions. The records of an !Account header, a category list or a
// security list are not, and each transaction gets the account of the last
// header. Before, each list record was an error or a wrong row, and no row
// had its account (MED-16).
func TestParseQIF_Sections(t *testing.T) {
	records, errs := parseQIFText(t, "!Option:AutoSwitch\n"+
		"!Account\nNChecking\nTBank\nDMain account\n^\nNSavings\nTBank\n^\n!Clear:AutoSwitch\n"+
		"!Type:Cat\nNFood\nDMeals\nE\n^\nNSalary\nI\n^\n"+
		"!Type:Security\nNContoso\nSCTSO\nTStock\n^\n"+
		"!Type:Prices\n\"CTSO\",10.00,\"01/02/2024\"\n^\n"+
		"!Account\nNChecking\nTBank\n^\n"+
		"!Type:Bank \nD01/15/2024\nT-1.00\nPShop\n^\nD01/16/2024\nT-2.00\n"+ // no ^ before the next header
		"!Account\nNCard\nTCCard\n^\n!type:ccard\nD01/17/2024\nT-3.00\nL[Checking]\n^\n"+
		"!Account\nNBroker\nTInvst\n^\n!Type:Invst\n"+
		"D01/18/2024\nNBuy\nYContoso\nI10.00\nQ5\nT50.00\n^\n"+
		"D01/19/2024\nNXIn\nT5.00\n^\n"+
		"D01/19/2024\nYContoso\nT6.00\n^\n"+
		"D01/20/2024\nT4.00\nPInterest\n^\n")
	want := []string{
		`2024-01-15|Checking|"Shop"|""|-1.00|""||U|""`,
		`2024-01-16|Checking|""|""|-2.00|""||U|""`,
		`2024-01-17|Card|""|""|-3.00|""||U|"Checking"`,
		`2024-01-20|Broker|"Interest"|""|4.00|""||U|""`,
	}
	if !slices.Equal(records, want) {
		t.Errorf("records\n got %q\nwant %q", records, want)
	}
	if len(errs) != 3 || slices.ContainsFunc(errs, func(e string) bool { return !strings.Contains(e, "investment transaction") }) {
		t.Errorf("errors = %q, want one for each investment action", errs)
	}

	records, errs = parseQIFText(t, "!Type:Bank\nD01/15/2024\nT-1.00\n^\n!Type:Newthing\nD01/16/2024\nT-2.00\n^\n")
	if len(errs) != 1 || !strings.Contains(errs[0], `line 5: unknown section "!Type:Newthing"`) {
		t.Errorf("errors = %q, want one for the unknown section", errs)
	}
	if len(records) != 1 || !strings.HasPrefix(records[0], "2024-01-15|") {
		t.Errorf("records = %q, want only the one before the unknown section", records)
	}
}

// TestWriteQIF_LineBreaks: a line break in a value stays in its field, as a
// space. Before, the rest of the value was a field of its own, so a memo
// could change the amount of its record or end it (MED-16).
func TestWriteQIF_LineBreaks(t *testing.T) {
	const evil = "a\nT-999.00\r\n^\rD01/01/2020"
	const flat = "a T-999.00 ^ D01/01/2020"
	rec := ExportRecord{
		Date: "2024-01-15", Amount: "-10.00", Status: "C",
		Payee: evil, Memo: evil, CheckNumber: evil,
		Splits: []ExportSplit{
			{Category: evil, Amount: "-4.00", Memo: evil},
			{TransferAccount: evil, Amount: "-6.00"},
		},
	}
	var buf bytes.Buffer
	if err := WriteQIF(&buf, []ExportRecord{rec}, "checking"); err != nil {
		t.Fatal(err)
	}
	records, errs := parseQIFText(t, buf.String())
	want := fmt.Sprintf(`2024-01-15||%q|""|-10.00|%q|%s|C|"" {%q -4.00 %q ""} {"" -6.00 "" %q}`, flat, flat, flat, flat, flat, flat)
	if len(errs) > 0 || !slices.Equal(records, []string{want}) {
		t.Errorf("records = %q, errors %q\nwant %q", records, errs, want)
	}
}

// TestExport_QIFAllAccounts: a QIF export of all accounts gives each account
// a section with its own name and type, so each row comes back with its
// account. Before, all rows were in one list with the type of the first
// account (MED-16).
func TestExport_QIFAllAccounts(t *testing.T) {
	checking := makeAccount("Checking", account.TypeChecking)
	empty := makeAccount("Empty", account.TypeCash)
	card := makeAccount("Card", account.TypeCreditCard)
	row := func(a *account.Account, amount string) *transaction.Transaction {
		return transaction.NewTransaction(a.ID, makeDate("2024-01-15"), makeMoney(amount))
	}
	svc := NewExportService(
		&mockAccountProvider{accounts: []*account.Account{checking, empty, card}},
		&mockTransactionProvider{transactions: map[string][]*transaction.Transaction{
			checking.ID.String(): {row(checking, "-1.00"), row(checking, "-2.00")},
			card.ID.String():     {row(card, "-3.00")},
		}},
		&mockSplitProvider{}, &mockPayeeProvider{}, &mockCategoryProvider{},
	)
	var buf bytes.Buffer
	if _, err := svc.Export(t.Context(), &buf, ExportOptions{Format: FormatQIF}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"!Account\nNChecking\nTBank\n^\n!Type:Bank\nD", "!Account\nNCard\nTCCard\n^\n!Type:CCard\nD",
	} {
		if strings.Count(buf.String(), want) != 1 {
			t.Errorf("the export does not have %q once:\n%s", want, buf.String())
		}
	}
	records, errs := parseQIFText(t, buf.String())
	want := []string{
		`2024-01-15|Checking|""|""|-1.00|""||U|""`,
		`2024-01-15|Checking|""|""|-2.00|""||U|""`,
		`2024-01-15|Card|""|""|-3.00|""||U|""`,
	}
	if len(errs) > 0 || !slices.Equal(records, want) {
		t.Errorf("records = %q, errors %q, want %q", records, errs, want)
	}
}

// TestExport_AmountsAreExact: an amount with a part of a cent, and one too
// large for a float, are written as they are on file (MED-16).
func TestExport_AmountsAreExact(t *testing.T) {
	for in, want := range map[string]string{
		"-10": "-10.00", "-0.5": "-0.50", "1.005": "1.005", "-2.0001": "-2.0001",
		"900719925474099.31": "900719925474099.31", "123456789012345.6789": "123456789012345.6789",
	} {
		if got := exportAmount(makeMoney(in)); got != want {
			t.Errorf("exportAmount(%s) = %s, want %s", in, got, want)
		}
	}
}
