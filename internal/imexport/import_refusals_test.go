package imexport_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/investment"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// newRefusalEnv is a transferEnv with an account of each kind that refuses a
// transfer: one in another currency, one that opens late, and one that is
// closed. The category path "Travel:Air" names two categories.
func newRefusalEnv(t *testing.T) *transferEnv {
	t.Helper()
	e := newTransferEnv(t)
	for name, acct := range map[string]*account.Account{
		"Euro":        account.NewAccount("Euro", account.TypeSavings, "EUR", types.ZeroMoney, openDate),
		"Late":        account.NewAccount("Late", account.TypeSavings, "USD", types.ZeroMoney, openDate.AddDays(200)),
		"Late Broker": account.NewAccount("Late Broker", account.TypeInvestment, "USD", types.ZeroMoney, openDate.AddDays(200)),
		"Closed":      account.NewAccount("Closed", account.TypeSavings, "USD", types.ZeroMoney, openDate),
	} {
		if err := e.svc.Account.Create(t.Context(), acct); err != nil {
			t.Fatal(err)
		}
		e.accounts[name] = acct
	}
	if err := e.svc.Account.Close(t.Context(), e.id("Closed"), openDate.AddDays(1)); err != nil {
		t.Fatal(err)
	}
	// The repository writes "Travel:Air", which the service refuses now: a file
	// can hold such a name from before that rule.
	repo := category.NewRepository(e.db)
	travel := category.NewCategory("Travel", category.TypeExpense)
	for _, c := range []*category.Category{
		travel,
		category.NewSubcategory("Air", travel.ID, category.TypeExpense),
		category.NewCategory("Travel:Air", category.TypeExpense),
	} {
		if err := repo.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

// refusalKind names the rule that refused a row, for the coverage check.
func refusalKind(err error) string {
	if _, ok := errors.AsType[*imexport.AmbiguousCategoryError](err); ok {
		return "ambiguous category"
	}
	if _, ok := errors.AsType[*imexport.MissingSplitCategoryError](err); ok {
		return "missing split category"
	}
	if _, ok := errors.AsType[*imexport.TransferSplitLineError](err); ok {
		return "split line to no account"
	}
	if _, ok := errors.AsType[*imexport.SimilarTransferError](err); ok {
		return "similar transfer"
	}
	if _, ok := errors.AsType[*transfer.OtherSideError](err); ok {
		return "other side"
	}
	if _, ok := errors.AsType[*account.CurrencyMismatchError](err); ok {
		return "currency"
	}
	if _, ok := errors.AsType[*account.AccountClosedError](err); ok {
		return "closed account"
	}
	if e, ok := errors.AsType[*account.DateBeforeOpeningError](err); ok {
		return "opening date of " + e.AccountName
	}
	for _, text := range []string{"invalid payee", "memo", "check_number", "split total", "amount"} {
		if strings.Contains(err.Error(), text) {
			return text
		}
	}
	return err.Error()
}

// TestImport_PreviewRefusesTheRowsThatExecuteRefuses_Property compares the
// preview with Execute on random ledgers and files. The preview must write
// nothing. Execute must then refuse exactly the rows that the preview refused,
// each for the same reason, and the counts and the new payees of the preview
// must be what Execute creates.
func TestImport_PreviewRefusesTheRowsThatExecuteRefuses_Property(t *testing.T) {
	saw := map[string]int{}
	others := []string{"Savings", "Card", "Brokerage", "Savings", "Brokerage", "Euro", "Late", "Late Broker", "Closed", "Nowhere"}
	handlings := []imexport.DuplicateHandling{
		imexport.DuplicateHandlingNone, imexport.DuplicateHandlingSkip, imexport.DuplicateHandlingUpdate,
	}
	for seed := range uint64(14) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 25))
			e := newRefusalEnv(t)
			pick := func(list ...string) string { return list[r.IntN(len(list))] }
			amount := func() string { return pick("-10.00", "-20.00", "10.00", "20.00") }
			day := func() int { return 10 + r.IntN(12) }

			var legs []*transaction.Transaction // the transfer legs in Checking
			// Few amounts and days, so that the rows of the file meet the rows on
			// file, and each other.
			for range 3 + r.IntN(8) {
				switch other := pick("Savings", "Card", "Brokerage"); r.IntN(5) {
				case 0:
					e.addRow(t, "Checking", day(), amount())
				case 1, 2:
					if other == "Brokerage" {
						cash := investment.NewTransaction(e.id(other), openDate.AddDays(day()), investment.TransactionTypeDeposit, money(pick("10.00", "20.00")))
						if err := investment.NewRepository(e.db).Create(t.Context(), cash); err != nil {
							t.Fatal(err)
						}
						continue
					}
					e.addRow(t, other, day(), amount())
				case 3:
					from, to := "Checking", other
					if r.IntN(2) == 0 {
						from, to = to, from
					}
					res := e.addTransfer(t, from, to, day(), pick("10.00", "20.00"), pick("", "on file"))
					leg, _ := res.LegForAccount(e.acct.ID)
					row, err := e.svc.Transaction.GetByID(t.Context(), leg.RowID)
					if err != nil {
						t.Fatal(err)
					}
					legs = append(legs, row)
					if r.IntN(3) == 0 {
						setRowField(t, e.importEnv, leg.RowID, "status", transaction.StatusReconciled.String())
					}
				case 4:
					e.addSplit(t, "Checking", other, day(), amount())
				}
			}

			records := make([]imexport.ImportRecord, 16+r.IntN(12))
			for i := range records {
				rec := imexport.ImportRecord{
					SourceLine:  i + 2,
					Date:        openDate.AddDays(day()),
					Amount:      money(amount()),
					Payee:       pick("", "Shop", " Shop ", "Bakery", "Bank With Default"),
					Memo:        pick("", "note"),
					CheckNumber: pick("", "101"),
					Status:      pick("", "C", "R"),
				}
				switch r.IntN(12) {
				case 0:
					rec.Date = openDate.AddDays(-1)
				case 1:
					rec.Payee = strings.Repeat("p", payee.MaxNameLength+1)
				case 2:
					rec.Memo = strings.Repeat("m", 1001)
				case 3:
					rec.CheckNumber = strings.Repeat("1", 51)
				case 4:
					rec.Amount = types.ZeroMoney
				}
				if len(legs) > 0 && r.IntN(4) == 0 {
					// The row of a transfer that is on file.
					leg := legs[r.IntN(len(legs))]
					rec.Date, rec.Amount = leg.Date, leg.Amount
					for name, acct := range e.accounts {
						if acct.ID == leg.TransferAccountID.ID {
							rec.TransferAccount = name
						}
					}
					records[i] = rec
					continue
				}
				switch r.IntN(3) {
				case 0:
					rec.Category = pick("", "Dining", "Travel:Air", "Not On File")
				case 1:
					rec.TransferAccount = pick(others...)
				case 2:
					first := imexport.ImportSplit{Category: "Dining", Amount: money("-1.25")}
					last := imexport.ImportSplit{Category: pick("Moving", "Dining", "Not On File", "Travel:Air", ""), Amount: rec.Amount.Sub(first.Amount)}
					if r.IntN(2) == 0 {
						last.Category, last.TransferAccount = pick("", "Moving"), pick(others...)
					}
					if r.IntN(8) == 0 {
						last.Amount = last.Amount.Add(money("0.01"))
					}
					rec.Splits = []imexport.ImportSplit{first, last}
				}
				records[i] = rec
			}

			before := dumpTables(t, e.db)
			payees := e.payeeNames(t)
			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
				imexport.ImportOptions{DuplicateHandling: handlings[r.IntN(len(handlings))]})
			if err != nil {
				t.Fatal(err)
			}
			if after := dumpTables(t, e.db); after != before {
				t.Fatal("the preview changed the file")
			}

			previewed := make([]error, len(result.Rows))
			for i, row := range result.Rows {
				previewed[i] = row.Refusal
				if row.Refusal != nil {
					saw[string(row.Action)+": "+refusalKind(row.Refusal)]++
				} else {
					saw[string(row.Action)+": goes in"]++
				}
			}
			refusals := result.Refusals()
			created, matched := result.NewCount()+result.ReviewCount(), result.MatchCount()
			wantPayees := append(slices.Clone(payees), result.NewPayees()...)
			slices.Sort(wantPayees)

			err = e.importer.Execute(t.Context(), result, e.acct.ID)
			if len(refusals) == 0 && err != nil || len(refusals) > 0 && !isRowsFailed(err, len(refusals)) {
				t.Errorf("Execute: %v, want the %d refused rows of the preview", err, len(refusals))
			}
			failed := 0
			for i, row := range result.Rows {
				got := ""
				if row.Failed {
					got = result.Errors[failed]
					failed++
				}
				if previewed[i] == nil {
					if got != "" {
						t.Errorf("Execute refused a row that the preview did not: %s", got)
					}
					continue
				}
				if !strings.HasSuffix(got, ": "+previewed[i].Error()) {
					t.Errorf("row %d: the preview gives %q, and Execute %q", row.Record.SourceLine, previewed[i], got)
				}
			}
			if result.Created != created || result.Updated+result.Unchanged != matched {
				t.Errorf("Execute created %d and matched %d rows; the preview counts %d and %d",
					result.Created, result.Updated+result.Unchanged, created, matched)
			}
			if got := e.payeeNames(t); !slices.Equal(got, wantPayees) {
				t.Errorf("payees after the import = %q, want those of the preview %q", got, wantPayees)
			}
		})
	}
	for _, name := range []string{
		"new: goes in", "review: goes in", "match: goes in", "other-side: goes in",
		"new: ambiguous category", "new: missing split category", "new: split line to no account",
		"new: similar transfer", "new: other side", "new: currency", "new: closed account",
		"new: opening date of Checking", "new: opening date of Late", "new: opening date of Late Broker",
		"new: invalid payee", "new: memo", "new: check_number", "new: split total", "new: amount",
	} {
		if saw[name] == 0 {
			t.Errorf("no row of the kind %q in %v", name, saw)
		}
	}
}

