// The Price add/edit dialog. It is a modal surface registered in modals(), not
// view code: the Prices view opens it, and the modal registry routes its keys
// and paints it.

package tui

import (
	"context"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// priceSurface is the Price add/edit dialog's state. mode selects add vs edit;
// editID is meaningful only when mode is priceDialogModeEdit.
//
// The surface keeps the security that the dialog was opened for (securityID,
// ticker). A save and a Lookup must not read it from the Prices view: a reload
// of the view (the end of a bulk refresh, or a late load) can replace the
// view's data while the dialog is open, and the list's data has no security.
//
// lookups numbers the Lookups of the dialog (see loadOf): only the result of
// the newest one fills the dialog. A new or closed surface is zero, so the
// result of a Lookup of a dialog that is closed is dropped too.
type priceSurface struct {
	modalSurface
	mode       priceDialogMode
	editID     types.ID
	securityID types.ID
	ticker     string
	lookups    loadSeq
}

// newPriceSurface returns the visible Price dialog d for sec. editID is the
// row that an edit changes, or types.NilID for an add.
func newPriceSurface(d *dialog.Dialog, mode priceDialogMode, sec *security.Security, editID types.ID) priceSurface {
	d.SetVisible(true)
	return priceSurface{
		dlg:        d,
		mode:       mode,
		editID:     editID,
		securityID: sec.ID,
		ticker:     sec.Ticker,
	}
}

// IsVisible must be declared here rather than promoted from modalSurface — see
// the note on modalSurface.
func (s *priceSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

type priceDialogMode int

const (
	priceDialogModeAdd priceDialogMode = iota
	priceDialogModeEdit
)

// buildAddPriceDialog builds the dialog for adding a new price.
func buildAddPriceDialog(sec *security.Security) *dialog.Dialog {
	d := dialog.NewDialog(fmt.Sprintf("Add Price — %s", securityLabel(sec)))

	today := time.Now().Format("2006-01-02")
	f := d.AddDateFieldISO("Date", today)
	f.Required = true

	f = d.AddTextField("Price", "", "e.g. 185.50", 15)
	f.Required = true

	d.SetButtons(priceDialogButtons(sec))

	return d
}

// priceDialogButtons returns the price dialog's buttons. The provider Lookup
// button is offered only when the security has a ticker — a tickerless
// security (e.g. a collective trust) cannot be fetched from a price provider,
// so its price comes from manual entry or transactions.
func priceDialogButtons(sec *security.Security) []dialog.DialogButton {
	buttons := []dialog.DialogButton{{Label: "Save", Primary: true}}
	if sec.Ticker != "" {
		buttons = append(buttons, dialog.DialogButton{Label: "Lookup", Action: dialog.DialogActionAlternate})
	}
	return append(buttons, dialog.DialogButton{Label: "Cancel"})
}

// buildEditPriceDialog builds the dialog for editing an existing price.
func buildEditPriceDialog(sec *security.Security, p *price.Price) *dialog.Dialog {
	d := dialog.NewDialog(fmt.Sprintf("Edit Price — %s", securityLabel(sec)))

	dateStr := p.Date.Time().Format("2006-01-02")
	f := d.AddDateFieldISO("Date", dateStr)
	f.Required = true

	priceStr := perShareFieldValue(p.Price)
	f = d.AddTextField("Price", priceStr, "e.g. 185.50", 15)
	f.Required = true

	d.SetButtons(priceDialogButtons(sec))

	return d
}

// handlePriceDialogKey handles key presses in the price add/edit dialog.
func (a *App) handlePriceDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.priceDialogAction(a.price.dlg.HandleKey(msg))
}

// priceDialogAction dispatches a DialogAction for the price dialog, from either input path.
func (a *App) priceDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionCancel:
		a.price = priceSurface{}
		return a, nil
	case dialog.DialogActionSubmit:
		return a.submitPriceDialog()
	case dialog.DialogActionAlternate:
		return a.startPriceLookup()
	}
	return a, nil
}

// priceLookupResultMsg carries the outcome of a Lookup-button provider fetch.
// Its loadOf drops it when the dialog made a later Lookup, or closed, before
// it came back: two Lookups for two dates can end in either order. asked is the
// text of the Date field that the Lookup was for.
type priceLookupResultMsg struct {
	asked    string
	price    types.Money
	date     types.Date
	currency string
	err      error
	fileOf
	loadOf
}

// startPriceLookup reads the dialog's current date and the dialog's security,
// and kicks off an async provider fetch to fill the Price field.
func (a *App) startPriceLookup() (tea.Model, tea.Cmd) {
	if a.price.dlg == nil || a.price.ticker == "" {
		return a, nil
	}
	fields := a.price.dlg.Fields()
	if len(fields) < 2 {
		return a, nil
	}
	a.price.dlg.SetErrorMsg("")
	return a, a.lookupPriceCmd(a.price.lookups.tag(), a.price.ticker, strings.TrimSpace(fields[0].Value))
}

