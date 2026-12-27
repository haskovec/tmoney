package tui

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// These tests pin HIGH-40: the Price dialog acts on the security and the row
// that it was opened for. A reload of the Prices view (the end of a bulk
// refresh, or a late load) can replace the view's data while the dialog is
// open; before the fix, a save then read the security from that data and
// panicked on a nil pointer, and a Lookup did nothing.

var (
	priceDlgTab   = tea.KeyPressMsg{Code: tea.KeyTab}
	priceDlgEnter = tea.KeyPressMsg{Code: tea.KeyEnter}
)

// priceReloadEnv is a file with one fictional security and one stored price,
// open on that security's price history, with a fake provider in place of
// Yahoo.
type priceReloadEnv struct {
	a        *App
	sec      *security.Security
	stored   *price.Price
	provider *fakeRefreshProvider
}

func newPriceReloadEnv(t *testing.T) *priceReloadEnv {
	t.Helper()
	withShortPriceChartDebounce(t, time.Millisecond)
	a := NewApp(dbtest.New(t), nil)
	a.width, a.height = 120, 40

	fp := &fakeRefreshProvider{quotes: map[string]*price.Quote{}, errors: map[string]error{}}
	a.services.Price.ProviderRegistry().Register(fp)
	a.services.Price.SetRefreshSleep(0)

	sec := security.NewSecurity("FICT", "Fictional Growth Fund", security.TypeMutualFund)
	if err := a.services.Security.Create(t.Context(), sec); err != nil {
		t.Fatalf("create security: %v", err)
	}
	stored := price.NewPrice(sec.ID, types.MustParseDate("2026-03-02"), types.MustNewMoney("20.00"), price.SourceManual)
	if err := a.services.Price.AddPrice(t.Context(), stored); err != nil {
		t.Fatalf("add price: %v", err)
	}

	a.switchView(ViewPrices)
	runCmd(t, a, a.prices.loadForSecurity(a.priceDeps(), sec), 2)
	if a.prices.data == nil || a.prices.data.mode != pricesViewDetail {
		t.Fatal("the Prices view did not open the price history")
	}
	return &priceReloadEnv{a: a, sec: sec, stored: stored, provider: fp}
}

// refreshUnderDialog runs a bulk refresh that ends while the dialog is open:
// it starts the refresh, opens the dialog with openKey, and only then lets
// the refresh end and its reload of the Prices view land.
func (e *priceReloadEnv) refreshUnderDialog(t *testing.T, openKey tea.KeyPressMsg) {
	t.Helper()
	_, refresh := e.a.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	if refresh == nil {
		t.Fatal("u started no refresh")
	}
	press(e.a, openKey)
	if !e.a.price.IsVisible() {
		t.Fatal("the Price dialog did not open")
	}
	runCmd(t, e.a, refresh, 3)
	if !e.a.price.IsVisible() {
		t.Fatal("the end of the refresh closed the Price dialog")
	}
}

// setDialogPrice puts text in the dialog's Price field.
func (e *priceReloadEnv) setDialogPrice(text string) {
	f := e.a.price.dlg.Fields()[1]
	f.Value = ""
	prefillField(f, text)
}

// save presses Save and lands the save and the reload that follows it.
func (e *priceReloadEnv) save(t *testing.T) {
	t.Helper()
	press(e.a, priceDlgTab) // Date → Price
	press(e.a, priceDlgTab) // Price → Save
	_, cmd := e.a.Update(priceDlgEnter)
	runCmd(t, e.a, cmd, 3)
	if e.a.price.IsVisible() {
		t.Fatalf("the save did not close the dialog: %q", e.a.price.dlg.ErrorMsg())
	}
}

// priceOn returns the stored price of the security on date, or nil.
func (e *priceReloadEnv) priceOn(t *testing.T, date types.Date) *price.Price {
	t.Helper()
	p, err := e.a.services.Price.GetBySecurityAndDate(t.Context(), e.sec.ID, date)
	if err != nil {
		return nil
	}
	return p
}

// wantDetailOf fails unless the Prices view shows the history of the
// environment's security.
func (e *priceReloadEnv) wantDetailOf(t *testing.T) {
	t.Helper()
	d := e.a.prices.data
	if d == nil || d.mode != pricesViewDetail || d.selectedSecurity == nil || d.selectedSecurity.ID != e.sec.ID {
		t.Errorf("the Prices view left the history of %s", e.sec.Ticker)
	}
}