// TestImport_PreviewTakesAnOtherSideOnce: a plain row in Savings can be the
// other side of one transfer only. After the first row of the file takes the
// nearest one, the two that are left are as near as each other, so Execute
// refuses the second row, and the preview must say so.
func TestImport_PreviewTakesAnOtherSideOnce(t *testing.T) {
	e := newTransferEnv(t)
	for _, day := range []int{10, 11, 9} {
		e.addRow(t, "Savings", day, "50.00")
	}
	rec := imexport.ImportRecord{Date: openDate.AddDays(10), Amount: money("-50.00"), TransferAccount: "Savings"}
	first, second := rec, rec
	first.SourceLine, second.SourceLine = 2, 3
	result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: []imexport.ImportRecord{first, second}}, e.acct.ID, imexport.ImportOptions{
		DuplicateHandling: imexport.DuplicateHandlingNone,
	})
	if err != nil {
		t.Fatal(err)
	}
	refusals := result.Refusals()
	if len(refusals) != 1 || !strings.HasPrefix(refusals[0], "row 3: ") || !strings.Contains(refusals[0], "2 rows of 50") {
		t.Fatalf("refusals = %q, want row 3 for the 2 rows that are left", refusals)
	}
	if err := e.importer.Execute(t.Context(), result, e.acct.ID); !isRowsFailed(err, 1) || result.Created != 1 {
		t.Errorf("Execute: %v, created %d; want 1 row in and 1 refused", err, result.Created)
	}
	if len(result.Refusals()) != 0 {
		t.Errorf("refusals after Execute = %q, want none: Errors names the rows", result.Refusals())
	}
}

