package report

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/types"
)

// spendingZones are the zones that TestSpendingByCategory_Property runs each
// report in: ten hours behind UTC, fourteen hours ahead of it, and UTC. Each
// sets the Go local zone and the DuckDB session zone. A report is of calendar
// days, so the zone must not change it: a day bound as an instant in a zone
// far from UTC drops the first or the last day of the period.
var spendingZones = []struct {
	name  string
	local *time.Location
	duck  string // the DuckDB TimeZone; Etc/GMT signs are inverted
}{
	{"UTC-10", time.FixedZone("UTC-10", -10*60*60), "Etc/GMT+10"},
	{"UTC+14", time.FixedZone("UTC+14", 14*60*60), "Etc/GMT-14"},
	{"UTC", time.UTC, "UTC"},
}

// spendingCategory is a category of the property test.
type spendingCategory struct {
	id     types.ID
	name   string
	parent *spendingCategory // nil for a top-level category
	counts bool              // expense and not a system category
}

// spendingAccount is an account of the property test.
type spendingAccount struct {
	id       types.ID
	currency string
}

// spendingCoverage counts the cases that the property test must reach.
type spendingCoverage struct {
	multiCurrency, startDay, endDay, beforeStart, afterEnd, void,
	transferIn, transferOut, splitLine, splitParentCategory, onlyChildren,
	tie, positive, notCounted int
}

// TestSpendingByCategory_Property writes random ledgers and checks that the
// spending report equals a model of it. The ledgers have accounts in two or
// three currencies; plain rows, split rows and transfer pairs; void rows,
// inflows, rows with no category, in an income category or in a system
// category; and rows dated on, just before and just after the bounds of the
// period. The model counts, per currency and per category, the outflows of
// the rows dated from the first to the last day of the period, both
// included; a percentage is of its own currency's total. Each report runs
// in each of spendingZones. Not parallel: it sets time.Local.
func TestSpendingByCategory_Property(t *testing.T) {
	saved := time.Local
	t.Cleanup(func() { time.Local = saved })

	var cov spendingCoverage
	for c := range 30 {
		t.Run(fmt.Sprintf("case %d", c), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(c), 27))
			runSpendingCase(t, rng, &cov)
		})
	}

	for name, n := range map[string]int{
		"a report with more than one currency":     cov.multiCurrency,
		"a counted row on the first day":           cov.startDay,
		"a counted row on the last day":            cov.endDay,
		"an outflow the day before the period":     cov.beforeStart,
		"an outflow the day after the period":      cov.afterEnd,
		"a void outflow in the period":             cov.void,
		"a transfer folded in":                     cov.transferIn,
		"a transfer left out":                      cov.transferOut,
		"a counted split line":                     cov.splitLine,
		"a split row with a category of its own":   cov.splitParentCategory,
		"a parent with only its children's amount": cov.onlyChildren,
		"two categories with equal amounts":        cov.tie,
		"an inflow in an expense category":         cov.positive,
		"an outflow in a category that is ignored": cov.notCounted,
	} {
		if n == 0 {
			t.Errorf("no case reached %s", name)
		}
	}
}

