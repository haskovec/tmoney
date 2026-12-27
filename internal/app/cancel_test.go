package app

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/ctxtest"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/scheduled"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// cancelCase is one operation on a ledger that a cancel can reach.
type cancelCase struct {
	// run does the operation. It returns how much of it the operation says
	// that it did, of total, and its error.
	run func(ctx context.Context) (done int, err error)
	// onFile returns how much of the operation the file holds.
	onFile func(t *testing.T) int
	total  int
	// steps is true when the operation saves one part after the other, so
	// that a cancel can leave the first parts. Else it is all or nothing.
	steps bool
}

// TestCancel_SaysWhatItSaved puts a cancel between any two steps of each
// operation that uses more than one database transaction. The operation must
// report exactly what the file holds: a merge and an account delete are done
// or not done, and an auto-post, a link and an import keep the parts before
// the cancel and report the cancel once.
func TestCancel_SaysWhatItSaved(t *testing.T) {
	t.Parallel()
	for name, setup := range map[string]func(t *testing.T) cancelCase{
		"category merge": cancelMerge,
		"account delete": cancelAccountDelete,
		"auto-post":      cancelAutoPost,
		"link transfers": cancelLink,
		"import":         cancelImport,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			partial := false
			for n := 1; ; n++ {
				if n > 60 {
					t.Fatal("the operation never ran to its end")
				}
				c := setup(t)
				ctx := ctxtest.CancelAtCheck(t, n)
				done, err := c.run(ctx)
				if got := c.onFile(t); got != done {
					t.Fatalf("cancel at check %d: the file has %d of %d, the operation reports %d (%v)", n, got, c.total, done, err)
				}
				if (err == nil) != (done == c.total) {
					t.Fatalf("cancel at check %d: %d of %d done with the error %v", n, done, c.total, err)
				}
				if err != nil && (!errors.Is(err, context.Canceled) || strings.Count(err.Error(), context.Canceled.Error()) != 1) {
					t.Fatalf("cancel at check %d: error = %v, want context.Canceled, once", n, err)
				}
				if done > 0 && done < c.total {
					partial = true
				}
				if err == nil {
					break
				}
			}
			if want := setup(t).steps; partial != want {
				t.Errorf("a cancel left a part of the operation: %v, want %v", partial, want)
			}
		})
	}
}

func cancelMerge(t *testing.T) cancelCase {
	e := newCurrencyEnv(t)
	checking := e.account(t, account.TypeChecking, "USD")
	target := category.NewCategory("Food", category.TypeExpense)
	if err := e.svc.Category.Create(t.Context(), target); err != nil {
		t.Fatal(err)
	}
	row := transaction.NewTransaction(checking.ID, curOpen, types.MustNewMoney("-5.00"))
	row.SetCategory(e.groceries.ID)
	if err := e.svc.Transaction.Create(t.Context(), row); err != nil {
		t.Fatal(err)
	}
	return cancelCase{
		run: func(ctx context.Context) (int, error) {
			if err := e.svc.Category.MergeCategories(ctx, e.groceries.ID, target.ID); err != nil {
				return 0, err
			}
			return 2, nil
		},
		// One for the row that moved, and one for the category that went.
		onFile: func(t *testing.T) int {
			n := 0
			got, err := e.svc.Transaction.GetByID(t.Context(), row.ID)
			if err != nil {
				t.Fatal(err)
			}
			if got.CategoryID.ID == target.ID {
				n++
			}
			return n + gone(t, func() error { _, err := e.svc.Category.GetByID(t.Context(), e.groceries.ID); return err })
		},
		total: 2,
	}
}

