package imexport

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// centsMoney gives the Money of c cents.
func centsMoney(c int64) types.Money {
	sign := ""
	if c < 0 {
		sign, c = "-", -c
	}
	return types.MustNewMoney(fmt.Sprintf("%s%d.%02d", sign, c/100, c%100))
}

// randomCents gives a random amount of cents that is not 0.
func randomCents(rng *rand.Rand) int64 {
	c := int64(1 + rng.IntN(50000))
	if rng.IntN(3) > 0 {
		c = -c
	}
	return c
}

// flatRecord gives the fields of an import record as text, to compare
// records: amounts to two places, and the splits in order.
func flatRecord(r ImportRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s|%s|%q|%q|%s|%q|%s|%s|%q",
		r.Date, r.Account, r.Payee, r.Category, r.Amount.Decimal().StringFixed(2),
		r.Memo, r.CheckNumber, r.Status, r.TransferAccount)
	for _, s := range r.Splits {
		fmt.Fprintf(&b, " {%q %s %q %q}", s.Category, s.Amount.Decimal().StringFixed(2), s.Memo, s.TransferAccount)
	}
	return b.String()
}

func flatRecords(records []ImportRecord) []string {
	out := make([]string, len(records))
	for i, r := range records {
		out[i] = flatRecord(r)
	}
	return out
}

// roundTripShapes counts the shapes of the random ledgers of
// TestExportImportRoundTrip_Property, so that each must come up.
type roundTripShapes struct {
	oneLineSplit, transferLine, categorizedTransferLine int
	splitThenSameKeyRow, unmarkedRowsThatSum, voided    int
}

// TestExportImportRoundTrip_Property exports random ledgers with the
// ExportService and parses the export back. The parse of the CSV export of
// all accounts must give each live transaction once, in order, with its
// fields and its split lines: their categories, amounts, memos and transfer
// accounts. The QIF export of each account must give the same, less what QIF
// cannot hold (the account name, and the category of a transfer or of a
// transfer line, where the [Account] marker wins).
//
// The ledgers have the shapes that broke the round trip before HIGH-31: a
// split with a transfer line that has no category (a paycheck line to a
// brokerage account), which the export wrote with no category and no
// account, so the import did not fold the split and counted its lines twice;
// a categorized transfer line, whose account the export lost; a one-line
// split; a split followed by a row with the same date, account and payee
// (the parse did not fold the split, and imported its lines as rows beside
// the parent); and a row with no category followed by rows of the same date,
// account and payee whose amounts sum to it, which are not a split. Dates
// come from three days and payees from a few names, so rows of one key are
// often next to each other.
func TestExportImportRoundTrip_Property(t *testing.T) {
	var seen roundTripShapes
	for c := range 150 {
		rng := rand.New(rand.NewPCG(uint64(c), 31))
		svc, accounts, model := randomRoundTripLedger(rng, &seen)

		var buf bytes.Buffer
		if _, err := svc.Export(t.Context(), &buf, ExportOptions{Format: FormatCSV}); err != nil {
			if len(model.csv) == 0 {
				continue // no live transaction: the export refuses
			}
			t.Fatalf("case %d: CSV export: %v", c, err)
		}
		exported := buf.String()
		parsed, err := ParseCSV(strings.NewReader(exported))
		if err != nil {
			t.Fatalf("case %d: ParseCSV: %v", c, err)
		}
		if len(parsed.Errors) > 0 {
			t.Fatalf("case %d: ParseCSV errors %v\n%s", c, parsed.Errors, exported)
		}
		if got, want := flatRecords(parsed.Records), flatRecords(model.csv); !slices.Equal(got, want) {
			t.Fatalf("case %d: CSV round trip\n got  %q\n want %q\nfile:\n%s", c, got, want, exported)
		}

		for _, acct := range accounts {
			want := model.qif[acct.ID.String()]
			buf.Reset()
			id := acct.ID
			if _, err := svc.Export(t.Context(), &buf, ExportOptions{Format: FormatQIF, AccountID: &id}); err != nil {
				if len(want) == 0 {
					continue
				}
				t.Fatalf("case %d: QIF export of %s: %v", c, acct.Name, err)
			}
			parsed, err := ParseQIF(&buf)
			if err != nil {
				t.Fatalf("case %d: ParseQIF of %s: %v", c, acct.Name, err)
			}
			if len(parsed.Errors) > 0 {
				t.Fatalf("case %d: ParseQIF errors of %s: %v", c, acct.Name, parsed.Errors)
			}
			if got, want := flatRecords(parsed.Records), flatRecords(want); !slices.Equal(got, want) {
				t.Fatalf("case %d: QIF round trip of %s\n got  %q\n want %q", c, acct.Name, got, want)
			}
		}
	}
	if seen.oneLineSplit == 0 || seen.transferLine == 0 || seen.categorizedTransferLine == 0 ||
		seen.splitThenSameKeyRow == 0 || seen.unmarkedRowsThatSum == 0 || seen.voided == 0 {
		t.Fatalf("each shape must come up: %+v", seen)
	}
}