// TestImport_PreviewOfSplitLineWithOtherSideOnFile: the split writes the other
// side of its transfer line, so the preview refuses it when that row can be on
// file already, unless a row before it in the file takes that row.
func TestImport_PreviewOfSplitLineWithOtherSideOnFile(t *testing.T) {
	for _, taken := range []bool{false, true} {
		t.Run(fmt.Sprintf("taken=%v", taken), func(t *testing.T) {
			e := newTransferEnv(t)
			e.addRow(t, "Savings", 10, "50.00")
			split := imexport.ImportRecord{SourceLine: 3, Date: openDate.AddDays(10), Amount: money("-60.00"), Splits: []imexport.ImportSplit{
				{Category: "Dining", Amount: money("-10.00")},
				{TransferAccount: "Savings", Amount: money("-50.00")},
			}}
			records := []imexport.ImportRecord{split}
			if taken {
				records = []imexport.ImportRecord{
					{SourceLine: 2, Date: openDate.AddDays(10), Amount: money("-50.00"), TransferAccount: "Savings"}, split,
				}
			}
			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID, imexport.ImportOptions{})
			if err != nil {
				t.Fatal(err)
			}
			refusal := result.Rows[len(records)-1].Refusal
			if _, refused := errors.AsType[*transfer.OtherSideError](refusal); refused == taken {
				t.Fatalf("Refusal = %v, want an OtherSideError only when no row takes the other side", refusal)
			}
			refusals := result.Refusals()
			err = e.importer.Execute(t.Context(), result, e.acct.ID)
			if len(refusals) == 0 && err != nil || len(refusals) > 0 && !isRowsFailed(err, len(refusals)) {
				t.Errorf("Execute: %v, want the refusals of the preview %q", err, refusals)
			}
		})
	}
}

