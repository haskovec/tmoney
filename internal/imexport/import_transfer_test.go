package imexport_test

import (
	"bytes"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// transferEnv is an importEnv with four accounts, three categories and a payee
// that has a default category.
type transferEnv struct {
	*importEnv
	accounts map[string]*account.Account
	cats     map[string]types.ID
}

func newTransferEnv(t *testing.T) *transferEnv {
	t.Helper()
	e := &transferEnv{importEnv: newImportEnv(t), cats: map[string]types.ID{}}
	e.accounts = map[string]*account.Account{"Checking": e.acct}
	for name, typ := range map[string]account.Type{
		"Savings": account.TypeSavings, "Card": account.TypeCreditCard, "Brokerage": account.TypeInvestment,
	} {
		acct := account.NewAccount(name, typ, "USD", types.ZeroMoney, openDate)
		if err := e.svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		e.accounts[name] = acct
	}
	for _, name := range []string{"Dining", "Moving", "Gifts"} {
		c := category.NewCategory(name, category.TypeExpense)
		if err := e.svc.Category.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		e.cats[name] = c.ID
	}
	e.createPayee(t, "Bank With Default", types.NullableID{ID: e.cats["Gifts"], Valid: true})
	return e
}

func (e *transferEnv) id(name string) types.ID { return e.accounts[name].ID }

// flatLedger gives each row of each account as text with names in place of
// IDs, sorted, so that two files with the same ledger give the same text.
// keepTransferCategory false leaves out the category of a transfer, which a
// QIF file does not hold.
func (e *transferEnv) flatLedger(t *testing.T, keepTransferCategory bool) []string {
	t.Helper()
	acctName := map[types.ID]string{}
	for name, a := range e.accounts {
		acctName[a.ID] = name
	}
	catName := map[types.ID]string{}
	for name, id := range e.cats {
		catName[id] = name
	}
	var out []string
	for name, a := range e.accounts {
		if a.Type.IsInvestmentType() {
			rows, err := investment.NewRepository(e.db).ListByAccount(t.Context(), a.ID, investment.TransactionFilter{})
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range rows {
				out = append(out, fmt.Sprintf("%s %s %s %s other=%s memo=%q",
					name, r.Date, r.Type, r.TotalAmount, acctName[r.TransferAccountID.ID], r.Memo.String))
			}
			continue
		}
		rows, err := e.svc.Transaction.ListByAccount(t.Context(), a.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rows {
			if r.IsVoid() {
				continue
			}
			payeeName := ""
			if r.HasPayee() {
				p, err := e.svc.Payee.GetByID(t.Context(), r.PayeeID.ID)
				if err != nil {
					t.Fatal(err)
				}
				payeeName = p.Name
			}
			cat := catName[r.CategoryID.ID]
			if r.IsTransfer() && !keepTransferCategory {
				cat = ""
			}
			line := fmt.Sprintf("%s %s %s payee=%q cat=%s memo=%q check=%s %s other=%s",
				name, r.Date, r.Amount, payeeName, cat, r.Memo.String, r.CheckNumber.String, r.Status, acctName[r.TransferAccountID.ID])
			splits, err := e.svc.Transaction.GetSplits(t.Context(), r.ID)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			for _, s := range splits {
				cat := catName[s.CategoryID]
				if s.TransferAccountID.Valid && !keepTransferCategory {
					cat = ""
				}
				lines = append(lines, fmt.Sprintf("{%s %s %q other=%s}", cat, s.Amount, s.Memo.String, acctName[s.TransferAccountID.ID]))
			}
			slices.Sort(lines)
			out = append(out, line+strings.Join(lines, ""))
		}
	}
	slices.Sort(out)
	return out
}

// export gives the export of all accounts.
func (e *transferEnv) export(t *testing.T, format imexport.Format) string {
	t.Helper()
	svc := imexport.NewExportService(e.svc.Account, e.svc.Transaction, e.svc.Transaction, e.svc.Payee, e.svc.Category)
	var buf bytes.Buffer
	if _, err := svc.Export(t.Context(), &buf, imexport.ExportOptions{Format: format}); err != nil {
		t.Fatalf("export: %v", err)
	}
	return buf.String()
}

// importInto imports the rows of source in the file into the account of the
// same name.
func (e *transferEnv) importInto(t *testing.T, source, file string, format imexport.Format, handling imexport.DuplicateHandling) (*imexport.ImportResult, error) {
	t.Helper()
	parsed, err := e.importer.Parse(strings.NewReader(file), format)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(parsed.Errors) > 0 {
		t.Fatalf("parse errors %v in\n%s", parsed.Errors, file)
	}
	parsed = imexport.FilterByAccount(parsed, source)
	if len(parsed.Records) == 0 {
		return &imexport.ImportResult{}, nil
	}
	result, err := e.importer.PreviewRecords(t.Context(), parsed, e.id(source), imexport.ImportOptions{DuplicateHandling: handling})
	if err != nil {
		t.Fatalf("preview of %s: %v", source, err)
	}
	return result, e.importer.Execute(t.Context(), result, e.id(source))
}

// importRecords imports records into Checking with no duplicate detection.
func (e *transferEnv) importRecords(t *testing.T, records ...imexport.ImportRecord) (*imexport.ImportResult, error) {
	t.Helper()
	for i := range records {
		records[i].SourceLine = i + 1
	}
	result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
		imexport.ImportOptions{DuplicateHandling: imexport.DuplicateHandlingNone})
	if err != nil {
		t.Fatalf("preview: %v", err)
	}
	return result, e.importer.Execute(t.Context(), result, e.acct.ID)
}

func money(s string) types.Money { return types.MustNewMoney(s) }

func (e *transferEnv) addRow(t *testing.T, acct string, day int, amount string) *transaction.Transaction {
	t.Helper()
	txn := transaction.NewTransaction(e.id(acct), openDate.AddDays(day), money(amount))
	if err := e.svc.Transaction.Create(t.Context(), txn); err != nil {
		t.Fatal(err)
	}
	return txn
}

func (e *transferEnv) addTransfer(t *testing.T, from, to string, day int, amount, memo string) *transfer.Result {
	t.Helper()
	res, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
		FromAccountID: e.id(from), ToAccountID: e.id(to), Date: openDate.AddDays(day), Amount: money(amount), Memo: memo,
	})
	if err != nil {
		t.Fatal(err)
	}
	return res
}