func TestPriceDialog_AddSavesAfterARefreshReloadsTheView(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.refreshUnderDialog(t, tea.KeyPressMsg{Code: 'n', Text: "n"})

	e.setDialogPrice("42.50")
	e.save(t)

	got := e.priceOn(t, types.Today())
	if got == nil || !got.Price.Equal(types.MustNewMoney("42.50")) {
		t.Fatalf("stored price on %s = %v, want 42.50", types.Today(), got)
	}
	if e.a.err != nil {
		t.Errorf("the save showed an error: %v", e.a.err)
	}
	e.wantDetailOf(t)
}

func TestPriceDialog_EditSavesAfterARefreshReloadsTheView(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.refreshUnderDialog(t, priceDlgEnter)
	if e.a.price.mode != priceDialogModeEdit {
		t.Fatal("Enter did not open the Edit Price dialog")
	}

	e.setDialogPrice("21.25")
	e.save(t)

	got := e.priceOn(t, e.stored.Date)
	if got == nil || !got.Price.Equal(types.MustNewMoney("21.25")) {
		t.Fatalf("stored price on %s = %v, want 21.25", e.stored.Date, got)
	}
	if got.ID != e.stored.ID {
		t.Errorf("the edit wrote a new row %v, want the row %v", got.ID, e.stored.ID)
	}
	e.wantDetailOf(t)
}

func TestPriceDialog_LookupWorksAfterARefreshReloadsTheView(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.refreshUnderDialog(t, tea.KeyPressMsg{Code: 'n', Text: "n"})

	e.provider.quotes[e.sec.Ticker] = quoteUSD("2026-03-02", "19.75")
	press(e.a, priceDlgTab) // Date → Price
	press(e.a, priceDlgTab) // Price → Save
	press(e.a, priceDlgTab) // Save → Lookup
	_, cmd := e.a.Update(priceDlgEnter)
	if cmd == nil {
		t.Fatal("Lookup started no fetch")
	}
	runCmd(t, e.a, cmd, 1)

	if got := e.a.price.dlg.Fields()[1].Value; got != "19.75" {
		t.Errorf("Price field after Lookup = %q, want 19.75", got)
	}
}

// A load of the list that lands while the dialog is open replaces the view's
// data, and the list has no security. (The load numbers of HIGH-38 drop an
// older load, so here the list load is the newest one.) The save still writes
// the price of the dialog's security: the dialog does not read the view.
func TestPriceDialog_AddSavesAfterALateListLoad(t *testing.T) {
	e := newPriceReloadEnv(t)
	listLoad := e.a.prices.load(e.a.priceDeps())
	press(e.a, tea.KeyPressMsg{Code: 'n', Text: "n"})
	runCmd(t, e.a, listLoad, 3)
	if e.a.prices.data.mode != pricesViewList {
		t.Fatal("the late load did not put the view in list mode")
	}

	e.setDialogPrice("43.00")
	e.save(t)

	got := e.priceOn(t, types.Today())
	if got == nil || !got.Price.Equal(types.MustNewMoney("43.00")) {
		t.Fatalf("stored price on %s = %v, want 43.00", types.Today(), got)
	}
}

// A save while the view shows another state still drops the chart cache of
// the dialog's security, not of the security that the view shows.
func TestPriceDialog_SaveEvictsTheDialogSecurityFromTheCache(t *testing.T) {
	e := newPriceReloadEnv(t)
	listLoad := e.a.prices.load(e.a.priceDeps())
	press(e.a, tea.KeyPressMsg{Code: 'n', Text: "n"})
	runCmd(t, e.a, listLoad, 1)
	e.a.prices.data.historyCache.Put(e.sec.ID, []*price.Price{e.stored})

	e.setDialogPrice("44.00")
	press(e.a, priceDlgTab, priceDlgTab)
	_, cmd := e.a.Update(priceDlgEnter)
	msg := cmd()
	added, ok := savedReply(msg).(priceAddedMsg)
	if !ok {
		t.Fatalf("the save gave %T, want priceAddedMsg", savedReply(msg))
	}
	if added.securityID != e.sec.ID {
		t.Fatalf("priceAddedMsg names %v, want the dialog's security %v", added.securityID, e.sec.ID)
	}
	e.a.Update(msg)
	if _, cached := e.a.prices.data.historyCache.Lookup(e.sec.ID); cached {
		t.Error("the save left the dialog's security in the chart cache")
	}
}