// TestImport_PreviewOfRowsOnFile: the preview also finds the refusals of a row
// that is on file: a leg of a transfer that takes a field that is not valid,
// and a match in an account that is closed. A leg that is locked, or that has
// a payee, takes no payee from the file: the row goes in, and its new payee is
// not in NewPayees, because Execute does not create it.
func TestImport_PreviewOfRowsOnFile(t *testing.T) {
	long := strings.Repeat("x", 1001)
	for name, tc := range map[string]struct {
		change  func(*testing.T, *transferEnv, types.ID, *imexport.ImportRecord)
		update  bool   // --update-duplicates
		refusal string // "" when the row goes in
		payees  []string
	}{
		"payee":       {change: func(_ *testing.T, _ *transferEnv, _ types.ID, r *imexport.ImportRecord) { r.Payee = "Shop" }, payees: []string{"Shop"}},
		"long payee":  {change: func(_ *testing.T, _ *transferEnv, _ types.ID, r *imexport.ImportRecord) { r.Payee = long }, refusal: "invalid payee"},
		"long memo":   {change: func(_ *testing.T, _ *transferEnv, _ types.ID, r *imexport.ImportRecord) { r.Memo = long }, refusal: "memo"},
		"long number": {change: func(_ *testing.T, _ *transferEnv, _ types.ID, r *imexport.ImportRecord) { r.CheckNumber = long }, refusal: "check_number"},
		"locked leg": {change: func(t *testing.T, e *transferEnv, leg types.ID, r *imexport.ImportRecord) {
			setRowField(t, e.importEnv, leg, "status", transaction.StatusReconciled.String())
			r.Payee = long
		}},
		"leg with a payee": {change: func(t *testing.T, e *transferEnv, leg types.ID, r *imexport.ImportRecord) {
			setRowField(t, e.importEnv, leg, "payee_id", e.createPayee(t, "Bank", types.NullableID{}).ID.String())
			r.Payee = "Shop"
		}},
		"match in a closed account": {update: true, refusal: "closed", change: func(t *testing.T, e *transferEnv, _ types.ID, _ *imexport.ImportRecord) {
			if err := e.svc.Account.Close(t.Context(), e.acct.ID, openDate.AddDays(9)); err != nil {
				t.Fatal(err)
			}
		}},
		"leg in a closed account": {refusal: "closed", change: func(t *testing.T, e *transferEnv, _ types.ID, r *imexport.ImportRecord) {
			r.Memo = "note"
			if err := e.svc.Account.Close(t.Context(), e.acct.ID, openDate.AddDays(9)); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			e := newTransferEnv(t)
			leg, _ := e.addTransfer(t, "Checking", "Savings", 5, "50.00", "").LegForAccount(e.acct.ID)
			// The account has no money in it, so that it can close.
			e.addRow(t, "Checking", 6, "50.00")
			rec := imexport.ImportRecord{SourceLine: 2, Date: openDate.AddDays(5), Amount: money("-50.00"), TransferAccount: "Savings"}
			tc.change(t, e, leg.RowID, &rec)
			handling := imexport.DuplicateHandlingNone
			if tc.update {
				handling = imexport.DuplicateHandlingUpdate
			}
			onFile := e.payeeNames(t)
			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: []imexport.ImportRecord{rec}}, e.acct.ID,
				imexport.ImportOptions{DuplicateHandling: handling})
			if err != nil {
				t.Fatal(err)
			}
			refusals, matched := result.Refusals(), result.MatchCount()
			if tc.refusal == "" && (len(refusals) != 0 || matched != 1) ||
				tc.refusal != "" && (len(refusals) != 1 || matched != 0 || !strings.Contains(refusals[0], tc.refusal)) {
				t.Errorf("refusals %q and %d matched, want the reason %q", refusals, matched, tc.refusal)
			}
			if got := result.NewPayees(); !slices.Equal(got, tc.payees) {
				t.Errorf("new payees = %q, want %q", got, tc.payees)
			}
			if err := e.importer.Execute(t.Context(), result, e.acct.ID); err != nil && !isRowsFailed(err, len(refusals)) || err == nil && len(refusals) > 0 {
				t.Errorf("Execute: %v, want %d refused", err, len(refusals))
			}
			want := append(onFile, tc.payees...)
			slices.Sort(want)
			if got := e.payeeNames(t); !slices.Equal(got, want) {
				t.Errorf("payees = %q, want %q", got, want)
			}
		})
	}
}