// runSpendingCase writes one random ledger and checks one random period in
// each zone.
func runSpendingCase(t *testing.T, rng *rand.Rand, cov *spendingCoverage) {
	database := createTestDB(t)
	accountRepo := account.NewRepository(database)
	svc := NewService(accountRepo, database)

	// Two or three currencies, each with one or two accounts.
	currencies := []string{"USD", "EUR", "JPY"}
	rng.Shuffle(len(currencies), func(i, j int) { currencies[i], currencies[j] = currencies[j], currencies[i] })
	currencies = currencies[:2+rng.IntN(2)]
	byCurrency := map[string][]spendingAccount{}
	var accounts []spendingAccount
	for _, cur := range currencies {
		for i := range 1 + rng.IntN(2) {
			a := account.NewAccount(fmt.Sprintf("Cedar Bank %s %d", cur, i), account.TypeChecking, cur, types.ZeroMoney, types.NewDate(2000, time.January, 1))
			if err := accountRepo.Create(t.Context(), a); err != nil {
				t.Fatalf("create account: %v", err)
			}
			acct := spendingAccount{id: a.ID, currency: cur}
			accounts = append(accounts, acct)
			byCurrency[cur] = append(byCurrency[cur], acct)
		}
	}

	categories := createSpendingCategories(t, database)

	// The period.
	var start, end types.Date
	var period string
	kind := rng.IntN(3)
	switch kind {
	case 0:
		year, month := 2020+rng.IntN(6), time.Month(1+rng.IntN(12))
		start = types.NewDate(year, month, 1)
		end = types.Date(time.Date(year, month+1, 0, 0, 0, 0, 0, time.UTC)) // day 0 is the last day of month
		period = fmt.Sprintf("%s %d", month, year)
	case 1:
		year := 2020 + rng.IntN(6)
		start, end = types.NewDate(year, time.January, 1), types.NewDate(year, time.December, 31)
		period = fmt.Sprintf("%d", year)
	default:
		start = types.NewDate(2020, time.January, 1).AddDays(rng.IntN(6 * 365))
		end = start.AddDays(rng.IntN(40)) // 0: a period of one day
		period = start.String() + " to " + end.String()
	}
	includeTransfers := rng.IntN(2) == 0
	inPeriod := func(d types.Date) bool { return !d.Before(start) && !d.After(end) }

	// The rows, and the model of the report.
	model := map[string]map[*spendingCategory]types.Money{}
	count := func(acct spendingAccount, cat *spendingCategory, date types.Date, amount types.Money, void, transfer bool) {
		if cat == nil || !amount.IsNegative() {
			if cat != nil && cat.counts && inPeriod(date) && !void {
				cov.positive++
			}
			return
		}
		switch {
		case !cat.counts:
			cov.notCounted++
			return
		case date.Equal(start.AddDays(-1)):
			cov.beforeStart++
		case date.Equal(end.AddDays(1)):
			cov.afterEnd++
		}
		if !inPeriod(date) {
			return
		}
		if void {
			cov.void++
			return
		}
		if transfer && !includeTransfers {
			cov.transferOut++
			return
		}
		if transfer {
			cov.transferIn++
		}
		if date.Equal(start) {
			cov.startDay++
		}
		if date.Equal(end) {
			cov.endDay++
		}
		m := model[acct.currency]
		if m == nil {
			m = map[*spendingCategory]types.Money{}
			model[acct.currency] = m
		}
		sum, ok := m[cat]
		if !ok {
			sum = types.ZeroMoney
		}
		m[cat] = sum.Add(amount.Neg())
	}

	dateNear := func() types.Date {
		switch rng.IntN(8) {
		case 0:
			return start.AddDays(-1)
		case 1:
			return start
		case 2:
			return end
		case 3:
			return end.AddDays(1)
		case 4:
			return start.AddDays(-2 - rng.IntN(10))
		case 5:
			return end.AddDays(2 + rng.IntN(10))
		default:
			days := int(end.Time().Sub(start.Time()).Hours() / 24)
			return start.AddDays(rng.IntN(days + 1))
		}
	}
	pickCategory := func() *spendingCategory {
		if rng.IntN(8) == 0 {
			return nil
		}
		return categories[rng.IntN(len(categories))]
	}
	statuses := []string{"uncleared", "cleared", "reconciled"}
	status := func() (string, bool) {
		if rng.IntN(5) == 0 {
			return "void", true
		}
		return statuses[rng.IntN(len(statuses))], false
	}

	for range 15 + rng.IntN(25) {
		acct := accounts[rng.IntN(len(accounts))]
		date := dateNear()
		st, void := status()
		switch r := rng.IntN(6); {
		case r < 3: // a plain row
			cat := pickCategory()
			amount := spendingAmount(rng, acct.currency)
			insertSpendingRow(t, database, types.NewID(), acct.id, date, amount, cat, st, nil)
			count(acct, cat, date, amount, void, false)
		case r < 5: // a split row
			parentID := types.NewID()
			parentCat := (*spendingCategory)(nil)
			if rng.IntN(3) == 0 {
				parentCat = categories[rng.IntN(len(categories))]
			}
			total := types.ZeroMoney
			type line struct {
				cat      *spendingCategory
				amount   types.Money
				transfer bool
			}
			var lines []line
			for range 2 + rng.IntN(2) {
				l := line{cat: categories[rng.IntN(len(categories))], amount: spendingAmount(rng, acct.currency)}
				if rng.IntN(4) == 0 {
					l.transfer = true
					if rng.IntN(3) == 0 {
						l.cat = nil // a transfer line with no category
					}
				}
				lines = append(lines, l)
				total = total.Add(l.amount)
			}
			insertSpendingRow(t, database, parentID, acct.id, date, total, parentCat, st, nil)
			if parentCat != nil && parentCat.counts && inPeriod(date) && !void {
				cov.splitParentCategory++
			}
			for _, l := range lines {
				var to *types.ID
				if l.transfer {
					id := accounts[rng.IntN(len(accounts))].id
					to = &id
				}
				insertSpendingSplit(t, database, parentID, l.cat, l.amount, to)
				count(acct, l.cat, date, l.amount, void, l.transfer)
				if l.cat != nil && l.cat.counts && l.amount.IsNegative() && inPeriod(date) && !void && (!l.transfer || includeTransfers) {
					cov.splitLine++
				}
			}
		default: // a transfer pair: an outflow and an inflow in one currency
			to := byCurrency[acct.currency][rng.IntN(len(byCurrency[acct.currency]))]
			cat := pickCategory()
			amount := spendingAmount(rng, acct.currency).Abs().Neg()
			transferID := types.NewID()
			insertSpendingRow(t, database, types.NewID(), acct.id, date, amount, cat, st, &spendingTransfer{id: transferID, account: to.id})
			insertSpendingRow(t, database, types.NewID(), to.id, date, amount.Neg(), cat, st, &spendingTransfer{id: transferID, account: acct.id})
			count(acct, cat, date, amount, void, true)
			count(to, cat, date, amount.Neg(), void, true)
		}
	}

	want := spendingModel(model, cov)
	if len(want) > 1 {
		cov.multiCurrency++
	}

	for _, zone := range spendingZones {
		time.Local = zone.local
		if _, err := database.Conn().ExecContext(t.Context(), "SET GLOBAL TimeZone = '"+zone.duck+"'"); err != nil {
			t.Fatalf("set the DuckDB zone: %v", err)
		}
		var got *Spending
		var err error
		switch kind {
		case 0:
			got, err = svc.SpendingByCategoryMonth(t.Context(), start.Year(), int(start.Month()), includeTransfers)
		case 1:
			got, err = svc.SpendingByCategoryYear(t.Context(), start.Year(), includeTransfers)
		default:
			got, err = svc.SpendingByCategoryDateRange(t.Context(), start, end, includeTransfers)
		}
		if err != nil {
			t.Fatalf("%s: report: %v", zone.name, err)
		}
		if got.Period != period || !got.StartDate.Equal(start) || !got.EndDate.Equal(end) {
			t.Errorf("%s: period = %q %s..%s, want %q %s..%s", zone.name, got.Period, got.StartDate, got.EndDate, period, start, end)
		}
		if diff := diffSpendingSections(got.Sections, want); diff != "" {
			t.Fatalf("%s: %s..%s, transfers %v: %s", zone.name, start, end, includeTransfers, diff)
		}
	}
}