// The end of a bulk refresh reloads the price history that the view shows; it
// does not drop the user back on the list.
func TestPriceRefresh_KeepsThePriceHistoryOpen(t *testing.T) {
	e := newPriceReloadEnv(t)
	_, refresh := e.a.Update(tea.KeyPressMsg{Code: 'u', Text: "u"})
	runCmd(t, e.a, refresh, 3)

	e.wantDetailOf(t)
	if n := len(e.a.prices.data.prices); n != 1 {
		t.Errorf("the reloaded history has %d prices, want 1", n)
	}
}

// The import names each security of its file once, so that the chart cache
// drops each one.
func TestPriceImport_NamesEachSecurityOfTheFile(t *testing.T) {
	e := newPriceReloadEnv(t)
	other := security.NewSecurity("FAKE", "Fictional Bond Fund", security.TypeMutualFund)
	if err := e.a.services.Security.Create(t.Context(), other); err != nil {
		t.Fatalf("create security: %v", err)
	}
	path := filepath.Join(t.TempDir(), "prices.csv")
	csv := "Date,Ticker,Price\n2026-03-03,FICT,20.10\n2026-03-03,FAKE,9.90\n2026-03-04,FICT,20.20\n"
	if err := os.WriteFile(path, []byte(csv), 0o600); err != nil {
		t.Fatal(err)
	}

	msg := e.a.importPrices(path, false)()
	imported, ok := msg.(priceImportedMsg)
	if !ok {
		t.Fatalf("the import gave %T (%v), want priceImportedMsg", msg, msg)
	}
	want := []types.ID{e.sec.ID, other.ID}
	if !slices.Equal(imported.securityIDs, want) {
		t.Errorf("securityIDs = %v, want %v", imported.securityIDs, want)
	}
}

// An edit that changes the date moves the row: the old date has no price
// after it, and the row keeps its ID.
func TestPriceDialog_EditOfTheDateMovesTheRow(t *testing.T) {
	e := newPriceReloadEnv(t)
	press(e.a, priceDlgEnter)
	if e.a.price.mode != priceDialogModeEdit {
		t.Fatal("Enter did not open the Edit Price dialog")
	}
	e.a.price.dlg.Fields()[0].Value = "2026-03-05"

	e.save(t)

	if p := e.priceOn(t, e.stored.Date); p != nil {
		t.Errorf("the old date %s still has a price %v", e.stored.Date, p.Price)
	}
	got := e.priceOn(t, types.MustParseDate("2026-03-05"))
	if got == nil || got.ID != e.stored.ID || !got.Price.Equal(e.stored.Price) {
		t.Errorf("the price on 2026-03-05 = %+v, want the row %v at 20.00", got, e.stored.ID)
	}
}

// A Lookup that ends after its dialog closed does not fill the next Price
// dialog: its quote is for the date and the security of the dialog that asked.
func TestPriceDialog_LateLookupDoesNotFillTheNextDialog(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.provider.quotes[e.sec.Ticker] = quoteUSD("2026-03-02", "19.75")
	press(e.a, tea.KeyPressMsg{Code: 'n', Text: "n"})
	press(e.a, priceDlgTab, priceDlgTab, priceDlgTab) // Date → Price → Save → Lookup
	_, lookup := e.a.Update(priceDlgEnter)
	if lookup == nil {
		t.Fatal("Lookup started no fetch")
	}
	press(e.a, escKey)
	if e.a.price.IsVisible() {
		t.Fatal("Esc did not close the dialog")
	}

	press(e.a, priceDlgEnter) // Edit Price of the stored row
	if e.a.price.mode != priceDialogModeEdit {
		t.Fatal("Enter did not open the Edit Price dialog")
	}
	runCmd(t, e.a, lookup, 1)

	fields := e.a.price.dlg.Fields()
	if fields[0].Value != "2026-03-02" || fields[1].Value != "20.00" {
		t.Errorf("the late Lookup changed the Edit dialog to %s %s, want 2026-03-02 20.00", fields[0].Value, fields[1].Value)
	}
}