// addSplit puts a split of Dining -1.25 and a line to the account other on
// file, with the total amount.
func (e *transferEnv) addSplit(t *testing.T, acct, other string, day int, amount string) {
	t.Helper()
	parent := transaction.NewTransaction(e.id(acct), openDate.AddDays(day), money(amount))
	line := transaction.NewSplit(parent.ID, types.NilID, parent.Amount.Sub(money("-1.25")))
	line.TransferAccountID = types.NullableID{ID: e.id(other), Valid: true}
	if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, []*transaction.Split{
		transaction.NewSplit(parent.ID, e.cats["Dining"], money("-1.25")), line,
	}); err != nil {
		t.Fatal(err)
	}
}

// randomTransferLedger puts a random ledger on file. Splits are in one account
// only, splitAccount: see TestImport_SplitLineAfterItsOtherSide for the
// reason.
//
// twins put rows on another file that look like rows of the ledger, with the
// same day and amount, but whose other side is a different account.
func randomTransferLedger(t *testing.T, e *transferEnv, r *rand.Rand, saw map[string]int) (splitAccount string, twins []func(*transferEnv)) {
	t.Helper()
	banks := []string{"Checking", "Savings", "Card"}
	splitAccount = banks[r.IntN(len(banks))]
	other := func(name string) string {
		all := append(slices.Clone(banks), "Brokerage")
		all = slices.DeleteFunc(all, func(n string) bool { return n == name })
		return all[r.IntN(len(all))]
	}
	pick := func(list ...string) string { return list[r.IntN(len(list))] }
	category := func() types.NullableID {
		name := pick("", "Dining", "Moving")
		return types.NullableID{ID: e.cats[name], Valid: name != ""}
	}
	for n := range 4 + r.IntN(8) {
		day := 10 + r.IntN(4)
		amount := fmt.Sprintf("%d.%02d", 10+n, r.IntN(100)) // one amount for each case
		switch r.IntN(7) {
		case 6: // transfers on one day with one amount, to different accounts
			from := pick(banks...)
			others := slices.DeleteFunc([]string{"Checking", "Savings", "Card", "Brokerage"}, func(n string) bool { return n == from })
			r.Shuffle(len(others), func(i, j int) { others[i], others[j] = others[j], others[i] })
			e.addTransfer(t, from, others[0], day, amount, "")
			e.addTransfer(t, from, others[1], day, amount, "")
			twins = append(twins, func(e *transferEnv) { e.addTransfer(t, from, others[2], day, amount, "") })
			saw["transfers to different accounts"]++
		case 0: // a plain row
			txn := transaction.NewTransaction(e.id(pick(banks...)), openDate.AddDays(day), money(pick("", "-")+amount))
			txn.CategoryID = category()
			txn.Memo = types.NullableString{String: "plain", Valid: true}
			if err := e.svc.Transaction.Create(t.Context(), txn); err != nil {
				t.Fatal(err)
			}
		case 1, 2: // a transfer, maybe two equal ones on one day
			from := pick(banks...)
			to := other(from)
			if r.IntN(2) == 0 {
				from, to = to, from
			}
			memo, cat := pick("", "rent"), category()
			for range 1 + r.IntN(2) {
				if _, err := e.svc.Transfer.Create(t.Context(), transfer.Spec{
					FromAccountID: e.id(from), ToAccountID: e.id(to), Date: openDate.AddDays(day),
					Amount: money(amount), Memo: memo, CategoryID: cat,
				}); err != nil {
					t.Fatal(err)
				}
				saw["a transfer"]++
				if from == "Brokerage" || to == "Brokerage" {
					saw["an investment transfer"]++
				}
			}
		case 3: // two linked rows, with a payee and a check number of their own
			from := pick(banks...)
			to := pick(slices.DeleteFunc(slices.Clone(banks), func(n string) bool { return n == from })...)
			var ids []types.ID
			for i, name := range []string{from, to} {
				txn := transaction.NewTransaction(e.id(name), openDate.AddDays(day), money([]string{"-", ""}[i]+amount))
				txn.SetCheckNumber(fmt.Sprint(100 + r.IntN(900)))
				if err := e.svc.Transaction.Create(t.Context(), txn); err != nil {
					t.Fatal(err)
				}
				p, _, err := e.svc.Payee.ResolveOrCreate(t.Context(), pick("Bank With Default", "Transfer Out", "Transfer In"))
				if err != nil {
					t.Fatal(err)
				}
				setRowField(t, e.importEnv, txn.ID, "payee_id", p.ID.String())
				ids = append(ids, txn.ID)
			}
			if _, err := e.svc.Transfer.LinkExisting(t.Context(), ids[0], ids[1]); err != nil {
				t.Fatal(err)
			}
			saw["a linked pair"]++
		case 4, 5: // a split, with or without a transfer line
			parent := transaction.NewTransaction(e.id(splitAccount), openDate.AddDays(day), money("-"+amount))
			first := money("-1.2525") // an export must not round it
			lines := []*transaction.Split{transaction.NewSplit(parent.ID, e.cats["Dining"], first)}
			line := transaction.NewSplit(parent.ID, e.cats["Moving"], parent.Amount.Sub(first))
			if r.IntN(3) > 0 {
				line.CategoryID = category().ID
				target := other(splitAccount)
				line.TransferAccountID = types.NullableID{ID: e.id(target), Valid: true}
				saw["a transfer line"]++
				if twin := other(splitAccount); twin != target {
					twins = append(twins, func(e *transferEnv) { e.addSplit(t, splitAccount, twin, day, "-"+amount) })
					saw["a split with a line to a different account"]++
				}
			}
			line.SetMemo("line")
			if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, append(lines, line)); err != nil {
				t.Fatal(err)
			}
		}
	}
	for _, name := range banks {
		rows, err := e.svc.Transaction.ListByAccount(t.Context(), e.id(name))
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range rows {
			status := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared, transaction.StatusReconciled}[r.IntN(3)]
			setRowField(t, e.importEnv, row.ID, "status", status.String())
		}
	}
	return splitAccount, twins
}