// spendingAmount is a random amount in the currency: most are outflows, and
// amounts repeat, so that two categories can have equal amounts.
func spendingAmount(rng *rand.Rand, currency string) types.Money {
	var m types.Money
	if currency == "JPY" {
		m = types.MustNewMoney(fmt.Sprintf("%d", 500*(1+rng.IntN(8))))
	} else {
		m = types.MustNewMoney(fmt.Sprintf("%d.%02d", 5*(1+rng.IntN(8)), []int{0, 0, 0, 25, 99}[rng.IntN(5)]))
	}
	if rng.IntN(5) == 0 {
		return m
	}
	return m.Neg()
}

// spendingModel builds the sections that the report must give from the
// model's spending per currency and per category.
func spendingModel(model map[string]map[*spendingCategory]types.Money, cov *spendingCoverage) []SpendingSection {
	var sections []SpendingSection
	for currency, cats := range model {
		total := types.ZeroMoney
		for _, amount := range cats {
			total = total.Add(amount)
		}
		pct := func(m types.Money) float64 { return m.Float64() / total.Float64() * 100 }

		tops := map[*spendingCategory]*CategorySpending{}
		top := func(c *spendingCategory) *CategorySpending {
			if tops[c] == nil {
				tops[c] = &CategorySpending{CategoryID: c.id, Name: c.name, Amount: types.ZeroMoney}
			}
			return tops[c]
		}
		for c, amount := range cats {
			if c.parent == nil {
				top(c).Amount = top(c).Amount.Add(amount)
				continue
			}
			p := top(c.parent)
			p.Amount = p.Amount.Add(amount)
			p.Subcategories = append(p.Subcategories, CategorySpending{
				CategoryID: c.id, Name: c.name,
				ParentID: types.NullableID{ID: c.parent.id, Valid: true}, ParentName: c.parent.name,
				Amount: amount, Percentage: pct(amount),
			})
		}
		sec := SpendingSection{Currency: currency, Total: total}
		for c, cs := range tops {
			if _, own := cats[c]; !own {
				cov.onlyChildren++
			}
			cs.Percentage = pct(cs.Amount)
			sortSpendingModel(cs.Subcategories, cov)
			sec.Categories = append(sec.Categories, *cs)
		}
		sortSpendingModel(sec.Categories, cov)
		sections = append(sections, sec)
	}
	slices.SortFunc(sections, func(a, b SpendingSection) int { return strings.Compare(a.Currency, b.Currency) })
	return sections
}