// roundTripModel is what the parse of the exports must give: the records of
// the CSV export of all accounts, and of the QIF export of each account (by
// account ID).
type roundTripModel struct {
	csv []ImportRecord
	qif map[string][]ImportRecord
}

// randomRoundTripLedger gives an ExportService over a random ledger, its
// accounts, and the model of the records that its exports give back.
func randomRoundTripLedger(rng *rand.Rand, seen *roundTripShapes) (*ExportService, []*account.Account, roundTripModel) {
	accounts := []*account.Account{
		makeAccount("Checking", account.TypeChecking),
		makeAccount("Savings, Joint", account.TypeSavings),
		makeAccount("Brokerage", account.TypeInvestment),
	}
	food := category.NewCategory("Food", category.TypeExpense)
	groceries := category.NewSubcategory("Groceries", food.ID, category.TypeExpense)
	salary := category.NewCategory("Salary", category.TypeIncome)
	gifts := category.NewCategory(`Gifts, "Cards"`, category.TypeExpense)
	cats := []*category.Category{food, groceries, salary, gifts}
	catPath := map[types.ID]string{food.ID: "Food", groceries.ID: "Food:Groceries", salary.ID: "Salary", gifts.ID: `Gifts, "Cards"`}
	payees := []*payee.Payee{payee.NewPayee("Shop"), payee.NewPayee("Employer"), payee.NewPayee(`Diner "24", Main St`)}
	memos := []string{"", "", "weekly", "a, b", `say "hi"`}

	catMap := make(map[string]*category.Category)
	for _, cat := range cats {
		catMap[cat.ID.String()] = cat
	}
	payeeMap := make(map[string]*payee.Payee)
	for _, p := range payees {
		payeeMap[p.ID.String()] = p
	}
	txns := make(map[string][]*transaction.Transaction)
	splits := make(map[string][]*transaction.Split)
	model := roundTripModel{qif: make(map[string][]ImportRecord)}

	otherAccount := func(acct *account.Account) *account.Account {
		for {
			if other := accounts[rng.IntN(len(accounts))]; other != acct {
				return other
			}
		}
	}
	statuses := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared, transaction.StatusReconciled}

	for _, acct := range accounts {
		// add puts a transaction on the ledger, and its records on the models.
		add := func(txn *transaction.Transaction, lines []*transaction.Split) {
			txns[acct.ID.String()] = append(txns[acct.ID.String()], txn)
			if len(lines) > 0 {
				splits[txn.ID.String()] = lines
			}
			if txn.IsVoid() {
				return
			}
			rec := ImportRecord{
				Date:   txn.Date,
				Amount: txn.Amount,
				Status: txn.Status.Code(),
			}
			if txn.HasPayee() {
				rec.Payee = payeeMap[txn.PayeeID.ID.String()].Name
			}
			if txn.Memo.Valid {
				rec.Memo = txn.Memo.String
			}
			if txn.CheckNumber.Valid {
				rec.CheckNumber = txn.CheckNumber.String
			}
			if txn.HasCategory() {
				rec.Category = catPath[txn.CategoryID.ID]
			}
			if txn.IsTransfer() {
				for _, a := range accounts {
					if a.ID == txn.TransferAccountID.ID {
						rec.TransferAccount = a.Name
					}
				}
			}
			qifRec := rec
			for _, line := range lines {
				split := ImportSplit{Amount: line.Amount}
				if line.NullableCategoryID().Valid {
					split.Category = catPath[line.CategoryID]
				}
				if line.Memo.Valid {
					split.Memo = line.Memo.String
				}
				if line.TransferAccountID.Valid {
					for _, a := range accounts {
						if a.ID == line.TransferAccountID.ID {
							split.TransferAccount = a.Name
						}
					}
				}
				rec.Splits = append(rec.Splits, split)
				qifSplit := split
				if qifSplit.TransferAccount != "" {
					qifSplit.Category = "" // the [Account] marker wins
				}
				qifRec.Splits = append(qifRec.Splits, qifSplit)
			}
			if qifRec.TransferAccount != "" {
				qifRec.Category = "" // the [Account] marker wins
			}
			rec.Account = acct.Name
			model.csv = append(model.csv, rec)
			model.qif[acct.ID.String()] = append(model.qif[acct.ID.String()], qifRec)
		}

		newTxn := func(date types.Date, p *payee.Payee, cents int64) *transaction.Transaction {
			txn := transaction.NewTransaction(acct.ID, date, centsMoney(cents))
			if p != nil {
				txn.SetPayee(p.ID)
			}
			if memo := memos[rng.IntN(len(memos))]; memo != "" {
				txn.SetMemo(memo)
			}
			if rng.IntN(6) == 0 {
				txn.SetCheckNumber(fmt.Sprint(1000 + rng.IntN(9000)))
			}
			txn.SetStatus(statuses[rng.IntN(len(statuses))])
			return txn
		}
		randomPayee := func() *payee.Payee {
			if rng.IntN(5) == 0 {
				return nil
			}
			return payees[rng.IntN(len(payees))]
		}
		randomCat := func() *category.Category { return cats[rng.IntN(len(cats))] }
		// splitTxn gives a split transaction of n lines, of each kind.
		splitTxn := func(date types.Date, p *payee.Payee, n int) (*transaction.Transaction, []*transaction.Split) {
			txn := newTxn(date, p, 1)
			var total int64
			var lines []*transaction.Split
			for range n {
				cents := randomCents(rng)
				total += cents
				var line *transaction.Split
				switch rng.IntN(5) {
				case 0: // a transfer line with no category
					line = transaction.NewSplit(txn.ID, types.ID{}, centsMoney(cents))
					line.TransferAccountID = types.NullableID{ID: otherAccount(acct).ID, Valid: true}
					line.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
					seen.transferLine++
				case 1: // a categorized transfer line
					line = transaction.NewSplit(txn.ID, randomCat().ID, centsMoney(cents))
					line.TransferAccountID = types.NullableID{ID: otherAccount(acct).ID, Valid: true}
					line.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
					seen.categorizedTransferLine++
				default:
					line = transaction.NewSplit(txn.ID, randomCat().ID, centsMoney(cents))
				}
				if memo := memos[rng.IntN(len(memos))]; memo != "" {
					line.SetMemo(memo)
				}
				lines = append(lines, line)
			}
			txn.Amount = centsMoney(total)
			if n == 1 {
				seen.oneLineSplit++
			}
			return txn, lines
		}

		days := []types.Date{makeDate("2024-03-01"), makeDate("2024-03-02"), makeDate("2024-03-03")}
		for range rng.IntN(10) {
			date := days[rng.IntN(len(days))]
			p := randomPayee()
			switch rng.IntN(8) {
			case 0: // a plain row with a category
				txn := newTxn(date, p, randomCents(rng))
				txn.SetCategory(randomCat().ID)
				add(txn, nil)
			case 1: // a plain row with no category
				add(newTxn(date, p, randomCents(rng)), nil)
			case 2: // a transfer, with or without a category
				txn := newTxn(date, p, randomCents(rng))
				txn.SetTransfer(types.NewID(), otherAccount(acct).ID)
				if rng.IntN(2) == 0 {
					txn.SetCategory(randomCat().ID)
				}
				add(txn, nil)
			case 3, 4: // a split
				add(splitTxn(date, p, 1+rng.IntN(4)))
			case 5: // a split, then a row with its date, account and payee
				add(splitTxn(date, p, 1+rng.IntN(3)))
				txn := newTxn(date, p, randomCents(rng))
				txn.SetCategory(randomCat().ID)
				add(txn, nil)
				seen.splitThenSameKeyRow++
			case 6: // a row with no category, then rows of its key that sum to it
				a, b := randomCents(rng), randomCents(rng)
				add(newTxn(date, p, a+b), nil)
				for _, cents := range []int64{a, b} {
					txn := newTxn(date, p, cents)
					txn.SetCategory(randomCat().ID)
					add(txn, nil)
				}
				seen.unmarkedRowsThatSum++
			case 7: // a void row, which the export leaves out
				txn := newTxn(date, p, randomCents(rng))
				txn.SetStatus(transaction.StatusVoid)
				add(txn, nil)
				seen.voided++
			}
		}
	}

	svc := NewExportService(
		&mockAccountProvider{accounts: accounts},
		&mockTransactionProvider{transactions: txns},
		&mockSplitProvider{splits: splits},
		&mockPayeeProvider{payees: payeeMap},
		// A line with no category has no category to read.
		&failingCategories{&mockCategoryProvider{categories: catMap}, types.ID{}},
	)
	return svc, accounts, model
}

