package transfer

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// The tests in this file walk every state in a small, finite space, as the
// tests in verb_guards_test.go do. The cases share one database, and each case
// makes its own two rows.

// rowKind is the state of a row that LinkExisting is handed.
type rowKind int

const (
	rowPlain rowKind = iota
	rowReconciled
	rowBeforeOpening
	rowVoid
	rowTransferLeg
	rowSplitCounterpart
	rowSplitParent
	rowInvestmentAccount
	rowClosedAccount
)

var rowKinds = []rowKind{
	rowPlain, rowReconciled, rowBeforeOpening, rowVoid, rowTransferLeg,
	rowSplitCounterpart, rowSplitParent, rowInvestmentAccount, rowClosedAccount,
}

func (k rowKind) String() string {
	return [...]string{
		"plain", "reconciled", "before-opening", "void", "transfer-leg",
		"split-counterpart", "split-parent", "investment-account", "closed-account",
	}[k]
}

// linkSide holds the accounts of one side of a link: the From side sends money
// (sign -1) and the To side receives it (sign +1). The two sides have their own
// accounts, so a refusal of one side's row is never a same-account refusal.
type linkSide struct {
	sign       string // "-" or ""
	regular    *account.Account
	investment *account.Account
	closed     *account.Account
}

// linkFixture is the harness plus the accounts and categories the link tests
// share.
type linkFixture struct {
	*harness
	from, to linkSide
	// third is the other account of a transfer that a row is a leg of, and the
	// account of the parent of a split line whose counterpart a row is.
	third  *account.Account
	salary *category.Category
}

func newLinkFixture(t *testing.T) *linkFixture {
	t.Helper()
	h := newHarness(t)
	open := types.NewDate(2000, time.January, 1)
	f := &linkFixture{
		harness: h,
		from: linkSide{
			sign: "-", regular: h.checking, investment: h.brokerage,
			closed: h.newAccount("Old Checking", account.TypeChecking, "0.00", open),
		},
		to: linkSide{
			sign: "", regular: h.savings, investment: h.ira,
			closed: h.newAccount("Old Savings", account.TypeSavings, "0.00", open),
		},
		third:  h.newAccount("Credit Union", account.TypeChecking, "1000.00", open),
		salary: h.newCategory("Salary", category.TypeIncome),
	}
	h.closeAccount(f.from.closed)
	h.closeAccount(f.to.closed)
	return f
}

// newRow writes a plain row straight through the repository, which checks no
// date, status or account rule, so a test can make any state that a database
// can hold.
func (f *linkFixture) newRow(acct *account.Account, date types.Date, amount string, edit func(*transaction.Transaction)) types.ID {
	f.t.Helper()
	row := transaction.NewTransaction(acct.ID, date, types.MustNewMoney(amount))
	if edit != nil {
		edit(row)
	}
	if err := f.txnRepo.Create(context.Background(), row); err != nil {
		f.t.Fatalf("setup: create row in %q: %v", acct.Name, err)
	}
	return row.ID
}

// makeRow makes a row of kind on side, for an amount of 100.00 that goes the
// side's way, and returns its ID.
func (f *linkFixture) makeRow(side linkSide, kind rowKind) types.ID {
	f.t.Helper()
	amount := side.sign + "100.00"
	switch kind {
	case rowPlain:
		return f.newRow(side.regular, testDate(), amount, nil)
	case rowReconciled:
		return f.newRow(side.regular, testDate(), amount, func(r *transaction.Transaction) {
			r.Status = transaction.StatusReconciled
		})
	case rowBeforeOpening:
		return f.newRow(side.regular, types.NewDate(1999, time.June, 1), amount, nil)
	case rowVoid:
		id := f.newRow(side.regular, testDate(), amount, nil)
		if err := f.txnSvc.VoidTransaction(context.Background(), id); err != nil {
			f.t.Fatalf("setup: void row: %v", err)
		}
		return id
	case rowTransferLeg:
		// The leg in side.regular: the From leg when it sends, the To leg when
		// it receives.
		if side.sign == "-" {
			_, leg, _ := f.seed(side.regular, f.third, "100.00", "", types.NullableID{})
			return leg
		}
		_, _, leg := f.seed(f.third, side.regular, "100.00", "", types.NullableID{})
		return leg
	case rowSplitCounterpart:
		return f.splitCounterpart(side)
	case rowSplitParent:
		parent := transaction.NewTransaction(side.regular.ID, testDate(), types.MustNewMoney(amount))
		lines := []*transaction.Split{
			transaction.NewSplit(parent.ID, f.salary.ID, types.MustNewMoney(side.sign+"60.00")),
			transaction.NewSplit(parent.ID, f.salary.ID, types.MustNewMoney(side.sign+"40.00")),
		}
		if err := f.txnSvc.CreateWithSplits(context.Background(), parent, lines); err != nil {
			f.t.Fatalf("setup: create split parent: %v", err)
		}
		return parent.ID
	case rowInvestmentAccount:
		return f.newRow(side.investment, testDate(), amount, nil)
	case rowClosedAccount:
		return f.newRow(side.closed, testDate(), amount, nil)
	}
	f.t.Fatalf("setup: unknown row kind %d", kind)
	return types.NilID
}