// moneyOnly removes the payee, the category, the memo, the check number and
// the status from the rows of flatLedger.
func moneyOnly(ledger []string) []string {
	out := make([]string, len(ledger))
	for i, row := range ledger {
		out[i] = rowDetails.ReplaceAllString(row, "")
	}
	slices.Sort(out)
	return out
}

var rowDetails = regexp.MustCompile(` payee=.*? (uncleared|cleared|reconciled)`)

// TestExportImport_LedgerRoundTrip_Property exports random ledgers of all
// accounts to CSV or QIF, and imports the file into an empty file, one account
// at a time, as a user does. The ledger must come back: each transfer once,
// with its two legs linked and each leg with its own payee, check number and
// status, and each split with its transfer lines and their counterparts. The
// CSV brings back everything; the QIF loses only the category of a transfer.
// A second import of the file with skipped duplicates must change nothing.
//
// The empty file can have twins of the rows first: transfers with the same day
// and amount, but with a different account. They must stay as they are, and
// must not stop a row of the file. Half of the cases import with skipped
// duplicates; the second side of a transfer is then skipped with its own
// payee and status, so only the money is compared.
// Before MED-16 a transfer came back as two rows that no transfer held, and a
// split with a transfer line did not come back.
func TestExportImport_LedgerRoundTrip_Property(t *testing.T) {
	var mu sync.Mutex
	saw := map[string]int{}
	// The group ends when its parallel cases end, before the check of saw.
	t.Run("cases", func(t *testing.T) {
		for seed := range uint64(32) {
			t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
				t.Parallel()
				r := rand.New(rand.NewPCG(seed, 16))
				from := newTransferEnv(t)
				shapes := map[string]int{}
				splitAccount, twins := randomTransferLedger(t, from, r, shapes)
				mu.Lock()
				for name, n := range shapes {
					saw[name] += n
				}
				mu.Unlock()
				format := []imexport.Format{imexport.FormatCSV, imexport.FormatQIF}[seed%2]
				keepCategory := format == imexport.FormatCSV
				file := from.export(t, format)
				want := from.flatLedger(t, keepCategory)

				to := newTransferEnv(t)
				handling, project := imexport.DuplicateHandlingNone, slices.Clone[[]string]
				if seed%4 >= 2 {
					handling, project = imexport.DuplicateHandlingSkip, moneyOnly
				}
				if r.IntN(3) > 0 {
					for _, add := range twins {
						add(to)
					}
					want = append(want, to.flatLedger(t, keepCategory)...)
					slices.Sort(want)
				}
				order := []string{"Checking", "Savings", "Card"}
				r.Shuffle(len(order), func(i, j int) { order[i], order[j] = order[j], order[i] })
				slices.SortStableFunc(order, func(a, b string) int {
					if a == splitAccount {
						return -1
					}
					if b == splitAccount {
						return 1
					}
					return 0
				})
				for _, name := range order {
					if result, err := to.importInto(t, name, file, format, handling); err != nil {
						t.Fatalf("import of %s: %v %q\n%s", name, err, result.Errors, file)
					}
				}
				after := to.flatLedger(t, keepCategory)
				if got, want := project(after), project(want); !slices.Equal(got, want) {
					t.Fatalf("order %v\n got  %s\n want %s\nfile:\n%s", order, strings.Join(got, "\n      "), strings.Join(want, "\n      "), file)
				}

				for _, name := range order {
					result, err := to.importInto(t, name, file, format, imexport.DuplicateHandlingSkip)
					if err != nil || result.Created != 0 {
						t.Fatalf("second import of %s created %d rows, error %v", name, result.Created, err)
					}
				}
				if got := to.flatLedger(t, keepCategory); !slices.Equal(got, after) {
					t.Fatalf("a second import that skips duplicates changed the ledger:\n%s", strings.Join(got, "\n"))
				}
			})
		}
	})
	for _, name := range []string{"a transfer", "an investment transfer", "a linked pair", "a transfer line",
		"transfers to different accounts", "a split with a line to a different account"} {
		if saw[name] == 0 {
			t.Errorf("no case had %s", name)
		}
	}
}