// shapeItem is one transaction of a file in the shape of the export before
// HIGH-31: a row, or a split as a parent row with no category and one row per
// line with a category.
type shapeItem struct {
	rec   ImportRecord
	lines []ImportRecord
}

// rows gives the rows of the item, in order.
func (it shapeItem) rows() []ImportRecord {
	return append([]ImportRecord{it.rec}, it.lines...)
}

// shapeAmbiguous tells whether a file of items is one that no rule can read
// right without a Split column: a row with no category whose run (the next
// rows with a category and its date, account and payee) has a start of two
// or more rows, longer than its own lines, that sums to its amount. Such a
// start folds into the row, as a split of its lines would.
func shapeAmbiguous(items []shapeItem) bool {
	var rows []ImportRecord
	var owned []int // owned[i]: the number of split lines of row i
	for _, it := range items {
		rows = append(rows, it.rows()...)
		owned = append(owned, len(it.lines))
		for range it.lines {
			owned = append(owned, -1)
		}
	}
	for i, r := range rows {
		if r.Category != "" {
			continue
		}
		sum := types.ZeroMoney
		for k, j := 1, i+1; j < len(rows) && isSplitContinuation(r, rows[j]); k, j = k+1, j+1 {
			sum = sum.Add(rows[j].Amount)
			if k >= 2 && k > owned[i] && sum.Equal(r.Amount) {
				return true
			}
		}
	}
	return false
}