// lookupPriceCmd fetches the provider's close on/before the given date for the
// ticker and delivers it as a priceLookupResultMsg tagged with load.
func (a *App) lookupPriceCmd(load loadOf, ticker, dateStr string) tea.Cmd {
	svc := a.services
	file := a.fileOfOpen()
	return asLoad(file, func(ctx context.Context) tea.Msg {
		date, err := types.ParseDate(dateStr)
		if err != nil {
			return priceLookupResultMsg{asked: dateStr, err: fmt.Errorf("enter a valid date first (YYYY-MM-DD)"), fileOf: file, loadOf: load}
		}
		if svc.Price == nil {
			return priceLookupResultMsg{asked: dateStr, err: fmt.Errorf("price service not available"), fileOf: file, loadOf: load}
		}
		provider, err := svc.Price.ProviderRegistry().Get(defaultRefreshProviderName)
		if err != nil {
			return priceLookupResultMsg{asked: dateStr, err: err, fileOf: file, loadOf: load}
		}
		quote, err := provider.FetchQuoteOn(ctx, ticker, date)
		if err != nil {
			return priceLookupResultMsg{asked: dateStr, err: err, fileOf: file, loadOf: load}
		}
		return priceLookupResultMsg{asked: dateStr, price: quote.Price, date: quote.Date, currency: quote.Currency, fileOf: file, loadOf: load}
	})
}

// handlePriceLookupResult fills the Price (and resolved Date) fields from a
// completed lookup, or surfaces the error on the still-open dialog. The result
// of an older Lookup, or of a closed dialog, is dropped (see
// priceSurface.lookups); Update drops it before it comes here.
func (a *App) handlePriceLookupResult(msg priceLookupResultMsg) (tea.Model, tea.Cmd) {
	if a.price.dlg == nil || msg.superseded() {
		return a, nil
	}
	fields := a.price.dlg.Fields()
	// The result replaces the date too, so it must not land on a date that the
	// user typed after the Lookup started.
	if len(fields) >= 1 && strings.TrimSpace(fields[0].Value) != msg.asked {
		a.price.dlg.SetErrorMsg("The date changed during the lookup. Use Lookup again.")
		return a, nil
	}
	if msg.err != nil {
		a.price.dlg.SetErrorMsg("Lookup failed: " + msg.err.Error())
		return a, nil
	}
	// Save while the Lookup ran can have reported the empty price.
	a.price.dlg.SetErrorMsg("")
	if len(fields) >= 2 {
		// fields[0] is a masked FieldDate: it overwrites digits from the
		// first one, so its cursor must stay at 0 — no prefillField here.
		fields[0].Value = msg.date.Time().Format("2006-01-02")
		prefillField(fields[1], perShareFieldValue(msg.price))
	}
	a.statusbar.AddNotification(
		fmt.Sprintf("Fetched %s %s on %s", perShareFieldValue(msg.price), msg.currency, msg.date.String()),
		widget.NotificationInfo,
	)
	return a, nil
}

// submitPriceDialog processes the price dialog submission.
func (a *App) submitPriceDialog() (tea.Model, tea.Cmd) {
	fields := a.price.dlg.Fields()
	a.price.dlg.ClearErrors()

	dateStr := strings.TrimSpace(fields[0].Value)
	priceStr := strings.TrimSpace(fields[1].Value)

	if dateStr == "" {
		a.price.dlg.SetErrorMsg("Date is required.")
		return a, nil
	}
	if priceStr == "" {
		a.price.dlg.SetErrorMsg("Price is required.")
		return a, nil
	}

	date, err := types.ParseDate(dateStr)
	if err != nil {
		a.price.dlg.SetErrorMsg("Invalid date format. Use YYYY-MM-DD.")
		return a, nil
	}

	amount, err := types.NewMoney(priceStr)
	if err != nil {
		a.price.dlg.SetErrorMsg("Invalid price value.")
		return a, nil
	}

	if amount.IsZero() || !amount.IsPositive() {
		a.price.dlg.SetErrorMsg("Price must be positive.")
		return a, nil
	}

	// The result of a Lookup that still runs must not change the date and the
	// price that this saves.
	a.price.lookups = 0

	if a.price.mode == priceDialogModeAdd {
		return a, a.saveOpenDialog(a.createPrice(a.price.securityID, date, amount))
	}
	return a, a.saveOpenDialog(a.updatePrice(a.price.editID, a.price.securityID, date, amount))
}

// createPrice creates a new price via the service.
func (a *App) createPrice(securityID types.ID, date types.Date, amount types.Money) tea.Cmd {
	svc := a.services
	file, save := a.fileOfOpen(), a.undoable("Add price")
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Price == nil {
			return errMsg{err: fmt.Errorf("price service not available")}
		}

		p := price.NewPrice(securityID, date, amount, price.SourceManual)
		if err := save(ctx, func(ctx context.Context) error { return svc.Price.AddPrice(ctx, p) }); err != nil {
			return errMsg{err: err}
		}
		return priceAddedMsg{securityID: securityID, fileOf: file}
	})
}

// updatePrice writes the edit to the dialog's row (id) via the service; a new
// date moves the row.
func (a *App) updatePrice(id, securityID types.ID, date types.Date, amount types.Money) tea.Cmd {
	svc := a.services
	file, save := a.fileOfOpen(), a.undoable("Edit price")
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Price == nil {
			return errMsg{err: fmt.Errorf("price service not available")}
		}

		p := price.NewPrice(securityID, date, amount, price.SourceManual)
		p.ID = id
		if err := save(ctx, func(ctx context.Context) error { return svc.Price.EditPrice(ctx, p) }); err != nil {
			return errMsg{err: err}
		}
		return priceUpdatedMsg{securityID: securityID, fileOf: file}
	})
}
