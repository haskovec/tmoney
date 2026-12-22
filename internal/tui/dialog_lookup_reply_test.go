package tui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/types"
)

// newAppWithSecurities returns an App on a new database that holds a security
// for each ticker.
func newAppWithSecurities(t *testing.T, tickers ...string) (*App, []*security.Security) {
	t.Helper()
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	a := NewApp(dbtest.New(t), nil)
	var secs []*security.Security
	for _, ticker := range tickers {
		sec := security.NewSecurity(ticker, ticker+" Inc.", security.TypeStock)
		if err := a.services.Security.Create(sec); err != nil {
			t.Fatal(err)
		}
		secs = append(secs, sec)
	}
	return a, secs
}

// spinOffLookupEnv is an App with two securities, a fake price provider, and
// an open Spin-Off dialog.
type spinOffLookupEnv struct {
	a        *App
	provider *fakeRefreshProvider
	secs     []*security.Security
}

func newSpinOffLookupEnv(t *testing.T) *spinOffLookupEnv {
	t.Helper()
	a, secs := newAppWithSecurities(t, "ONE", "TWO")
	fp := &fakeRefreshProvider{quotes: map[string]*price.Quote{}, errors: map[string]error{}}
	a.services.Price.ProviderRegistry().Register(fp)
	e := &spinOffLookupEnv{a: a, provider: fp, secs: secs}
	e.open()
	return e
}

// open shows a new Spin-Off dialog, for the security ONE on 07/28/2024.
func (e *spinOffLookupEnv) open() {
	e.a.spinOff.applyData(&spinOffDialogData{securities: e.secs}, types.NewDate(2024, time.July, 28))
	e.choose("ONE", "07/28/2024")
}

// choose sets the security and the date of the dialog.
func (e *spinOffLookupEnv) choose(ticker, date string) {
	f := e.a.spinOff.dlg.Fields()
	for i, id := range e.a.spinOff.securityIDs {
		for _, sec := range e.secs {
			if sec.ID == id && sec.Ticker == ticker {
				f[1].SelectedIndex = i
			}
		}
	}
	f[2].Value = date
}

// lookup starts a Lookup and runs its fetch now. The result is delivered when
// the test sends the message to Update.
func (e *spinOffLookupEnv) lookup(t *testing.T) tea.Msg {
	t.Helper()
	_, cmd := e.a.startSpinOffPriceLookup()
	if cmd == nil {
		t.Fatal("Lookup started no fetch")
	}
	return cmd()
}

func (e *spinOffLookupEnv) price() string { return e.a.spinOff.dlg.Fields()[5].Value }

// The close can be of an earlier day than the spin-off date (a weekend, or a
// session that is still open). The dialog then says of which day it is, and
// keeps the spin-off date: that is the date of the corporate action.
func TestSpinOffLookup_ShowsTheDateOfAnEarlierClose(t *testing.T) {
	e := newSpinOffLookupEnv(t)
	e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")

	e.a.Update(e.lookup(t))
	if e.price() != "5.84" {
		t.Errorf("price = %q, want 5.84", e.price())
	}
	if got := e.a.spinOff.dlg.Fields()[2].Value; got != "07/28/2024" {
		t.Errorf("the lookup changed the spin-off date to %q", got)
	}
	if msg := e.a.spinOff.dlg.Message(); !strings.Contains(msg, "07/26/2024") {
		t.Errorf("dialog message = %q, want the date of the close, 07/26/2024", msg)
	}
	notes := e.a.statusbar.Notifications()
	if len(notes) != 1 || !strings.Contains(notes[0].Text, "2024-07-26") {
		t.Errorf("notifications = %+v, want one with the date of the close", notes)
	}

	// A Lookup that gives the close of the date itself removes the message.
	e.provider.quotes["ONE"] = quoteUSD("2024-07-29", "6.00")
	e.choose("ONE", "07/29/2024")
	e.a.Update(e.lookup(t))
	if msg := e.a.spinOff.dlg.Message(); e.price() != "6.00" || msg != "" {
		t.Errorf("price = %q, message = %q, want 6.00 and no message", e.price(), msg)
	}
}

// Two Lookups can end in either order. Only the newest one fills the price.
func TestSpinOffLookup_OnlyTheNewestFillsTheDialog(t *testing.T) {
	e := newSpinOffLookupEnv(t)
	e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")
	e.provider.quotes["TWO"] = quoteUSD("2024-07-26", "91.00")

	first := e.lookup(t)
	e.choose("TWO", "07/28/2024")
	second := e.lookup(t)
	e.choose("ONE", "07/28/2024")
	third := e.lookup(t)
	e.a.Update(third)
	e.a.Update(first)
	e.a.Update(second)

	if e.price() != "5.84" || e.a.spinOff.dlg.ErrorMsg() != "" {
		t.Errorf("price = %q, error = %q, want the 5.84 of the newest Lookup", e.price(), e.a.spinOff.dlg.ErrorMsg())
	}
	if n := len(e.a.statusbar.Notifications()); n != 1 {
		t.Errorf("%d notifications, want 1", n)
	}
}