// TestImport_TransferOnFile: a transfer row whose leg is on file writes no
// second transfer, whatever the duplicate handling, and the user's own memo
// stays.
func TestImport_TransferOnFile(t *testing.T) {
	const file = "Date,Account,Payee,Amount,Memo,Status,Transfer Account\n" +
		"2024-01-11,Checking,Move,-50.00,file memo,C,Savings\n"
	for handling, want := range map[imexport.DuplicateHandling]struct {
		payee   string
		status  transaction.Status
		updated int
	}{
		imexport.DuplicateHandlingNone:   {"Move", transaction.StatusCleared, 1},
		imexport.DuplicateHandlingUpdate: {"", transaction.StatusCleared, 1},
		imexport.DuplicateHandlingSkip:   {"", transaction.StatusUncleared, 0},
	} {
		t.Run(string(handling), func(t *testing.T) {
			e := newTransferEnv(t)
			res := e.addTransfer(t, "Checking", "Savings", 10, "50.00", "my memo")
			result, err := e.importInto(t, "Checking", file, imexport.FormatCSV, handling)
			if err != nil || result.Created != 0 || result.Updated != want.updated {
				t.Fatalf("created %d, updated %d, error %v; want 0 and %d", result.Created, result.Updated, err, want.updated)
			}
			got := e.flatLedger(t, true)
			wantLedger := []string{
				fmt.Sprintf(`Checking 2024-01-11 %s payee=%q cat= memo="my memo" check= %s other=Savings`, money("-50"), want.payee, want.status),
				fmt.Sprintf(`Savings 2024-01-11 %s payee="" cat= memo="my memo" check= uncleared other=Checking`, money("50")),
			}
			if !slices.Equal(got, wantLedger) {
				t.Errorf("ledger\n got %q\nwant %q", got, wantLedger)
			}
			if _, err := e.svc.Transfer.Get(t.Context(), res.TransferID); err != nil {
				t.Errorf("the transfer on file is gone: %v", err)
			}
		})
	}
}