// splitCounterpart makes a split in the third account whose transfer line
// targets side.regular, and returns the counterpart row in side.regular. The
// counterpart's amount is the opposite of the line's.
func (f *linkFixture) splitCounterpart(side linkSide) types.ID {
	f.t.Helper()
	line := types.MustNewMoney(side.sign + "100.00").Neg()
	earnings := types.MustNewMoney("500.00")
	parent := transaction.NewTransaction(f.third.ID, testDate(), earnings.Add(line))
	xfer := transaction.NewSplit(parent.ID, f.salary.ID, line)
	xfer.TransferAccountID = types.NullableID{ID: side.regular.ID, Valid: true}
	lines := []*transaction.Split{transaction.NewSplit(parent.ID, f.salary.ID, earnings), xfer}
	if err := f.txnSvc.CreateWithSplits(context.Background(), parent, lines); err != nil {
		f.t.Fatalf("setup: create split with a transfer line: %v", err)
	}
	splits, err := f.txnSvc.GetSplits(context.Background(), parent.ID)
	if err != nil {
		f.t.Fatalf("setup: GetSplits: %v", err)
	}
	for _, s := range splits {
		if !s.TransferID.Valid {
			continue
		}
		legs, err := f.txnRepo.ListByTransferID(context.Background(), s.TransferID.ID)
		if err != nil || len(legs) != 1 {
			f.t.Fatalf("setup: counterpart of the transfer line: %d rows, %v", len(legs), err)
		}
		return legs[0].ID
	}
	f.t.Fatalf("setup: the split has no transfer line")
	return types.NilID
}

// dumpLedger writes out every column of every row and split, except the rows
// named in skip and their splits, so a test can tell whether a call wrote
// anything.
func (f *linkFixture) dumpLedger(skip ...types.ID) string {
	f.t.Helper()
	skipped := make(map[string]bool, len(skip))
	for _, id := range skip {
		skipped[id.String()] = true
	}
	var b strings.Builder
	for _, query := range []string{
		`SELECT CAST(id AS VARCHAR), * FROM transactions ORDER BY id`,
		`SELECT CAST(transaction_id AS VARCHAR), * FROM transaction_splits ORDER BY id`,
	} {
		rows, err := f.db.Conn().QueryContext(context.Background(), query)
		if err != nil {
			f.t.Fatalf("dump ledger: %v", err)
		}
		cols, err := rows.Columns()
		if err != nil {
			f.t.Fatalf("dump ledger: %v", err)
		}
		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				f.t.Fatalf("dump ledger: %v", err)
			}
			if owner, _ := vals[0].(string); skipped[owner] {
				continue
			}
			fmt.Fprintln(&b, vals...)
		}
		if err := rows.Err(); err != nil {
			f.t.Fatalf("dump ledger: %v", err)
		}
		_ = rows.Close()
	}
	return b.String()
}

// refusal is the error a case expects: nil for a link that succeeds.
type refusal func(err error) bool

func notLinkable(rowID types.ID, reason string) refusal {
	return func(err error) bool {
		got, ok := errors.AsType[*NotLinkableError](err)
		return ok && got.RowID == rowID && got.Reason == reason
	}
}

func closedRefusal(acct *account.Account) refusal {
	return func(err error) bool {
		got, ok := errors.AsType[*account.AccountClosedError](err)
		return ok && got.ID == acct.ID.String()
	}
}

// rowRefusal is the refusal that a row of kind on side gets, or nil.
func rowRefusal(side linkSide, kind rowKind, rowID types.ID) refusal {
	switch kind {
	case rowVoid:
		return notLinkable(rowID, reasonVoid)
	case rowTransferLeg, rowSplitCounterpart:
		return notLinkable(rowID, reasonAlreadyTransfer)
	case rowSplitParent:
		return notLinkable(rowID, reasonHasSplits)
	case rowInvestmentAccount:
		return notLinkable(rowID, reasonInvestmentAccount)
	case rowClosedAccount:
		return closedRefusal(side.closed)
	default:
		return nil
	}
}

