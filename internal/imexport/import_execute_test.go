package imexport_test

import (
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
)

// rowState is a row on file as the import sees it: the two fields that a
// match may change, and every other field in one string.
type rowState struct {
	status transaction.Status
	ref    string
	rest   string
}

// ledgerState reads every row of the accounts, and the splits of each row.
func ledgerState(t *testing.T, e *importEnv, accountIDs ...types.ID) map[types.ID]rowState {
	t.Helper()
	rows := map[types.ID]rowState{}
	for _, acctID := range accountIDs {
		txns, err := e.svc.Transaction.ListByAccount(t.Context(), acctID)
		if err != nil {
			t.Fatalf("list rows: %v", err)
		}
		for _, txn := range txns {
			splits, err := e.svc.Transaction.GetSplits(t.Context(), txn.ID)
			if err != nil {
				t.Fatalf("list splits: %v", err)
			}
			var b strings.Builder
			fmt.Fprintf(&b, "acct=%s date=%s amount=%s payee=%v category=%v memo=%q check=%q transfer=%v/%v",
				txn.AccountID, txn.Date, txn.Amount, txn.PayeeID, txn.CategoryID, txn.Memo.String,
				txn.CheckNumber.String, txn.TransferID, txn.TransferAccountID)
			for _, s := range splits {
				fmt.Fprintf(&b, "\n  split %s category=%s amount=%s target=%v transfer=%v memo=%q",
					s.ID, s.CategoryID, s.Amount, s.TransferAccountID, s.TransferID, s.Memo.String)
			}
			rows[txn.ID] = rowState{status: txn.Status, ref: txn.BankReferenceID.String, rest: b.String()}
		}
	}
	return rows
}

// setRowField writes one column of a row on file directly, to give it a
// status or a bank reference ID that the services do not give a row of its
// shape on create.
func setRowField(t *testing.T, e *importEnv, id types.ID, column, value string) {
	t.Helper()
	if _, err := e.db.Conn().ExecContext(t.Context(),
		fmt.Sprintf(`UPDATE transactions SET %s = ? WHERE CAST(id AS VARCHAR) = ?`, column), value, id.String(),
	); err != nil {
		t.Fatalf("set %s: %v", column, err)
	}
}

