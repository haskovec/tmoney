package transaction_test

import (
	"cmp"
	"fmt"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"testing/quick"

	"github.com/alpacahq/alpacadecimal"
	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// searchFixture is a file with one account and the categories Food, Travel
// and 100% Fun.
type searchFixture struct {
	database *db.DB
	txns     *transaction.Repository
	splits   *transaction.SplitRepository
	acct     *account.Account
	cats     map[string]types.ID
}

func newSearchFixture(t *testing.T) searchFixture {
	t.Helper()
	database := dbtest.New(t)
	f := searchFixture{
		database: database,
		txns:     transaction.NewRepository(database),
		splits:   transaction.NewSplitRepository(database),
		acct:     account.NewAccount("Checking", account.TypeChecking, "USD", types.ZeroMoney, types.NewDate(2024, 1, 1)),
		cats:     map[string]types.ID{},
	}
	if err := account.NewRepository(database).Create(f.acct); err != nil {
		t.Fatalf("create account: %v", err)
	}
	for _, name := range []string{"Food", "Travel", "100% Fun"} {
		c := category.NewCategory(name, category.TypeExpense)
		if err := category.NewRepository(database).Create(c); err != nil {
			t.Fatalf("create category %s: %v", name, err)
		}
		f.cats[name] = c.ID
	}
	return f
}

// add writes a transaction for amount on day of January 2024.
func (f searchFixture) add(t *testing.T, day int, amount, memo string) *transaction.Transaction {
	t.Helper()
	txn := transaction.NewTransaction(f.acct.ID, types.NewDate(2024, 1, day), types.MustNewMoney(amount))
	if memo != "" {
		txn.SetMemo(memo)
	}
	if err := f.txns.Create(txn); err != nil {
		t.Fatalf("create transaction: %v", err)
	}
	return txn
}

// addLine writes a split line of txn.
func (f searchFixture) addLine(t *testing.T, txn *transaction.Transaction, cat, amount, memo string) {
	t.Helper()
	line := transaction.NewSplitWithMemo(txn.ID, f.cats[cat], types.MustNewMoney(amount), memo)
	if err := f.splits.Create(line); err != nil {
		t.Fatalf("create split line: %v", err)
	}
}

// search returns the IDs that Search finds, in its order.
func (f searchFixture) search(t *testing.T, c transaction.SearchCriteria) []types.ID {
	t.Helper()
	found, err := f.txns.Search(c)
	if err != nil {
		t.Fatalf("Search(%+v): %v", c, err)
	}
	ids := make([]types.ID, len(found))
	for i, txn := range found {
		ids[i] = txn.ID
	}
	return ids
}

// A split transaction has its categories and most of its memos on its lines.
func TestSearch_MatchesSplitLines(t *testing.T) {
	f := newSearchFixture(t)
	split := f.add(t, 10, "-30.00", "")
	f.addLine(t, split, "Food", "-10.00", "bread")
	f.addLine(t, split, "Food", "-15.00", "breadsticks")
	f.addLine(t, split, "Travel", "-5.00", "")
	f.add(t, 11, "-7.00", "bus")

	for name, tc := range map[string]struct {
		criteria transaction.SearchCriteria
		want     []types.ID
	}{
		"category of two lines":           {transaction.SearchCriteria{CategoryName: "food"}, []types.ID{split.ID}},
		"category of the last line":       {transaction.SearchCriteria{CategoryName: "TRAV"}, []types.ID{split.ID}},
		"memo of two lines":               {transaction.SearchCriteria{Memo: "BREAD"}, []types.ID{split.ID}},
		"memo and category on two lines":  {transaction.SearchCriteria{Memo: "bread", CategoryName: "Travel"}, []types.ID{split.ID}},
		"category that no line has":       {transaction.SearchCriteria{CategoryName: "Fun"}, []types.ID{}},
		"memo of a different transaction": {transaction.SearchCriteria{Memo: "bus", CategoryName: "Food"}, []types.ID{}},
	} {
		if got := f.search(t, tc.criteria); !slices.Equal(got, tc.want) {
			t.Errorf("%s: found %v, want %v", name, got, tc.want)
		}
	}
}

// An amount keeps 4 decimal places, so an amount limit must too.
func TestSearch_AmountLimitKeepsAllPlaces(t *testing.T) {
	f := newSearchFixture(t)
	low := f.add(t, 1, "1.2344", "")
	high := f.add(t, 2, "1.2345", "")

	for _, tc := range []struct {
		minimum, maximum string
		want             []types.ID
	}{
		{"1.2344", "", []types.ID{high.ID, low.ID}},
		{"1.2345", "", []types.ID{high.ID}},
		{"1.2346", "", []types.ID{}},
		{"", "1.2345", []types.ID{high.ID, low.ID}},
		{"", "1.2344", []types.ID{low.ID}},
		{"", "1.2343", []types.ID{}},
		// Limits with more places than an amount.
		{"1.23441", "", []types.ID{high.ID}},
		{"", "1.23449", []types.ID{low.ID}},
		// A limit larger than any amount.
		{"", "100000000000000000000", []types.ID{high.ID, low.ID}},
	} {
		var c transaction.SearchCriteria
		if tc.minimum != "" {
			m := types.MustNewMoney(tc.minimum)
			c.MinAmount = &m
		}
		if tc.maximum != "" {
			m := types.MustNewMoney(tc.maximum)
			c.MaxAmount = &m
		}
		if got := f.search(t, c); !slices.Equal(got, tc.want) {
			t.Errorf("min %q max %q: found %v, want %v", tc.minimum, tc.maximum, got, tc.want)
		}
	}
}

// The search text is plain text: % and _ are not wildcards.
func TestSearch_TextIsNotAPattern(t *testing.T) {
	f := newSearchFixture(t)
	percent := f.add(t, 1, "-1.00", "50% off")
	f.add(t, 2, "-1.00", "500 off")

	if got := f.search(t, transaction.SearchCriteria{Memo: "50% o"}); !slices.Equal(got, []types.ID{percent.ID}) {
		t.Errorf("memo %q: found %v, want only %v", "50% o", got, percent.ID)
	}
	if got := f.search(t, transaction.SearchCriteria{Memo: "_"}); len(got) != 0 {
		t.Errorf("memo %q: found %v, want none", "_", got)
	}
}

// searchRow is what the property test knows about one stored transaction.
type searchRow struct {
	txn               *transaction.Transaction
	payee             string
	categories, memos []string // of the transaction and of its lines
}

// matches is Search written as a plain filter.
func (r searchRow) matches(c transaction.SearchCriteria) bool {
	has := func(texts []string, part string) bool {
		return part == "" || slices.ContainsFunc(texts, func(s string) bool {
			return strings.Contains(strings.ToLower(s), strings.ToLower(part))
		})
	}
	return has([]string{r.payee}, c.PayeeName) && has(r.categories, c.CategoryName) && has(r.memos, c.Memo) &&
		(c.StartDate == nil || !r.txn.Date.Before(*c.StartDate)) &&
		(c.EndDate == nil || !r.txn.Date.After(*c.EndDate)) &&
		(c.MinAmount == nil || r.txn.Amount.Cmp(*c.MinAmount) >= 0) &&
		(c.MaxAmount == nil || r.txn.Amount.Cmp(*c.MaxAmount) <= 0)
}

// Search finds the same transactions as a filter in memory, each one once,
// newest first.
func TestSearch_EqualsFilterInMemory_Property(t *testing.T) {
	f := newSearchFixture(t)
	rng := rand.New(rand.NewSource(6))
	pick := func(from ...string) string { return from[rng.Intn(len(from))] }
	// Amounts next to each other in the 4th place, so a rounded limit shows.
	amount := func() types.Money { return types.NewMoneyFromDecimal(alpacadecimal.New(int64(rng.Intn(41)-20), -4)) }

	payees := map[string]types.ID{}
	for _, name := range []string{"Corner Shop", "Bus Co"} {
		p := payee.NewPayee(name)
		if err := payee.NewRepository(f.database).Create(p); err != nil {
			t.Fatalf("create payee: %v", err)
		}
		payees[name] = p.ID
	}

	var rows []searchRow
	for range 60 {
		txn := transaction.NewTransaction(f.acct.ID, types.NewDate(2024, 1, 1+rng.Intn(9)), amount())
		row := searchRow{txn: txn, payee: pick("", "Corner Shop", "Bus Co")}
		if row.payee != "" {
			txn.SetPayee(payees[row.payee])
		}
		if memo := pick("", "bread", "50% Off"); memo != "" {
			txn.SetMemo(memo)
			row.memos = append(row.memos, memo)
		}
		lines := rng.Intn(4)
		if cat := pick("", "Food", "Travel"); lines == 0 && cat != "" {
			txn.SetCategory(f.cats[cat])
			row.categories = append(row.categories, cat)
		}
		if err := f.txns.Create(txn); err != nil {
			t.Fatalf("create transaction: %v", err)
		}
		for range lines {
			cat, memo := pick("Food", "Travel", "100% Fun"), pick("", "Bread", "ticket")
			f.addLine(t, txn, cat, "-1.00", memo)
			row.categories = append(row.categories, cat)
			if memo != "" {
				row.memos = append(row.memos, memo)
			}
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b searchRow) int {
		return cmp.Or(b.txn.Date.Time().Compare(a.txn.Date.Time()), b.txn.CreatedAt.Time().Compare(a.txn.CreatedAt.Time()))
	})

	prop := func(set uint8) bool {
		c := transaction.SearchCriteria{
			PayeeName:    pick("", "", "", "shop", "o"),
			CategoryName: pick("", "", "food", "TRAVEL", "%", "o"),
			Memo:         pick("", "", "BREAD", "tick", "%", "_"),
		}
		start, end := types.NewDate(2024, 1, 1+rng.Intn(4)), types.NewDate(2024, 1, 5+rng.Intn(5))
		low, high := amount(), amount()
		for bit, apply := range []func(){
			func() { c.StartDate = &start }, func() { c.EndDate = &end },
			func() { c.MinAmount = &low }, func() { c.MaxAmount = &high },
		} {
			if set&(1<<bit) != 0 {
				apply()
			}
		}
		var want []types.ID
		for _, r := range rows {
			if r.matches(c) {
				want = append(want, r.txn.ID)
			}
		}
		if got := f.search(t, c); !slices.Equal(got, want) {
			t.Logf("payee %q category %q memo %q bits %04b min %s max %s: found %d, want %d",
				c.PayeeName, c.CategoryName, c.Memo, set&15, low, high, len(got), len(want))
			return false
		}
		return true
	}
	if err := quick.Check(prop, &quick.Config{MaxCount: 300, Rand: rng}); err != nil {
		t.Error(fmt.Errorf("Search is not the same as the filter: %w", err))
	}
}
