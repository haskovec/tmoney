// The price import dialog (bulk CSV import). It is a modal surface registered
// in modals(), not view code: the Prices view opens it, and the modal registry
// routes its keys and paints it.

package tui

import (
	"context"
	"fmt"
	"os"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/price"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/types"
)

// buildImportPriceDialog builds the dialog for importing prices from CSV.
func buildImportPriceDialog() *dialog.Dialog {
	d := dialog.NewDialog("Import Prices")

	f := d.AddTextField("CSV File", "", "Path to CSV file", 0)
	f.Required = true

	d.AddCheckboxField("Overwrite existing", false)

	d.SetButtons([]dialog.DialogButton{
		{Label: "Import", Primary: true},
		{Label: "Cancel"},
	})

	return d
}

// handlePriceImportDialogKey handles key presses in the import dialog.
func (a *App) handlePriceImportDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	return a.priceImportDialogAction(a.priceImportDialog.HandleKey(msg))
}

// priceImportDialogAction dispatches a DialogAction for the price import dialog, from either input path.
func (a *App) priceImportDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionCancel:
		a.priceImportDialog.SetVisible(false)
		a.priceImportDialog = nil
		return a, nil
	case dialog.DialogActionSubmit:
		return a.submitImportPriceDialog()
	}
	return a, nil
}

// submitImportPriceDialog processes the import dialog submission.
func (a *App) submitImportPriceDialog() (tea.Model, tea.Cmd) {
	fields := a.priceImportDialog.Fields()
	a.priceImportDialog.ClearErrors()

	filePath := strings.TrimSpace(fields[0].Value)
	if filePath == "" {
		a.priceImportDialog.SetErrorMsg("CSV file path is required.")
		return a, nil
	}
	// A leading "~" is the home folder, as in File > Open; the os does not
	// expand it, so the import could not open "~/prices.csv".
	filePath, err := db.ExpandHome(filePath)
	if err != nil {
		a.priceImportDialog.SetErrorMsg(err.Error())
		return a, nil
	}

	overwrite := fields[1].Checked

	return a, a.saveOpenDialog(a.importPrices(filePath, overwrite))
}

// importPrices imports prices from a CSV file.
func (a *App) importPrices(filePath string, overwrite bool) tea.Cmd {
	svc := a.services
	file, save := a.fileOfOpen(), a.undoable("Import prices")
	return asWrite(file, func(ctx context.Context) tea.Msg {
		if svc.Price == nil || svc.Security == nil {
			return errMsg{err: fmt.Errorf("services not available")}
		}

		f, err := os.Open(filePath)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to open file: %w", err)}
		}
		defer f.Close()

		result, err := imexport.ParsePriceCSV(f)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to parse CSV: %w", err)}
		}

		if result.HasErrors() {
			var msgs []string
			for _, e := range result.Errors {
				msgs = append(msgs, fmt.Sprintf("line %d: %s", e.Line, e.Message))
			}
			return errMsg{err: fmt.Errorf("CSV errors:\n%s", strings.Join(msgs, "\n"))}
		}

		// Resolve tickers to security IDs
		var prices []*price.Price
		var securityIDs []types.ID
		seen := make(map[types.ID]bool)
		var refused []string
		for _, rec := range result.Records {
			sec, reason, err := imexport.PriceSecurity(ctx, svc.Security, rec)
			if err != nil {
				return errMsg{err: fmt.Errorf("line %d: failed to look up ticker %q: %w", rec.SourceLine, rec.Ticker, err)}
			}
			if sec == nil {
				refused = append(refused, fmt.Sprintf("line %d: %s", rec.SourceLine, reason))
				continue
			}
			if sec.Hidden {
				refused = append(refused, fmt.Sprintf("line %d: security %q is hidden", rec.SourceLine, rec.Ticker))
				continue
			}
			prices = append(prices, price.NewPrice(sec.ID, rec.Date, rec.Price, price.SourceImport))
			if !seen[sec.ID] {
				seen[sec.ID] = true
				securityIDs = append(securityIDs, sec.ID)
			}
		}

		// As with a CSV error, one bad row stops the import: the dialog stays
		// open, and the user corrects the file and imports it whole.
		if len(refused) > 0 {
			const shown = 5
			if more := len(refused) - shown; more > 0 {
				refused = append(refused[:shown], fmt.Sprintf("and %d more", more))
			}
			return errMsg{err: fmt.Errorf("no price was imported:\n%s", strings.Join(refused, "\n"))}
		}

		var importResult *price.BulkImportResult
		if err := save(ctx, func(ctx context.Context) (err error) {
			importResult, err = svc.Price.BulkImport(ctx, prices, overwrite)
			return err
		}); err != nil {
			return errMsg{err: fmt.Errorf("import failed: %w", err)}
		}

		return priceImportedMsg{
			total:       importResult.Total,
			imported:    importResult.Imported,
			skipped:     importResult.Skipped,
			securityIDs: securityIDs,
			fileOf:      file,
		}
	})
}