// TestParseCSV_ShapeFolding_Property parses random files with no Split
// column, in the shape that the export wrote before HIGH-31, and checks that
// the parse gives each transaction once: a split as one record with its
// lines, and each other row as a record. The files have splits followed by
// rows with the same date, account and payee (before HIGH-31 the whole run
// had to sum to the parent, so such a split did not fold, and its lines came
// in beside the parent, which counted their amounts twice), and rows with no
// category followed by rows of their key. A file that no rule can read right
// (see shapeAmbiguous) is left out; most files must be in.
func TestParseCSV_ShapeFolding_Property(t *testing.T) {
	header := "Date,Account,Payee,Category,Amount,Memo,Check Number,Status,Transfer Account\n"
	days := []string{"2024-04-01", "2024-04-02"}
	payees := []string{"Shop", "Market"}
	cats := []string{"Food", "Home", "Food:Groceries"}
	tested, ambiguous, splitThenRow := 0, 0, 0
	for c := range 400 {
		rng := rand.New(rand.NewPCG(uint64(c), 3131))
		var items []shapeItem
		for range 1 + rng.IntN(8) {
			rec := ImportRecord{
				Date:    makeDate(days[rng.IntN(len(days))]),
				Account: "Checking",
				Payee:   payees[rng.IntN(len(payees))],
				Status:  "U",
			}
			switch rng.IntN(3) {
			case 0: // a split of two to four lines
				var total int64
				var lines []ImportRecord
				for range 2 + rng.IntN(3) {
					cents := randomCents(rng)
					total += cents
					line := rec
					line.Category = cats[rng.IntN(len(cats))]
					line.Amount = centsMoney(cents)
					lines = append(lines, line)
				}
				rec.Amount = centsMoney(total)
				items = append(items, shapeItem{rec: rec, lines: lines})
			case 1: // a row with a category
				rec.Category = cats[rng.IntN(len(cats))]
				rec.Amount = centsMoney(randomCents(rng))
				items = append(items, shapeItem{rec: rec})
			case 2: // a row with no category
				rec.Amount = centsMoney(randomCents(rng))
				items = append(items, shapeItem{rec: rec})
			}
		}
		if shapeAmbiguous(items) {
			ambiguous++
			continue
		}
		tested++

		var file strings.Builder
		file.WriteString(header)
		w := csv.NewWriter(&file)
		var want []ImportRecord
		for i, it := range items {
			for _, r := range it.rows() {
				_ = w.Write([]string{r.Date.String(), r.Account, r.Payee, r.Category, r.Amount.Decimal().StringFixed(2), "", "", r.Status, ""})
			}
			rec := it.rec
			for _, line := range it.lines {
				rec.Splits = append(rec.Splits, ImportSplit{Category: line.Category, Amount: line.Amount})
			}
			want = append(want, rec)
			if len(it.lines) > 0 && i+1 < len(items) && items[i+1].rec.Category != "" && isSplitContinuation(it.rec, items[i+1].rec) {
				splitThenRow++
			}
		}
		w.Flush()

		parsed, err := ParseCSV(strings.NewReader(file.String()))
		if err != nil {
			t.Fatalf("case %d: ParseCSV: %v", c, err)
		}
		if got, want := flatRecords(parsed.Records), flatRecords(want); !slices.Equal(got, want) {
			t.Fatalf("case %d:\n got  %q\n want %q\nfile:\n%s", c, got, want, file.String())
		}
	}
	if ambiguous*10 > tested || splitThenRow < 20 {
		t.Fatalf("tested %d files, left out %d ambiguous ones, and %d splits were followed by a row of their key",
			tested, ambiguous, splitThenRow)
	}
}