// A Lookup that ends after its dialog closed does nothing to the next one,
// also when that one has the same security and date.
func TestSpinOffLookup_LateReplyDoesNotReachTheNextDialog(t *testing.T) {
	for _, fails := range []bool{false, true} {
		e := newSpinOffLookupEnv(t)
		if !fails {
			e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")
		}
		late := e.lookup(t)
		e.a.closeSpinOffDialog()
		e.open()
		e.a.Update(late)
		if d := e.a.spinOff.dlg; e.price() != "" || d.ErrorMsg() != "" || d.Message() != "" {
			t.Errorf("fails=%v: the late reply changed the new dialog: price %q, error %q, message %q", fails, e.price(), d.ErrorMsg(), d.Message())
		}
	}
}

// When the user changes the security or the date while a Lookup runs, its
// price is not for what the dialog shows. It is not used, and the dialog says
// so: the user waits for a price. A change that was taken back is no change.
func TestSpinOffLookup_InputChangedWhileItRuns(t *testing.T) {
	for _, tc := range []struct {
		name, ticker, date string
		wantPrice          string
	}{
		{"security changed", "TWO", "07/28/2024", ""},
		{"date changed", "ONE", "07/29/2024", ""},
		{"changed back", "ONE", "07/28/2024", "5.84"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSpinOffLookupEnv(t)
			e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")
			reply := e.lookup(t)
			e.choose("TWO", "01/01/2024")
			e.choose(tc.ticker, tc.date)
			e.a.Update(reply)

			if e.price() != tc.wantPrice {
				t.Errorf("price = %q, want %q", e.price(), tc.wantPrice)
			}
			if told := strings.Contains(e.a.spinOff.dlg.ErrorMsg(), "changed"); told != (tc.wantPrice == "") {
				t.Errorf("dialog error = %q", e.a.spinOff.dlg.ErrorMsg())
			}
		})
	}
}

// The result of a Price dialog's Lookup replaces the date too. It must not
// replace a date that the user typed while the Lookup ran.
func TestPriceLookup_DateChangedWhileItRuns(t *testing.T) {
	for _, fails := range []bool{false, true} {
		e := newPriceReloadEnv(t)
		if !fails {
			e.provider.quotes[e.sec.Ticker] = quoteUSD("2026-03-02", "19.75")
		}
		press(e.a, tea.KeyPressMsg{Code: 'n', Text: "n"})
		fields := e.a.price.dlg.Fields()
		fields[0].Value = "2026-03-02"
		_, lookup := e.a.startPriceLookup()
		fields[0].Value = "2026-03-09"
		runCmd(t, e.a, lookup, 1)

		if fields[0].Value != "2026-03-09" || fields[1].Value != "" {
			t.Errorf("fails=%v: the dialog shows %q %q, want 2026-03-09 and no price", fails, fields[0].Value, fields[1].Value)
		}
		if msg := e.a.price.dlg.ErrorMsg(); !strings.Contains(msg, "changed") {
			t.Errorf("fails=%v: dialog error = %q, want one that says that the date changed", fails, msg)
		}
	}
}

// Two loads can be in flight when the user opens the dialog twice. The second
// one must not replace a dialog that the user types in already: only the
// newest load opens it.
func TestSpinOffDialog_OnlyTheNewestLoadOpensIt(t *testing.T) {
	e := newSpinOffLookupEnv(t)
	e.a.closeSpinOffDialog()
	first, second := e.a.loadSpinOffDialogData()(), e.a.loadSpinOffDialogData()()

	e.a.Update(first)
	if e.a.spinOff.IsVisible() {
		t.Error("the first load opened a dialog that the second one replaces")
	}
	e.a.Update(second)
	if !e.a.spinOff.IsVisible() {
		t.Fatal("the newest load did not open the dialog")
	}
	e.a.spinOff.dlg.Fields()[3].Value = "12"
	e.a.Update(first)
	if got := e.a.spinOff.dlg.Fields()[3].Value; got != "12" {
		t.Errorf("Resulting Shares = %q after the late first load, want the typed 12", got)
	}
}

// A Lookup of a dialog that new data replaced does not fill the new dialog,
// also when that one has the same security and date.
func TestSpinOffLookup_ReplacedDialogDropsTheLookup(t *testing.T) {
	e := newSpinOffLookupEnv(t)
	e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")
	late := e.lookup(t)
	e.open()
	e.a.Update(late)
	if e.price() != "" {
		t.Errorf("price = %q, want none: the Lookup was of the dialog before", e.price())
	}
}

// Execute while a Lookup runs reports the empty price. The Lookup that then
// fills it removes that error, and no error of another field.
func TestSpinOffLookup_SuccessClearsOnlyItsErrors(t *testing.T) {
	e := newSpinOffLookupEnv(t)
	e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")
	reply := e.lookup(t)
	e.a.submitSpinOffDialog()
	d := e.a.spinOff.dlg
	d.SetErrorMsg("Select a spin-off security first")
	f := d.Fields()
	if f[3].Error == "" || f[5].Error == "" {
		t.Fatalf("Execute gave the errors %q and %q, want one for the shares and one for the price", f[3].Error, f[5].Error)
	}
	e.a.Update(reply)
	if d.ErrorMsg() != "" || f[5].Error != "" {
		t.Errorf("after the Lookup: dialog error %q, price error %q, want none", d.ErrorMsg(), f[5].Error)
	}
	if f[3].Error == "" {
		t.Error("the Lookup removed the error of Resulting Shares")
	}
}