// TestExecute_Property checks Execute on random ledgers and files (HIGH-33).
//
// Each case puts rows in Checking: plain rows, legs of transfers to and from
// Savings, split parents (some with a transfer line to Savings), and the
// counterparts of the transfer lines of split parents in Savings. Each row
// gets a random status (uncleared, cleared, reconciled; a plain row can also
// be void) and maybe a bank reference ID. The file repeats some of the rows:
// by their bank reference ID, by their amount and date with a new bank
// reference ID or none, or five days away (a review row). It adds new rows:
// plain rows, rows dated before the account opens, and split rows whose lines
// name categories on file, not on file, or none, some with a transfer line. It runs with a random
// duplicate handling.
//
// The counts must equal a model, and each row must count once. A matched row
// must change only as the model says: an uncleared row becomes cleared, a row
// with no bank reference ID gets the file's, a void or a reconciled row stays
// as it is, and no other field changes. No other row on file may change in
// either account: the other leg of a transfer keeps its own status. A new row
// must be written with its splits, and a split row with a line whose category
// is not on file must not be written at all. Execute must return a
// *RowsFailedError that counts the failed rows exactly when a row failed.
func TestExecute_Property(t *testing.T) {
	saw := map[string]int{}
	for seed := range uint64(30) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			r := rand.New(rand.NewPCG(seed, 33))
			e := newImportEnv(t)
			savings := account.NewAccount("Savings", account.TypeSavings, "USD", types.ZeroMoney, openDate)
			if err := e.svc.Account.Create(t.Context(), savings); err != nil {
				t.Fatal(err)
			}
			dining := category.NewCategory("Dining", category.TypeExpense)
			utilities := category.NewCategory("Utilities", category.TypeExpense)
			for _, c := range []*category.Category{dining, utilities} {
				if err := e.svc.Category.Create(t.Context(), c); err != nil {
					t.Fatal(err)
				}
			}
			coffee := category.NewSubcategory("Coffee", dining.ID, category.TypeExpense)
			if err := e.svc.Category.Create(t.Context(), coffee); err != nil {
				t.Fatal(err)
			}
			categoryIDs := map[string]types.ID{"Dining": dining.ID, "Dining:Coffee": coffee.ID, "Utilities": utilities.ID}

			// The rows on file in Checking. Each has an amount of its own, so a
			// repeat in the file matches only its row.
			shapeOf := map[types.ID]string{}
			day := openDate.AddDays(20)
			n := 3 + r.IntN(6)
			for k := range n {
				amount := types.MustNewMoney(fmt.Sprintf("%d.%02d", 10+k, r.IntN(100)))
				switch r.IntN(5) {
				case 0, 1:
					txn := transaction.NewTransaction(e.acct.ID, day, amount.Neg())
					if err := e.svc.Transaction.Create(t.Context(), txn); err != nil {
						t.Fatal(err)
					}
					shapeOf[txn.ID] = "plain"
				case 2:
					spec := transfer.Spec{FromAccountID: e.acct.ID, ToAccountID: savings.ID, Date: day, Amount: amount}
					if r.IntN(2) == 0 {
						spec.FromAccountID, spec.ToAccountID = savings.ID, e.acct.ID
					}
					res, err := e.svc.Transfer.Create(t.Context(), spec)
					if err != nil {
						t.Fatal(err)
					}
					leg, _ := res.LegForAccount(e.acct.ID)
					shapeOf[leg.RowID] = "transfer leg"
				case 3:
					parent := transaction.NewTransaction(e.acct.ID, day, amount.Neg())
					first := types.MustNewMoney("-1.00")
					lines := []*transaction.Split{transaction.NewSplit(parent.ID, dining.ID, first)}
					last := transaction.NewSplit(parent.ID, utilities.ID, amount.Neg().Sub(first))
					if r.IntN(2) == 0 {
						last.CategoryID = types.NilID
						last.TransferAccountID = types.NullableID{ID: savings.ID, Valid: true}
					}
					if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, append(lines, last)); err != nil {
						t.Fatal(err)
					}
					shapeOf[parent.ID] = "split parent"
				case 4:
					// A split parent in Savings whose transfer line puts its
					// counterpart in Checking.
					parent := transaction.NewTransaction(savings.ID, day, amount.Neg().Sub(types.MustNewMoney("1.00")))
					cat := transaction.NewSplit(parent.ID, dining.ID, types.MustNewMoney("-1.00"))
					line := transaction.NewSplit(parent.ID, types.NilID, amount.Neg())
					line.TransferAccountID = types.NullableID{ID: e.acct.ID, Valid: true}
					if err := e.svc.Transaction.CreateWithSplits(t.Context(), parent, []*transaction.Split{cat, line}); err != nil {
						t.Fatal(err)
					}
				}
			}
			onFile, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
			if err != nil {
				t.Fatal(err)
			}
			for i, txn := range onFile {
				if shapeOf[txn.ID] == "" {
					shapeOf[txn.ID] = "line counterpart"
				}
				switch r.IntN(4) {
				case 0:
					setRowField(t, e, txn.ID, "status", transaction.StatusCleared.String())
				case 1:
					setRowField(t, e, txn.ID, "status", transaction.StatusReconciled.String())
				}
				if r.IntN(2) == 0 {
					setRowField(t, e, txn.ID, "bank_reference_id", fmt.Sprintf("FIT-ON-%d", i))
				}
				if shapeOf[txn.ID] == "plain" && r.IntN(5) == 0 {
					setRowField(t, e, txn.ID, "status", transaction.StatusUncleared.String())
					if err := e.svc.Transaction.VoidTransaction(t.Context(), txn.ID); err != nil {
						t.Fatal(err)
					}
				}
			}
			before := ledgerState(t, e, e.acct.ID, savings.ID)
			onFile, err = e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
			if err != nil {
				t.Fatal(err)
			}

			// The file: repeats of rows on file, then new rows.
			var records []imexport.ImportRecord
			add := func(rec imexport.ImportRecord) {
				rec.Memo = fmt.Sprintf("imp-%d", len(records))
				rec.SourceLine = len(records) + 2
				records = append(records, rec)
			}
			for i, txn := range onFile {
				if r.IntN(3) == 0 {
					continue
				}
				rec := imexport.ImportRecord{Date: txn.Date, Amount: txn.Amount}
				ref := before[txn.ID].ref
				switch {
				case txn.IsVoid():
					if ref == "" {
						continue // a void row has no amount: only its bank reference ID finds it
					}
					rec.Amount = types.MustNewMoney("-3.00")
					rec.BankReferenceID = ref
				case ref != "" && r.IntN(2) == 0:
					rec.BankReferenceID = ref
				case r.IntN(2) == 0:
					rec.BankReferenceID = fmt.Sprintf("FIT-NEW-%d", i)
				}
				if rec.BankReferenceID == "" && r.IntN(4) == 0 {
					rec.Date = txn.Date.AddDays(5) // a low-confidence match: a review row
				}
				add(rec)
			}
			lineCategories := []string{"Dining", "Dining:Coffee", "Utilities", "Missing", "Dining:Missing", ""}
			for i := range 1 + r.IntN(5) {
				rec := imexport.ImportRecord{
					Date:   openDate.AddDays(r.IntN(40)),
					Amount: types.MustNewMoney(fmt.Sprintf("-%d.%02d", 500+i, r.IntN(100))),
				}
				switch r.IntN(4) {
				case 0:
					rec.Date = openDate.AddDays(-1 - r.IntN(5)) // before the account opens
				case 1, 2:
					first := types.MustNewMoney("-2.00")
					rec.Splits = []imexport.ImportSplit{
						{Category: lineCategories[r.IntN(len(lineCategories))], Amount: first, Memo: "first"},
						{Category: lineCategories[r.IntN(len(lineCategories))], Amount: rec.Amount.Sub(first), Memo: "rest"},
					}
					if r.IntN(4) == 0 {
						rec.Splits[1].TransferAccount = "Savings" // a transfer line, with or without a category
					}
				}
				add(rec)
			}
			r.Shuffle(len(records), func(i, j int) { records[i], records[j] = records[j], records[i] })
			handling := []imexport.DuplicateHandling{
				imexport.DuplicateHandlingNone, imexport.DuplicateHandlingSkip, imexport.DuplicateHandlingUpdate,
			}[r.IntN(3)]

			result, err := e.importer.PreviewRecords(t.Context(), &imexport.ParseResult{Records: records}, e.acct.ID,
				imexport.ImportOptions{DuplicateHandling: handling})
			if err != nil {
				t.Fatalf("PreviewRecords: %v", err)
			}

			// The model.
			var wantCreated, wantUpdated, wantUnchanged, wantSkipped, wantFailed int
			want := map[types.ID]rowState{}
			maps.Copy(want, before)
			created := map[string]imexport.ImportRecord{} // memo -> record of each row written
			for _, row := range result.Rows {
				rec := row.Record
				switch row.Action {
				case imexport.ImportActionSkip:
					wantSkipped++
					saw["a skipped row"]++
				case imexport.ImportActionNew, imexport.ImportActionReview:
					if row.Action == imexport.ImportActionReview {
						saw["a review row"]++
					}
					missing, transferLine := false, false
					for _, line := range rec.Splits {
						toSavings := line.TransferAccount != ""
						if _, ok := categoryIDs[line.Category]; !ok && (!toSavings || line.Category != "") {
							missing = true
						}
						if toSavings {
							transferLine = true
						}
					}
					switch {
					case rec.Date.Before(openDate):
						wantFailed++
						saw["a row before the account opens"]++
					case missing:
						wantFailed++
						saw["a split row with a line not on file"]++
					default:
						wantCreated++
						created[rec.Memo] = *rec
						if rec.IsSplit() {
							saw["a split row written"]++
						}
						if transferLine {
							saw["a split row with a transfer line"]++
						}
					}
				case imexport.ImportActionMatch:
					id := row.Match.MatchedTransaction.ID
					old := before[id]
					locked := old.status == transaction.StatusVoid || old.status == transaction.StatusReconciled
					next := old
					if !locked && old.status == transaction.StatusUncleared {
						next.status = transaction.StatusCleared
					}
					if !locked && old.ref == "" && rec.BankReferenceID != "" {
						next.ref = rec.BankReferenceID
						saw["a bank reference ID given to a row"]++
					}
					want[id] = next
					if next != old {
						wantUpdated++
						saw["a matched "+shapeOf[id]+" changed"]++
					} else {
						wantUnchanged++
						saw[fmt.Sprintf("a matched %s row left as it is", old.status)]++
					}
				}
			}

			err = e.importer.Execute(t.Context(), result, e.acct.ID)
			if !isRowsFailed(err, wantFailed) {
				t.Fatalf("Execute: %v, want %d rows failed (errors %q)", err, wantFailed, result.Errors)
			}
			if wantFailed > 0 {
				failed, _ := errors.AsType[*imexport.RowsFailedError](err)
				if failed.Total != len(result.Rows)-wantSkipped {
					t.Errorf("RowsFailedError.Total = %d, want %d", failed.Total, len(result.Rows)-wantSkipped)
				}
				saw["an Execute that returns an error"]++
			} else {
				saw["an Execute with no error"]++
			}
			if result.Created != wantCreated || result.Updated != wantUpdated || result.Unchanged != wantUnchanged ||
				result.Skipped != wantSkipped || result.Failed != wantFailed {
				t.Errorf("Created=%d Updated=%d Unchanged=%d Skipped=%d Failed=%d; want %d %d %d %d %d (errors %q)",
					result.Created, result.Updated, result.Unchanged, result.Skipped, result.Failed,
					wantCreated, wantUpdated, wantUnchanged, wantSkipped, wantFailed, result.Errors)
			}
			if sum := result.Created + result.Updated + result.Unchanged + result.Skipped + result.Failed; sum != len(result.Rows) {
				t.Errorf("the counts add up to %d, want %d rows", sum, len(result.Rows))
			}
			if len(result.Errors) != wantFailed {
				t.Errorf("Errors = %q, want %d", result.Errors, wantFailed)
			}

			// Each row on file is as the model says; the new rows are those written.
			after := ledgerState(t, e, e.acct.ID, savings.ID)
			for id, w := range want {
				if got := after[id]; got != w {
					t.Errorf("%s row %s:\n got %+v\nwant %+v", shapeOf[id], id, got, w)
				}
			}
			txns, err := e.svc.Transaction.ListByAccount(t.Context(), e.acct.ID)
			if err != nil {
				t.Fatal(err)
			}
			var memos []string
			for _, txn := range txns {
				if _, ok := before[txn.ID]; ok {
					continue
				}
				memos = append(memos, txn.Memo.String)
				rec, ok := created[txn.Memo.String]
				if !ok {
					t.Errorf("row %q was written, want it refused", txn.Memo.String)
					continue
				}
				if !txn.Amount.Equal(rec.Amount) || !txn.Date.Equal(rec.Date) {
					t.Errorf("row %q = %s on %s, want %s on %s", txn.Memo.String, txn.Amount, txn.Date, rec.Amount, rec.Date)
				}
				splits, err := e.svc.Transaction.GetSplits(t.Context(), txn.ID)
				if err != nil {
					t.Fatal(err)
				}
				if len(splits) != len(rec.Splits) {
					t.Errorf("row %q has %d splits, want %d", txn.Memo.String, len(splits), len(rec.Splits))
					continue
				}
				for i, s := range splits {
					line := rec.Splits[slices.IndexFunc(rec.Splits, func(l imexport.ImportSplit) bool { return l.Memo == s.Memo.String })]
					if s.CategoryID != categoryIDs[line.Category] || !s.Amount.Equal(line.Amount) {
						t.Errorf("row %q split %d = %s %s, want %s %s", txn.Memo.String, i, s.CategoryID, s.Amount, line.Category, line.Amount)
					}
					if (line.TransferAccount != "") != s.TransferAccountID.Valid {
						t.Errorf("row %q split %d: transfer target %v, want %q", txn.Memo.String, i, s.TransferAccountID, line.TransferAccount)
					}
				}
				if rec.IsSplit() && txn.CategoryID.Valid {
					t.Errorf("split row %q has a category of its own", txn.Memo.String)
				}
			}
			if len(memos) != wantCreated {
				t.Errorf("new rows = %q, want %d", memos, wantCreated)
			}
		})
	}
	for _, name := range []string{
		"a matched plain changed", "a matched transfer leg changed", "a matched split parent changed",
		"a matched line counterpart changed", "a matched reconciled row left as it is",
		"a matched void row left as it is", "a matched cleared row left as it is",
		"a bank reference ID given to a row", "a skipped row", "a review row",
		"a row before the account opens", "a split row with a line not on file", "a split row written",
		"a split row with a transfer line",
		"an Execute that returns an error", "an Execute with no error",
	} {
		if saw[name] == 0 {
			t.Errorf("no case had %s", name)
		}
	}
}