// TestParseCSV_ShapeFolding_SplitThenRowOfItsKey is the defect of HIGH-31 in
// a file with no Split column: a split of -100.00 (-60.00 and -40.00)
// followed by a second purchase of -25.00 in the same shop on the same day.
// The parse gave four records that sum to -225.00; it must give the split
// and the purchase. When more than one start of the run sums to the parent,
// the longest one folds: with the run as one split, as the parse read it
// before.
func TestParseCSV_ShapeFolding_SplitThenRowOfItsKey(t *testing.T) {
	header := "Date,Account,Payee,Category,Amount\n"
	cases := []struct {
		name string
		rows string
		want []string
	}{
		{
			name: "split then a row of its key",
			rows: "2024-01-15,Checking,Shop,,-100.00\n" +
				"2024-01-15,Checking,Shop,Food,-60.00\n" +
				"2024-01-15,Checking,Shop,Home,-40.00\n" +
				"2024-01-15,Checking,Shop,Gifts,-25.00\n",
			want: []string{"-100.00 [Food -60.00, Home -40.00]", "-25.00 Gifts"},
		},
		{
			name: "the longest start that sums folds",
			rows: "2024-01-15,Checking,Shop,,-100.00\n" +
				"2024-01-15,Checking,Shop,Food,-60.00\n" +
				"2024-01-15,Checking,Shop,Home,-40.00\n" +
				"2024-01-15,Checking,Shop,Gifts,25.00\n" +
				"2024-01-15,Checking,Shop,Gifts,-25.00\n" +
				"2024-01-15,Checking,Shop,Food,-7.00\n",
			want: []string{"-100.00 [Food -60.00, Home -40.00, Gifts 25.00, Gifts -25.00]", "-7.00 Food"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := ParseCSV(strings.NewReader(header + tc.rows))
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, r := range parsed.Records {
				s := r.Amount.Decimal().StringFixed(2)
				if r.Category != "" {
					s += " " + r.Category
				}
				if r.IsSplit() {
					var lines []string
					for _, l := range r.Splits {
						lines = append(lines, l.Category+" "+l.Amount.Decimal().StringFixed(2))
					}
					s += " [" + strings.Join(lines, ", ") + "]"
				}
				got = append(got, s)
			}
			if !slices.Equal(got, tc.want) {
				t.Fatalf("records = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestParseCSV_SplitColumn checks the rows that a file with a Split column
// folds: S, in any case, marks a line of the last row before it that is not
// marked. A one-line split folds, a transfer line needs no category, and rows
// that are not marked stay rows of their own, also when they have the shape
// of a split.
func TestParseCSV_SplitColumn(t *testing.T) {
	file := "Date,Account,Payee,Category,Amount,Transfer Account,Split\n" +
		"2024-02-01,Checking,Employer,,700.00,,\n" +
		"2024-02-01,Checking,Employer,Salary,1000.00,,S\n" +
		"2024-02-01,Checking,Employer,,-300.00,Brokerage,s\n" +
		"2024-02-02,Checking,Shop,,-20.00,,\n" +
		"2024-02-02,Checking,Shop,Food,-20.00,,S\n" +
		"2024-02-03,Checking,Shop,,-30.00,,\n" +
		"2024-02-03,Checking,Shop,Food,-10.00,,\n" +
		"2024-02-03,Checking,Shop,Home,-20.00,,\n"
	parsed, err := ParseCSV(strings.NewReader(file))
	if err != nil {
		t.Fatal(err)
	}
	if len(parsed.Errors) > 0 {
		t.Fatalf("errors: %v", parsed.Errors)
	}
	var got []string
	for _, r := range parsed.Records {
		s := r.Amount.Decimal().StringFixed(2) + " " + r.Category
		for _, l := range r.Splits {
			s += fmt.Sprintf(" {%s %s %s}", l.Category, l.Amount.Decimal().StringFixed(2), l.TransferAccount)
		}
		got = append(got, s)
	}
	want := []string{
		"700.00  {Salary 1000.00 } { -300.00 Brokerage}",
		"-20.00  {Food -20.00 }",
		"-30.00 ",
		"-10.00 Food",
		"-20.00 Home",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("records = %q, want %q", got, want)
	}
}

// TestParseCSV_SplitColumnFaults: in a file with a Split column, a split
// that fails a check, or that has a row with an error, gives an error and no
// record, and the rows around it import. A parent without some of its lines,
// or lines without their parent, would count an amount twice or not at all.
func TestParseCSV_SplitColumnFaults(t *testing.T) {
	header := "Date,Account,Payee,Category,Amount,Transfer Account,Split\n"
	before := "2024-05-01,Checking,Before,Food,-1.00,,\n" // line 2
	after := "2024-05-09,Checking,After,Food,-9.00,,\n"
	cases := []struct {
		name  string
		rows  string // lines 3 and on
		first bool   // the rows come before the row "Before"
		want  []string
	}{
		{
			name: "lines that do not sum to the parent",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Checking,Shop,Food,-60.00,,S\n" +
				"2024-05-02,Checking,Shop,Home,-30.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-5 is not imported: its lines sum to -90, not to the amount -100 of the parent row"},
		},
		{
			name: "a line with an error",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Checking,Shop,Food,-60.00,,S\n" +
				"2024-05-02,Checking,Shop,Home,abc,,S\n",
			want: []string{
				`line 5: invalid amount "abc"`,
				"line 3: split transaction on lines 3-5 is not imported: its line 5 has an error",
			},
		},
		{
			name: "a split whose only line has an error",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Checking,Shop,Food,abc,,S\n",
			want: []string{
				`line 4: invalid amount "abc"`,
				"line 3: split transaction on lines 3-4 is not imported: its line 4 has an error",
			},
		},
		{
			name: "a parent with an error",
			rows: "2024-13-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Checking,Shop,Food,-60.00,,S\n" +
				"2024-05-02,Checking,Shop,Home,-40.00,,S\n",
			want: []string{
				`line 3: invalid date "2024-13-02"`,
				"line 4: split lines 4-5 have no parent row that imports; they are not imported",
			},
		},
		{
			name:  "lines first in the file",
			first: true,
			rows: "2024-05-02,Checking,Shop,Food,-60.00,,S\n" +
				"2024-05-02,Checking,Shop,Home,-40.00,,S\n",
			want: []string{"line 2: split lines 2-3 have no parent row that imports; they are not imported"},
		},
		{
			name: "a line of another payee",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Checking,Market,Food,-100.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-4 is not imported: its line 4 has a date, an account or a payee that is not the parent's"},
		},
		{
			name: "a line of another date",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-03,Checking,Shop,Food,-100.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-4 is not imported: its line 4 has a date, an account or a payee that is not the parent's"},
		},
		{
			name: "a line of another account",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Savings,Shop,Food,-100.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-4 is not imported: its line 4 has a date, an account or a payee that is not the parent's"},
		},
		{
			name: "a line with no category and no transfer account",
			rows: "2024-05-02,Checking,Shop,,-100.00,,\n" +
				"2024-05-02,Checking,Shop,Food,-60.00,,S\n" +
				"2024-05-02,Checking,Shop,,-40.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-5 is not imported: its line 5 has no category and no transfer account"},
		},
		{
			name: "a parent with a category",
			rows: "2024-05-02,Checking,Shop,Food,-100.00,,\n" +
				"2024-05-02,Checking,Shop,Food,-100.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-4 is not imported: its parent row has a category"},
		},
		{
			name: "a parent with a transfer account",
			rows: "2024-05-02,Checking,Shop,,-100.00,Savings,\n" +
				"2024-05-02,Checking,Shop,Food,-100.00,,S\n",
			want: []string{"line 3: split transaction on lines 3-4 is not imported: its parent row has a transfer account"},
		},
		{
			name: "an unknown Split value",
			rows: "2024-05-02,Checking,Shop,,-100.00,,X\n" +
				"2024-05-02,Checking,Shop,Food,-100.00,,S\n",
			want: []string{
				`line 3: unknown Split value "X" (want "S" or no value)`,
				"line 4: split lines 4-4 have no parent row that imports; they are not imported",
			},
		},
		{
			name: "a row with an error and no lines",
			rows: "2024-05-02,Checking,Shop,,,,\n",
			want: []string{"line 3: missing amount"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			file := header + before + tc.rows + after
			if tc.first {
				file = header + tc.rows + before + after
			}
			parsed, err := ParseCSV(strings.NewReader(file))
			if err != nil {
				t.Fatal(err)
			}
			var payees []string
			for _, r := range parsed.Records {
				payees = append(payees, r.Payee)
			}
			if !slices.Equal(payees, []string{"Before", "After"}) {
				t.Errorf("records of payees %q, want only Before and After", payees)
			}
			if len(parsed.Errors) != len(tc.want) {
				t.Fatalf("errors = %v, want %q", parsed.Errors, tc.want)
			}
			for i, pe := range parsed.Errors {
				if got := pe.Error(); !strings.HasPrefix(got, tc.want[i]) {
					t.Errorf("error %d = %q, want it to start %q", i, got, tc.want[i])
				}
			}
		})
	}
}

// TestExport_SplitTransferLines checks the rows that the export writes for a
// split with a transfer line: the line's category (none here) and its own
// target account, with S in the Split column, in CSV; and S[Account] in QIF.
// Before HIGH-31 both formats wrote the line with no category and no
// account.
func TestExport_SplitTransferLines(t *testing.T) {
	checking := makeAccount("Checking", account.TypeChecking)
	brokerage := makeAccount("Brokerage", account.TypeInvestment)
	salary := category.NewCategory("Salary", category.TypeIncome)
	txn := transaction.NewTransaction(checking.ID, makeDate("2024-02-01"), makeMoney("700.00"))
	pay := transaction.NewSplit(txn.ID, salary.ID, makeMoney("1000.00"))
	toBrokerage := transaction.NewSplit(txn.ID, types.ID{}, makeMoney("-300.00"))
	toBrokerage.TransferAccountID = types.NullableID{ID: brokerage.ID, Valid: true}
	toBrokerage.TransferID = types.NullableID{ID: types.NewID(), Valid: true}
	svc := makeExportService([]*account.Account{checking, brokerage},
		map[string][]*transaction.Transaction{checking.ID.String(): {txn}},
		map[string][]*transaction.Split{txn.ID.String(): {pay, toBrokerage}},
		nil, map[string]*category.Category{salary.ID.String(): salary})

	var buf bytes.Buffer
	if _, err := svc.Export(t.Context(), &buf, ExportOptions{Format: FormatCSV, AccountID: &checking.ID}); err != nil {
		t.Fatal(err)
	}
	rows, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	want := [][]string{
		csvHeaders,
		{"2024-02-01", "Checking", "", "", "700.00", "", "", "U", "", ""},
		{"2024-02-01", "Checking", "", "Salary", "1000.00", "", "", "U", "", "S"},
		{"2024-02-01", "Checking", "", "", "-300.00", "", "", "U", "Brokerage", "S"},
	}
	if !slices.EqualFunc(rows, want, slices.Equal) {
		t.Fatalf("CSV rows = %q, want %q", rows, want)
	}

	buf.Reset()
	if _, err := svc.Export(t.Context(), &buf, ExportOptions{Format: FormatQIF, AccountID: &checking.ID}); err != nil {
		t.Fatal(err)
	}
	if want := "SSalary\n$1000.00\nS[Brokerage]\n$-300.00\n^\n"; !strings.HasSuffix(buf.String(), want) {
		t.Fatalf("QIF = %q, want it to end %q", buf.String(), want)
	}
}