// TestImport_TransferIsNotADuplicateOfAnother: with skipped or updated
// duplicates, a row that names a transfer account does not match a row on file
// whose other side is a different account, or a split with other transfer
// accounts. Before, it did, and the transfer of the file was lost with no
// message. An account that is not on file is different from each one that is.
// Every other duplicate stays one.
func TestImport_TransferIsNotADuplicateOfAnother(t *testing.T) {
	row := func(other string) imexport.ImportRecord {
		return imexport.ImportRecord{Date: openDate.AddDays(10), Amount: money("-50.00"), TransferAccount: other}
	}
	split := func(other string) imexport.ImportRecord {
		rec := row("")
		rec.Splits = []imexport.ImportSplit{{Category: "Dining", Amount: money("-1.25")}, {TransferAccount: other, Amount: money("-48.75")}}
		return rec
	}
	splitOfTwo := row("")
	splitOfTwo.Splits = []imexport.ImportSplit{{TransferAccount: "Savings", Amount: money("-1.25")}, {TransferAccount: "Brokerage", Amount: money("-48.75")}}
	transfer := func(day int) func(*testing.T, *transferEnv) {
		return func(t *testing.T, e *transferEnv) { e.addTransfer(t, "Checking", "Brokerage", day, "50.00", "") }
	}
	splitOnFile := func(t *testing.T, e *transferEnv) { e.addSplit(t, "Checking", "Brokerage", 10, "-50.00") }
	plain := func(t *testing.T, e *transferEnv) { e.addRow(t, "Checking", 10, "-50.00") }

	const created, duplicate, refused = "created", "duplicate", "refused"
	for name, tt := range map[string]struct {
		onFile func(*testing.T, *transferEnv)
		rec    imexport.ImportRecord
		want   string
	}{
		"a transfer, a transfer to another account":       {transfer(10), row("Savings"), created},
		"a transfer, a split to another account":          {splitOnFile, row("Savings"), created},
		"a split line, a transfer to another account":     {transfer(10), split("Savings"), created},
		"a split line, a split to another account":        {splitOnFile, split("Savings"), created},
		"a split to two accounts, a split to one of them": {splitOnFile, splitOfTwo, created},
		"a transfer, a split to its account and another": {func(t *testing.T, e *transferEnv) {
			parent := transaction.NewTransaction(e.acct.ID, openDate.AddDays(10), money("-50.00"))
			var lines []*transaction.Split
			for name, amount := range map[string]string{"Savings": "-1.25", "Brokerage": "-48.75"} {
				line := transaction.NewSplit(parent.ID, types.NilID, money(amount))
				line.TransferAccountID = types.NullableID{ID: e.id(name), Valid: true}
				lines = append(lines, line)
			}
			if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, lines); err != nil {
				t.Fatal(err)
			}
		}, row("Brokerage"), created},
		"an unknown account, a transfer":                    {transfer(10), row("Old Bank"), created},
		"a split line to an unknown account, a split":       {splitOnFile, split("Old Bank"), refused},
		"a transfer, the same one":                          {transfer(10), row("Brokerage"), duplicate},
		"a transfer, one to the same account the day after": {transfer(11), row("Brokerage"), duplicate},
		"a split line, the same split":                      {splitOnFile, split("Brokerage"), duplicate},
		"a transfer, a plain row":                           {plain, row("Savings"), duplicate},
		"an unknown account, a plain row":                   {plain, row("Old Bank"), duplicate},
		"a plain row, a transfer":                           {transfer(10), row(""), duplicate},
		"a plain row, a split":                              {splitOnFile, row(""), duplicate},
	} {
		for _, handling := range []imexport.DuplicateHandling{imexport.DuplicateHandlingSkip, imexport.DuplicateHandlingUpdate} {
			t.Run(name+"/"+string(handling), func(t *testing.T) {
				t.Parallel()
				e := newTransferEnv(t)
				tt.onFile(t, e)
				before := e.flatLedger(t, true)
				result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: []imexport.ImportRecord{tt.rec}}, e.acct.ID,
					imexport.ImportOptions{DuplicateHandling: handling})
				if err != nil {
					t.Fatal(err)
				}
				err = e.importer.Execute(t.Context(), result, e.acct.ID)
				got := duplicate
				switch {
				case err != nil:
					got = refused
				case result.Created == 1:
					got = created
				}
				if got != tt.want {
					t.Fatalf("the row is %s, want %s (error %v %q)", got, tt.want, err, result.Errors)
				}
				after := e.flatLedger(t, true)
				if tt.want == duplicate {
					before, after = moneyOnly(before), moneyOnly(after) // an update marks the row as cleared
				}
				for _, line := range before {
					if !slices.Contains(after, line) {
						t.Errorf("the import changed %s, got\n%s", line, strings.Join(after, "\n"))
					}
				}
				if (len(after) > len(before)) != (tt.want == created) {
					t.Errorf("%d rows before and %d after a %s row", len(before), len(after), tt.want)
				}
				if tt.rec.TransferAccount == "Old Bank" && tt.want == created && len(result.UnknownTransferAccounts()) != 1 {
					t.Error("the summary does not list Old Bank")
				}
			})
		}
	}
}