// Two Lookups in one dialog can end in either order: the first one, for the
// first date, can be slow. Only the newest Lookup fills the dialog.
func TestPriceDialog_OnlyTheNewestLookupFillsTheDialog(t *testing.T) {
	e := newPriceReloadEnv(t)
	press(e.a, tea.KeyPressMsg{Code: 'n', Text: "n"})
	lookup := func(date, quote string) tea.Cmd {
		t.Helper()
		e.provider.quotes[e.sec.Ticker] = quoteUSD(date, quote)
		e.a.price.dlg.Fields()[0].Value = date
		_, cmd := e.a.startPriceLookup()
		if cmd == nil {
			t.Fatal("Lookup started no fetch")
		}
		// The fetch reads the provider when it runs: run it now, deliver later.
		msg := cmd()
		return func() tea.Msg { return msg }
	}
	first := lookup("2026-03-02", "19.75")
	second := lookup("2026-03-09", "21.10")

	runCmd(t, e.a, second, 1)
	runCmd(t, e.a, first, 1) // the slow first Lookup ends last

	fields := e.a.price.dlg.Fields()
	if fields[0].Value != "2026-03-09" || fields[1].Value != "21.10" {
		t.Errorf("the dialog shows %s %s, want the newest Lookup's 2026-03-09 21.10", fields[0].Value, fields[1].Value)
	}
}

// An undo or a redo reloads the view that is open. In the price history, the
// history stays open.
func TestPriceHistory_StaysOpenAfterAnUndo(t *testing.T) {
	for _, action := range []string{"Undo", "Redo"} {
		t.Run(action, func(t *testing.T) {
			e := newPriceReloadEnv(t)
			e.a.prices.data.historyCache.Put(e.sec.ID, []*price.Price{e.stored})
			later := price.NewPrice(e.sec.ID, types.MustParseDate("2026-03-03"), types.MustNewMoney("20.50"), price.SourceManual)
			if err := e.a.services.Price.AddPrice(t.Context(), later); err != nil {
				t.Fatal(err)
			}

			_, cmd := e.a.Update(undoResultMsg{action: action, description: "Buy"})
			runCmd(t, e.a, cmd, 2)

			e.wantDetailOf(t)
			if n := len(e.a.prices.data.prices); n != 2 {
				t.Errorf("the reloaded history has %d prices, want 2", n)
			}
			if _, cached := e.a.prices.data.historyCache.Lookup(e.sec.ID); cached {
				t.Errorf("the %s left the chart history in the cache", action)
			}
		})
	}
}

// A corporate action saved while the price history is open reloads that
// history (a split divides its prices) and drops the chart cache.
func TestPriceHistory_ReloadsAfterACorporateAction(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.a.prices.data.historyCache.Put(e.sec.ID, []*price.Price{e.stored})
	later := price.NewPrice(e.sec.ID, types.MustParseDate("2026-03-03"), types.MustNewMoney("20.50"), price.SourceManual)
	if err := e.a.services.Price.AddPrice(t.Context(), later); err != nil {
		t.Fatal(err)
	}

	_, cmd := e.a.Update(stockSplitDialogSavedMsg{savedDate: types.MustParseDate("2026-03-03")})
	runCmd(t, e.a, cmd, 2)

	e.wantDetailOf(t)
	if n := len(e.a.prices.data.prices); n != 2 {
		t.Errorf("the history after the split has %d prices, want 2: it was not reloaded", n)
	}
	if _, cached := e.a.prices.data.historyCache.Lookup(e.sec.ID); cached {
		t.Error("the split left the chart history in the cache")
	}
}

// The reversal of a corporate action multiplies the prices of a split again,
// so the chart cache goes.
func TestCorporateActionReversal_DropsTheChartCache(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.a.prices.data.historyCache.Put(e.sec.ID, []*price.Price{e.stored})

	e.a.Update(corporateActionDeletedMsg{})

	if _, cached := e.a.prices.data.historyCache.Lookup(e.sec.ID); cached {
		t.Error("the reversal left the chart history in the cache")
	}
}