// The note names the day of the price in the field. It goes away when a new
// Lookup starts, and when the user changes the price, the security or the date.
func TestSpinOffLookup_NoteGoesWithItsPrice(t *testing.T) {
	typeIn := func(field int, keys ...tea.KeyPressMsg) func(*testing.T, *spinOffLookupEnv) {
		return func(_ *testing.T, e *spinOffLookupEnv) {
			e.a.spinOff.dlg.SetFocusIndex(field)
			press(e.a, keys...)
		}
	}
	for _, tc := range []struct {
		name     string
		do       func(*testing.T, *spinOffLookupEnv)
		wantNote bool
	}{
		{"new lookup starts", func(t *testing.T, e *spinOffLookupEnv) { e.lookup(t) }, false},
		{"lookup fails", func(t *testing.T, e *spinOffLookupEnv) {
			delete(e.provider.quotes, "ONE")
			e.a.Update(e.lookup(t))
		}, false},
		{"lookup refused", func(t *testing.T, e *spinOffLookupEnv) {
			reply := e.lookup(t)
			e.choose("TWO", "07/28/2024")
			e.a.Update(reply)
		}, false},
		{"price typed", typeIn(5, typed("1")...), false},
		{"price pasted", func(_ *testing.T, e *spinOffLookupEnv) {
			e.a.spinOff.dlg.SetFocusIndex(5)
			e.a.Update(tea.PasteMsg{Content: "7"})
		}, false},
		{"date typed", typeIn(2, typed("1")...), false},
		{"security changed", typeIn(1, tea.KeyPressMsg{Code: tea.KeyDown}, tea.KeyPressMsg{Code: tea.KeyEnter}), false},
		{"shares typed", typeIn(3, typed("9")...), true},
		{"focus moved", typeIn(3, priceDlgTab), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newSpinOffLookupEnv(t)
			e.provider.quotes["ONE"] = quoteUSD("2024-07-26", "5.84")
			e.a.Update(e.lookup(t))
			if e.a.spinOff.dlg.Message() == "" {
				t.Fatal("the Lookup of an earlier close gave no note")
			}
			tc.do(t, e)
			if got := e.a.spinOff.dlg.Message(); (got != "") != tc.wantNote {
				t.Errorf("note = %q, price = %q, want a note: %v", got, e.price(), tc.wantNote)
			}
		})
	}
}

// Save while a Lookup runs reports the empty price. The Lookup that then fills
// it removes that error.
func TestPriceLookup_SuccessClearsTheError(t *testing.T) {
	e := newPriceReloadEnv(t)
	e.provider.quotes[e.sec.Ticker] = quoteUSD("2026-03-02", "19.75")
	press(e.a, tea.KeyPressMsg{Code: 'n', Text: "n"})
	d := e.a.price.dlg
	d.Fields()[0].Value = "2026-03-02"
	_, lookup := e.a.startPriceLookup()
	e.a.submitPriceDialog()
	if d.ErrorMsg() != "Price is required." {
		t.Fatalf("Save gave the error %q, want \"Price is required.\"", d.ErrorMsg())
	}
	runCmd(t, e.a, lookup, 1)
	if d.ErrorMsg() != "" || d.Fields()[1].Value != "19.75" {
		t.Errorf("after the Lookup: error %q, price %q, want no error and 19.75", d.ErrorMsg(), d.Fields()[1].Value)
	}
}

// The merger confirmation shows the data of the merger that Merge executes. The
// data of a merger that the user replaced, or closed, must not show.
func TestMergerConfirm_OnlyTheNewestLoadShows(t *testing.T) {
	a, secs := newAppWithSecurities(t, "ONE", "TWO", "TRE")
	load := func(source *security.Security) tea.Msg {
		t.Helper()
		a.mergerConfirm.params = &mergerConfirmParams{sourceSecurityID: source.ID, targetSecurityID: secs[2].ID, mergerDate: types.NewDate(2024, time.July, 26)}
		return a.loadMergerConfirmData()()
	}
	first, second := load(secs[0]), load(secs[1])

	a.Update(first)
	if a.mergerConfirm.data != nil {
		t.Errorf("the overlay shows the merger of %s, but Merge executes the one of TWO", a.mergerConfirm.data.sourceTicker)
	}
	a.Update(second)
	a.Update(first)
	if d := a.mergerConfirm.data; d == nil || d.sourceTicker != "TWO" {
		t.Errorf("overlay data = %+v, want the merger of TWO", d)
	}

	a.closeMergerConfirmation()
	a.Update(second)
	if a.mergerConfirm.data != nil {
		t.Error("the data of a closed confirmation opened it again")
	}
}