// sortSpendingModel puts the model's categories in the report's order:
// largest amount first, then by name, then by ID.
func sortSpendingModel(cats []CategorySpending, cov *spendingCoverage) {
	slices.SortFunc(cats, func(a, b CategorySpending) int {
		if c := b.Amount.Cmp(a.Amount); c != 0 {
			return c
		}
		if c := strings.Compare(a.Name, b.Name); c != 0 {
			return c
		}
		return strings.Compare(a.CategoryID.String(), b.CategoryID.String())
	})
	for i := 1; i < len(cats); i++ {
		if cats[i].Amount.Equal(cats[i-1].Amount) {
			cov.tie++
		}
	}
}

// diffSpendingSections describes the first difference between the report's
// sections and the model's, or returns "".
func diffSpendingSections(got, want []SpendingSection) string {
	if len(got) != len(want) {
		return fmt.Sprintf("%d sections %v, want %d %v", len(got), sectionCurrencies(got), len(want), sectionCurrencies(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.Currency != w.Currency || !g.Total.Equal(w.Total) {
			return fmt.Sprintf("section %d = %s %s, want %s %s", i, g.Currency, g.Total, w.Currency, w.Total)
		}
		if d := diffCategories(g.Currency, g.Categories, w.Categories); d != "" {
			return d
		}
	}
	return ""
}

func diffCategories(where string, got, want []CategorySpending) string {
	if len(got) != len(want) {
		return fmt.Sprintf("%s: %d categories %v, want %d %v", where, len(got), categoryNames(got), len(want), categoryNames(want))
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.CategoryID != w.CategoryID || g.Name != w.Name || !g.Amount.Equal(w.Amount) ||
			g.ParentID != w.ParentID || g.ParentName != w.ParentName ||
			math.Abs(g.Percentage-w.Percentage) > 1e-9 {
			return fmt.Sprintf("%s: category %d = %s %s %.6f%% (parent %v %q), want %s %s %.6f%% (parent %v %q); order got %v, want %v",
				where, i, g.Name, g.Amount, g.Percentage, g.ParentID, g.ParentName,
				w.Name, w.Amount, w.Percentage, w.ParentID, w.ParentName, categoryNames(got), categoryNames(want))
		}
		if d := diffCategories(where+" > "+w.Name, g.Subcategories, w.Subcategories); d != "" {
			return d
		}
	}
	return ""
}

func sectionCurrencies(secs []SpendingSection) []string {
	out := make([]string, len(secs))
	for i, s := range secs {
		out[i] = s.Currency + " " + s.Total.String()
	}
	return out
}

func categoryNames(cats []CategorySpending) []string {
	out := make([]string, len(cats))
	for i, c := range cats {
		out[i] = c.Name + " " + c.Amount.String()
	}
	return out
}

// createSpendingCategories writes the categories of the property test:
// expense parents with children (two children of different parents share a
// name), a parent with no children, an income parent and child, and a system
// expense category.
func createSpendingCategories(t *testing.T, database *db.DB) []*spendingCategory {
	t.Helper()
	var all []*spendingCategory
	add := func(name, catType string, system bool, parent *spendingCategory) *spendingCategory {
		c := &spendingCategory{id: types.NewID(), name: name, parent: parent, counts: catType == "expense" && !system}
		var parentID any
		if parent != nil {
			parentID = parent.id.String()
		}
		now := types.Now().Time()
		if _, err := database.Conn().ExecContext(t.Context(),
			`INSERT INTO categories (id, name, parent_id, type, system_category, created_at, updated_at)
			 VALUES (CAST(? AS UUID), ?, CAST(? AS UUID), ?, ?, ?, ?)`,
			c.id.String(), name, parentID, catType, system, now, now); err != nil {
			t.Fatalf("create category %s: %v", name, err)
		}
		all = append(all, c)
		return c
	}
	housing := add("Housing", "expense", false, nil)
	add("Rent", "expense", false, housing)
	add("Power", "expense", false, housing)
	food := add("Food", "expense", false, nil)
	add("Groceries", "expense", false, food)
	add("Other", "expense", false, food)
	travel := add("Travel", "expense", false, nil)
	add("Flights", "expense", false, travel)
	add("Other", "expense", false, travel)
	add("Gifts", "expense", false, nil)
	salary := add("Salary", "income", false, nil)
	add("Bonus", "income", false, salary)
	add("Revaluation", "expense", true, nil)
	return all
}

// spendingTransfer is the transfer of a row: its pair ID and the other
// account.
type spendingTransfer struct {
	id      types.ID
	account types.ID
}

// insertSpendingRow writes one register row.
func insertSpendingRow(t *testing.T, database *db.DB, id, accountID types.ID, date types.Date, amount types.Money, cat *spendingCategory, status string, transfer *spendingTransfer) {
	t.Helper()
	var catID, transferID, transferAccount any
	if cat != nil {
		catID = cat.id.String()
	}
	if transfer != nil {
		transferID, transferAccount = transfer.id.String(), transfer.account.String()
	}
	now := types.Now().Time()
	if _, err := database.Conn().ExecContext(t.Context(),
		`INSERT INTO transactions (id, account_id, date, amount, category_id, status, transfer_id, transfer_account_id, created_at, updated_at)
		 VALUES (CAST(? AS UUID), CAST(? AS UUID), ?, ?, CAST(? AS UUID), ?, CAST(? AS UUID), CAST(? AS UUID), ?, ?)`,
		id.String(), accountID.String(), date, amount.String(), catID, status, transferID, transferAccount, now, now); err != nil {
		t.Fatalf("write row: %v", err)
	}
}

// insertSpendingSplit writes one split line of the row transactionID; to is
// the account of a transfer line.
func insertSpendingSplit(t *testing.T, database *db.DB, transactionID types.ID, cat *spendingCategory, amount types.Money, to *types.ID) {
	t.Helper()
	var catID, transferID, transferAccount any
	if cat != nil {
		catID = cat.id.String()
	}
	if to != nil {
		transferID, transferAccount = types.NewID().String(), to.String()
	}
	if _, err := database.Conn().ExecContext(t.Context(),
		`INSERT INTO transaction_splits (id, transaction_id, category_id, transfer_account_id, transfer_id, amount, created_at)
		 VALUES (CAST(? AS UUID), CAST(? AS UUID), CAST(? AS UUID), CAST(? AS UUID), CAST(? AS UUID), ?, ?)`,
		types.NewID().String(), transactionID.String(), catID, transferAccount, transferID, amount.String(), types.Now().Time()); err != nil {
		t.Fatalf("write split line: %v", err)
	}
}