// TestImport_TransferAccountNotOnFile: a row that names an account that is not
// on file goes in as a plain row, and the result lists the account. A row that
// names its own account, by its name in the file or on file, is not a transfer
// and is not listed.
func TestImport_TransferAccountNotOnFile(t *testing.T) {
	e := newTransferEnv(t)
	day := openDate.AddDays(10)
	result, err := e.importRecords(t,
		imexport.ImportRecord{Date: day, Amount: money("-1.00"), TransferAccount: "Old Bank"},
		imexport.ImportRecord{Date: day, Amount: money("-2.00"), TransferAccount: "Old Bank"},
		imexport.ImportRecord{Date: day, Amount: money("3.00"), Account: "My Checking", TransferAccount: "My Checking"},
		imexport.ImportRecord{Date: day, Amount: money("4.00"), TransferAccount: "Checking"},
	)
	if err != nil || result.Created != 4 {
		t.Fatalf("created %d, error %v %q; want 4 rows", result.Created, err, result.Errors)
	}
	if got := imexport.UnknownCategoriesText(result.UnknownTransferAccounts()); got != "Old Bank (2 rows)" {
		t.Errorf("unknown transfer accounts = %q, want Old Bank (2 rows)", got)
	}
	for _, line := range e.flatLedger(t, true) {
		if !strings.HasPrefix(line, "Checking ") || !strings.HasSuffix(line, "other=") {
			t.Errorf("row %q, want a plain row of Checking", line)
		}
	}
}