// TestImport_RefusedRowsAreInNoOtherCount: a refused row is not in the counts,
// the total or the lists of what the import will create.
func TestImport_RefusedRowsAreInNoOtherCount(t *testing.T) {
	e := newImportEnv(t)
	early := openDate.AddDays(-1)
	result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: []imexport.ImportRecord{
		{SourceLine: 2, Date: openDate, Amount: money("-5.00"), Payee: "Shop"},
		{SourceLine: 3, Date: early, Amount: money("-7.00"), Payee: "Bakery", Category: "Fuel"},
		{SourceLine: 4, Date: early, Amount: money("-7.00"), TransferAccount: "Nowhere"},
	}}, e.acct.ID, imexport.ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if n := len(result.Refusals()); n != 2 || result.NewCount() != 1 {
		t.Errorf("%d refused and %d new, want 2 and 1", n, result.NewCount())
	}
	if got := result.TotalAmount(); !got.Equal(money("-5.00")) {
		t.Errorf("total = %s, want -5.00", got)
	}
	if got := result.NewPayees(); !slices.Equal(got, []string{"Shop"}) {
		t.Errorf("new payees = %q, want only Shop", got)
	}
	if c, a := result.UnknownCategories(), result.UnknownTransferAccounts(); len(c)+len(a) != 0 {
		t.Errorf("unknown categories %v and accounts %v, want none", c, a)
	}
}