// TestLinkExisting_RowGuards_Property links each pair of row states, From side
// by To side. A row that cannot be a transfer leg is refused, the From row's
// refusal first, and a refused link writes nothing: no row of another transfer
// loses its partner. A link that succeeds gives a bank↔bank transfer of the two
// rows, each with its own date and status, that the other verbs can change
// unless a leg is reconciled.
func TestLinkExisting_RowGuards_Property(t *testing.T) {
	t.Parallel()
	f := newLinkFixture(t)
	for _, fromKind := range rowKinds {
		for _, toKind := range rowKinds {
			t.Run(fromKind.String()+"→"+toKind.String(), func(t *testing.T) {
				defer f.bind(t)()
				fromID := f.makeRow(f.from, fromKind)
				toID := f.makeRow(f.to, toKind)
				want := rowRefusal(f.from, fromKind, fromID)
				if want == nil {
					want = rowRefusal(f.to, toKind, toID)
				}
				fromRow, toRow := f.getRow(fromID), f.getRow(toID)
				before := f.dumpLedger()
				others := f.dumpLedger(fromID, toID)

				transferID, err := f.svc.LinkExisting(t.Context(), fromID, toID)

				if want != nil {
					if !want(err) {
						t.Fatalf("LinkExisting = %T (%v), want the %s/%s refusal", err, err, fromKind, toKind)
					}
					if after := f.dumpLedger(); after != before {
						t.Errorf("a refused link wrote:\nbefore:\n%s\nafter:\n%s", before, after)
					}
					return
				}
				if err != nil {
					t.Fatalf("LinkExisting: %v", err)
				}
				got := getTransfer(t, f.harness, transferID)
				assertLinked(t, got, fromRow, toRow, types.NullableID{})
				if after := f.dumpLedger(fromID, toID); after != others {
					t.Errorf("the link changed a row it did not link:\nbefore:\n%s\nafter:\n%s", others, after)
				}
				reconciled := fromRow.IsReconciled() || toRow.IsReconciled()
				if err := checkMutable(got); (err == nil) == reconciled {
					t.Errorf("checkMutable on the linked transfer = %v, want an error only for a reconciled leg", err)
				}
			})
		}
	}
}

func (f *linkFixture) getRow(id types.ID) *transaction.Transaction {
	f.t.Helper()
	row, err := f.txnRepo.GetByID(context.Background(), id)
	if err != nil {
		f.t.Fatalf("get row %s: %v", id, err)
	}
	return row
}

// assertLinked checks that got is the bank↔bank transfer of the two rows,
// oriented by the sign of their amounts, with each leg's own date and status
// and the category want on both legs.
func assertLinked(t *testing.T, got *Transfer, a, b *transaction.Transaction, want types.NullableID) {
	t.Helper()
	out, in := a, b
	if b.Amount.IsNegative() {
		out, in = b, a
	}
	if got.Kind != KindRegToReg || got.Shape != ShapeWhole || got.Movement != MovementCash {
		t.Errorf("linked transfer is %s/%v/%v, want a whole bank↔bank cash transfer", got.Kind, got.Shape, got.Movement)
	}
	if got.From.RowID != out.ID || got.To.RowID != in.ID {
		t.Errorf("legs = %s→%s, want %s→%s", got.From.RowID, got.To.RowID, out.ID, in.ID)
	}
	if !got.Amount.Equal(in.Amount) {
		t.Errorf("amount = %s, want %s", got.Amount.String(), in.Amount.String())
	}
	for _, pair := range []struct {
		leg Leg
		row *transaction.Transaction
	}{{got.From, out}, {got.To, in}} {
		if pair.leg.Status != pair.row.Status || !pair.leg.Date.Equal(pair.row.Date) {
			t.Errorf("leg %s is %s on %s, want %s on %s", pair.leg.RowID,
				pair.leg.Status, pair.leg.Date, pair.row.Status, pair.row.Date)
		}
		if !sameCategory(pair.leg.CategoryID, want) {
			t.Errorf("leg %s category = %v, want %v", pair.leg.RowID, pair.leg.CategoryID, want)
		}
	}
}

// amountCase is the pair of amounts that a link is handed.
type amountCase struct {
	name     string
	from, to string
	want     func(err error) bool // nil: the amounts make a transfer
}