// TestImport_TransferOtherSideOnFile: the other account can already hold the
// other side as a row of its own, from an import of its statement. One such
// row becomes the other leg; when the import cannot tell, it refuses the
// transfer and writes nothing, not even a new payee.
func TestImport_TransferOtherSideOnFile(t *testing.T) {
	transferRow := func(other string) imexport.ImportRecord {
		return imexport.ImportRecord{Date: openDate.AddDays(10), Amount: money("-50.00"), Payee: "Newcomer", TransferAccount: other}
	}
	for name, tt := range map[string]struct {
		rec      imexport.ImportRecord
		setup    func(t *testing.T, e *transferEnv)
		linked   bool // the row on file became the other leg
		refused  bool // an OtherSideError
		newOther bool // a new other leg
	}{
		"the nearest row links": {rec: transferRow("Savings"), linked: true, setup: func(t *testing.T, e *transferEnv) {
			e.addRow(t, "Savings", 8, "50.00")
			e.addRow(t, "Savings", 14, "50.00")
		}},
		"two rows as near": {rec: transferRow("Savings"), refused: true, setup: func(t *testing.T, e *transferEnv) {
			e.addRow(t, "Savings", 8, "50.00")
			e.addRow(t, "Savings", 12, "50.00")
		}},
		"rows that are not the other side": {rec: transferRow("Savings"), newOther: true, setup: func(t *testing.T, e *transferEnv) {
			e.addRow(t, "Savings", 4, "50.00")   // too early
			e.addRow(t, "Savings", 10, "-50.00") // the wrong direction
			e.addRow(t, "Card", 10, "50.00")     // another account
			e.addTransfer(t, "Card", "Savings", 10, "50.00", "")
			void := e.addRow(t, "Savings", 10, "50.00")
			if err := e.svc.Transaction.VoidTransaction(t.Context(), void.ID); err != nil {
				t.Fatal(err)
			}
		}},
		"an investment deposit": {rec: transferRow("Brokerage"), refused: true, setup: func(t *testing.T, e *transferEnv) {
			if _, err := e.svc.Investment.Deposit(t.Context(), e.id("Brokerage"), openDate.AddDays(12), money("50.00"), ""); err != nil {
				t.Fatal(err)
			}
		}},
		"a split line": {refused: true, rec: imexport.ImportRecord{Date: openDate.AddDays(10), Amount: money("-60.00"), Payee: "Newcomer",
			Splits: []imexport.ImportSplit{{Category: "Dining", Amount: money("-10.00")}, {TransferAccount: "Savings", Amount: money("-50.00")}},
		}, setup: func(t *testing.T, e *transferEnv) { e.addRow(t, "Savings", 11, "50.00") }},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTransferEnv(t)
			tt.setup(t, e)
			before := e.flatLedger(t, true)
			result, err := e.importRecords(t, tt.rec)
			if tt.refused {
				if !isRowsFailed(err, 1) || len(result.Errors) != 1 || !strings.Contains(result.Errors[0], "can be the other side of this transfer") {
					t.Fatalf("error %v %q, want the row refused", err, result.Errors)
				}
				if after := e.flatLedger(t, true); !slices.Equal(before, after) {
					t.Errorf("a refused row changed the ledger:\n%q\n%q", before, after)
				}
				if slices.Contains(e.payeeNames(t), "Newcomer") {
					t.Error("a refused row left its new payee")
				}
				return
			}
			if err != nil {
				t.Fatalf("%v %q", err, result.Errors)
			}
			after := e.flatLedger(t, true)
			wantRows := len(before) + 1
			if tt.newOther {
				wantRows++
			}
			if len(after) != wantRows {
				t.Errorf("%d rows, want %d:\n%s", len(after), wantRows, strings.Join(after, "\n"))
			}
			wantDate := openDate.AddDays(10)
			if tt.linked {
				wantDate = openDate.AddDays(8)
			}
			wantLeg := fmt.Sprintf("Savings %s %s ", wantDate, money("50.00"))
			if !slices.ContainsFunc(after, func(l string) bool {
				return strings.HasPrefix(l, wantLeg) && strings.HasSuffix(l, "other=Checking")
			}) {
				t.Errorf("no leg %q in\n%s", wantLeg, strings.Join(after, "\n"))
			}
		})
	}
}