func cancelAccountDelete(t *testing.T) cancelCase {
	e := newCurrencyEnv(t)
	a := account.NewAccount("Maple Checking", account.TypeChecking, "USD", types.ZeroMoney, curOpen)
	if err := e.svc.Account.Create(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	if _, err := e.db.Conn().ExecContext(t.Context(), `INSERT INTO reconciliation_sessions
		(id, account_id, statement_date, statement_balance, status) VALUES (?, ?, ?, 0, 'completed')`,
		types.NewID(), a.ID, curOpen); err != nil {
		t.Fatal(err)
	}
	return cancelCase{
		run: func(ctx context.Context) (int, error) {
			if err := e.svc.Account.Delete(ctx, a.ID); err != nil {
				return 0, err
			}
			return 2, nil
		},
		onFile: func(t *testing.T) int {
			var sessions int
			if err := e.db.Conn().QueryRowContext(t.Context(), `SELECT count(*) FROM reconciliation_sessions`).Scan(&sessions); err != nil {
				t.Fatal(err)
			}
			return 1 - sessions + gone(t, func() error { _, err := e.svc.Account.GetByID(t.Context(), a.ID); return err })
		},
		total: 2,
	}
}

func cancelAutoPost(t *testing.T) cancelCase {
	e := newCurrencyEnv(t)
	checking := e.account(t, account.TypeChecking, "USD")
	const schedules = 3
	for range schedules {
		st := scheduled.NewTransactionWithAmount(checking.ID, scheduled.FrequencyMonthly, types.Today(), types.MustNewMoney("-7.00"))
		st.AutoPost = true
		if err := e.svc.Scheduled.Create(t.Context(), st); err != nil {
			t.Fatal(err)
		}
	}
	return cancelCase{
		run: func(ctx context.Context) (int, error) {
			summary, err := e.svc.Scheduled.AutoPost(ctx)
			if summary == nil {
				return 0, err
			}
			if len(summary.Results) != summary.PostedCount {
				t.Errorf("%d results for %d posts: the undo does not reach each post", len(summary.Results), summary.PostedCount)
			}
			return summary.PostedCount, err
		},
		onFile: func(t *testing.T) int { return e.rows(t, checking.ID) },
		total:  schedules,
		steps:  true,
	}
}

func cancelLink(t *testing.T) cancelCase {
	e := newCurrencyEnv(t)
	from, to := e.account(t, account.TypeChecking, "USD"), e.account(t, account.TypeSavings, "USD")
	const pairs = 3
	for i := range pairs {
		amount := types.MustNewMoney(fmt.Sprintf("%d.00", 10+i))
		for _, row := range []*transaction.Transaction{
			transaction.NewTransaction(from.ID, curOpen, amount.Neg()),
			transaction.NewTransaction(to.ID, curOpen, amount),
		} {
			if err := e.svc.Transaction.Create(t.Context(), row); err != nil {
				t.Fatal(err)
			}
		}
	}
	found, err := e.svc.TransferLink.FindUnlinked(t.Context(), 3)
	if err != nil || len(found.Clean) != pairs {
		t.Fatalf("FindUnlinked() = %d pairs, %v; want %d", len(found.Clean), err, pairs)
	}
	return cancelCase{
		run: func(ctx context.Context) (int, error) {
			linked, errs := e.svc.TransferLink.Link(ctx, found.Clean)
			return linked, errors.Join(errs...)
		},
		onFile: func(t *testing.T) int {
			var n int
			if err := e.db.Conn().QueryRowContext(t.Context(), `SELECT count(DISTINCT transfer_id) FROM transactions WHERE transfer_id IS NOT NULL`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		total: pairs,
		steps: true,
	}
}

func cancelImport(t *testing.T) cancelCase {
	e := newCurrencyEnv(t)
	checking := e.account(t, account.TypeChecking, "USD")
	importer := imexport.NewImportService(
		imexport.NewServiceAccountResolver(e.svc.Account),
		imexport.NewServiceCategoryResolver(e.svc.Category),
		imexport.NewServicePayeeFinder(e.svc.Payee),
		imexport.NewServiceTransactionStore(e.svc.Transaction, e.svc.Payee),
		imexport.NewServiceTransactionCreator(e.db, e.svc.Transaction, e.svc.Payee, e.svc.Transfer),
	)
	const rows = 3
	csv := "Date,Payee,Amount\n"
	for i := range rows {
		csv += fmt.Sprintf("%s,Contoso Shop %d,-%d.00\n", curOpen.AddDays(1), i, 10+i)
	}
	preview, err := importer.Preview(t.Context(), strings.NewReader(csv), imexport.FormatCSV, checking.ID, imexport.ImportOptions{})
	if err != nil || len(preview.Rows) != rows {
		t.Fatalf("Preview() = %+v, %v; want %d rows", preview, err, rows)
	}
	return cancelCase{
		run: func(ctx context.Context) (int, error) {
			err := importer.Execute(ctx, preview, checking.ID)
			if preview.Failed != 0 || len(preview.Errors) != 0 {
				t.Errorf("a cancel counted %d rows as failed: %v", preview.Failed, preview.Errors)
			}
			return preview.Created, err
		},
		onFile: func(t *testing.T) int { return e.rows(t, checking.ID) },
		total:  rows,
		steps:  true,
	}
}

// rows counts the rows of an account.
func (e *currencyEnv) rows(t *testing.T, id types.ID) int {
	t.Helper()
	all, err := e.svc.Transaction.ListByAccount(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	return len(all)
}

// gone returns 1 when read finds no record, and 0 when it finds one.
func gone(t *testing.T, read func() error) int {
	t.Helper()
	err := read()
	if _, notFound := errors.AsType[*dberrors.NotFoundError](err); notFound {
		return 1
	}
	if err != nil {
		t.Fatal(err)
	}
	return 0
}