// catCase is the category of a row.
type catCase int

const (
	catNone catCase = iota
	catBills
	catGroceries
	catSystem
)

func (c catCase) String() string {
	return [...]string{"none", "bills", "groceries", "system"}[c]
}

// TestLinkExisting_AmountsAndCategories_Property links two plain rows with each
// pair of amounts and each pair of row categories. A row with a system category
// is refused, the From row first. The amounts must be non-zero, equal and
// opposite, in either order. The pair gets one category on both legs: the
// outflow row's when it has one, else the inflow row's. A refused link writes
// nothing.
func TestLinkExisting_AmountsAndCategories_Property(t *testing.T) {
	t.Parallel()
	f := newLinkFixture(t)
	cats := map[catCase]types.NullableID{
		catNone:      {},
		catBills:     {ID: f.newCategory("Bills", category.TypeExpense).ID, Valid: true},
		catGroceries: {ID: f.newCategory("Groceries", category.TypeExpense).ID, Valid: true},
		catSystem:    {ID: f.systemCategory().ID, Valid: true},
	}
	amounts := []amountCase{
		{name: "opposite", from: "-100.00", to: "100.00"},
		{name: "reversed", from: "100.00", to: "-100.00"},
		{name: "mismatch", from: "-100.00", to: "90.00", want: isA[*UnmatchedAmountsError]},
		{name: "same-sign", from: "-100.00", to: "-100.00", want: isA[*UnmatchedAmountsError]},
		{name: "zero", from: "0.00", to: "0.00", want: isA[*InvalidAmountError]},
	}
	rowCats := []catCase{catNone, catBills, catGroceries, catSystem}

	for _, amt := range amounts {
		for _, fromCat := range rowCats {
			for _, toCat := range rowCats {
				t.Run(fmt.Sprintf("%s/%s+%s", amt.name, fromCat, toCat), func(t *testing.T) {
					defer f.bind(t)()
					withCat := func(c catCase) func(*transaction.Transaction) {
						return func(r *transaction.Transaction) { r.CategoryID = cats[c] }
					}
					fromID := f.newRow(f.checking, testDate(), amt.from, withCat(fromCat))
					toID := f.newRow(f.savings, testDate(), amt.to, withCat(toCat))
					fromRow, toRow := f.getRow(fromID), f.getRow(toID)

					// The model of linkCategory: the outflow row's category,
					// else the inflow row's.
					outCat, inCat := fromCat, toCat
					if toRow.Amount.IsNegative() {
						outCat, inCat = toCat, fromCat
					}
					shared := outCat
					if shared == catNone {
						shared = inCat
					}
					want := amt.want
					if fromCat == catSystem || toCat == catSystem {
						want = isA[*transaction.SystemCategoryTransferError]
					}

					before := f.dumpLedger()
					transferID, err := f.svc.LinkExisting(t.Context(), fromID, toID)
					if want != nil {
						if !want(err) {
							t.Fatalf("LinkExisting = %T (%v), want a refusal", err, err)
						}
						if after := f.dumpLedger(); after != before {
							t.Errorf("a refused link wrote:\nbefore:\n%s\nafter:\n%s", before, after)
						}
						return
					}
					if err != nil {
						t.Fatalf("LinkExisting: %v", err)
					}
					assertLinked(t, getTransfer(t, f.harness, transferID), fromRow, toRow, cats[shared])
				})
			}
		}
	}
}

// sameCategory reports whether two rows carry the same category, or both none.
func sameCategory(a, b types.NullableID) bool {
	if a.Valid != b.Valid {
		return false
	}
	return !a.Valid || a.ID == b.ID
}

// systemCategory returns the Value Adjustment system category, made if the
// database does not have it.
func (h *harness) systemCategory() *category.Category {
	h.t.Helper()
	cat, err := h.categoryRepo.GetByName(h.t.Context(), category.ValueAdjustmentCategoryName, nil)
	if err == nil {
		return cat
	}
	if _, ok := errors.AsType[*dberrors.NotFoundError](err); !ok {
		h.t.Fatalf("setup: look up %q: %v", category.ValueAdjustmentCategoryName, err)
	}
	cat = category.NewSystemCategory(category.ValueAdjustmentCategoryName, category.TypeExpense)
	if err := h.categoryRepo.Create(h.t.Context(), cat); err != nil {
		h.t.Fatalf("setup: create %q: %v", category.ValueAdjustmentCategoryName, err)
	}
	return cat
}