// TestImport_SimilarTransferRefused: a transfer on file with another date near
// the row's (two linked rows can have two dates) refuses the row, as it can be
// the same transfer. One further away does not.
func TestImport_SimilarTransferRefused(t *testing.T) {
	for days, refused := range map[int]bool{1: true, -5: true, 6: false} {
		e := newTransferEnv(t)
		e.addTransfer(t, "Checking", "Savings", 10+days, "50.00", "")
		result, err := e.importRecords(t, imexport.ImportRecord{Date: openDate.AddDays(10), Amount: money("-50.00"), TransferAccount: "Savings"})
		if refused {
			if !isRowsFailed(err, 1) || !strings.Contains(result.Errors[0], "is on file, and can be this one") {
				t.Errorf("%d days apart: error %v %q, want the row refused", days, err, result.Errors)
			}
		} else if err != nil || result.Created != 1 {
			t.Errorf("%d days apart: created %d, error %v; want a new transfer", days, result.Created, err)
		}
	}
}

// TestImport_SplitLineAfterItsOtherSide: when the account on the other side of
// a split's transfer line is imported first, its row goes in as a transfer of
// its own. The split row is then refused, and not written beside it. When the
// user deletes that transfer, the split goes in, and the ledger is right.
func TestImport_SplitLineAfterItsOtherSide(t *testing.T) {
	const file = "Date,Account,Payee,Category,Amount,Transfer Account,Split\n" +
		"2024-01-11,Checking,Employer,,70.00,,\n" +
		"2024-01-11,Checking,Employer,Gifts,100.00,,S\n" +
		"2024-01-11,Checking,Employer,,-30.00,Savings,S\n" +
		"2024-01-11,Savings,,,30.00,Checking,\n"
	e := newTransferEnv(t)
	if _, err := e.importInto(t, "Savings", file, imexport.FormatCSV, imexport.DuplicateHandlingNone); err != nil {
		t.Fatal(err)
	}
	before := e.flatLedger(t, true)
	result, err := e.importInto(t, "Checking", file, imexport.FormatCSV, imexport.DuplicateHandlingNone)
	if !isRowsFailed(err, 1) || !strings.Contains(result.Errors[0], "can be a split line of this row") {
		t.Fatalf("error %v %q, want the split refused", err, result.Errors)
	}
	if after := e.flatLedger(t, true); !slices.Equal(before, after) {
		t.Fatalf("the refused split changed the ledger: %q", after)
	}

	legs, err := e.svc.Transaction.ListByAccount(t.Context(), e.id("Savings"))
	if err != nil || len(legs) != 1 {
		t.Fatalf("rows of Savings = %v, %v", legs, err)
	}
	if _, err := e.svc.Transfer.Delete(t.Context(), legs[0].TransferID.ID); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Checking", "Savings"} {
		if result, err := e.importInto(t, name, file, imexport.FormatCSV, imexport.DuplicateHandlingSkip); err != nil {
			t.Fatalf("import of %s: %v %q", name, err, result.Errors)
		}
	}
	if got := e.flatLedger(t, true); len(got) != 2 || !strings.Contains(got[1], "other=Checking") || !strings.Contains(got[0], "other=Savings}") {
		t.Errorf("ledger = %q, want the split and its counterpart", got)
	}
}

// TestImport_TransferRules: an imported transfer follows the rules of a
// transfer: a closed account on the other side refuses it.
func TestImport_TransferRules(t *testing.T) {
	e := newTransferEnv(t)
	if err := e.svc.Account.Close(t.Context(), e.id("Savings"), openDate.AddDays(1)); err != nil {
		t.Fatal(err)
	}
	result, err := e.importRecords(t, imexport.ImportRecord{Date: openDate.AddDays(10), Amount: money("-50.00"), TransferAccount: "Savings"})
	if _, ok := errors.AsType[*imexport.RowsFailedError](err); !ok || !strings.Contains(result.Errors[0], "closed") {
		t.Errorf("error %v %q, want the row refused: the account is closed", err, result.Errors)
	}
	if got := e.flatLedger(t, true); len(got) != 0 {
		t.Errorf("ledger = %q, want no rows", got)
	}
}
