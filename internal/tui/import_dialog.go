package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/imexport"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/types"
)

// importDialogStep is the current step of the import workflow.
type importDialogStep int

const (
	importStepOptions importDialogStep = iota
	importStepSourcePicker
	importStepConfirm
)

// Format options shown in the dialog. The first entry means auto-detect.
var importFormatOptions = []string{"Auto-detect", "CSV", "QIF", "OFX/QFX"}

// Duplicate handling options shown in the dialog.
var importDuplicateOptions = []string{
	"None (no duplicate detection)",
	"Skip duplicates",
	"Update duplicates",
}

// importDialogState holds state shared across the import dialog steps.
type importDialogState struct {
	step       importDialogStep
	accountIDs []types.ID
	// Captured from the options dialog — needed when we run the preview cmd
	// and again at confirm time to summarise to the user.
	filePath          string
	accountID         types.ID
	accountName       string
	format            imexport.Format
	duplicateHandling imexport.DuplicateHandling
	// sourceAccount is set when the user picks one source account out of a
	// multi-account CSV. When non-empty the preview is filtered to only
	// rows whose Account column matches.
	sourceAccount string
	// sourceOptions is populated when the parse step finds multiple source
	// accounts in the file; the picker dialog renders these.
	sourceOptions []string
	// Result of the parse + match preview, populated before showing the
	// confirm dialog.
	preview *imexport.ImportResult
}

// importPreviewedMsg is sent when the import preview has finished parsing
// and matching the file.
type importPreviewedMsg struct {
	state  *importDialogState
	result *imexport.ImportResult
	fileOf
	loadOf
}

// importNeedsSourceMsg is sent when the parsed file contains rows for more
// than one source account; the user must pick which one to import before
// the preview can run.
type importNeedsSourceMsg struct {
	state   *importDialogState
	sources []string
	fileOf
	loadOf
}

// importCompletedMsg is sent when the import has been executed. It is tagged
// with the file of the import, as the success of a write is (see fileOf); the
// rows that failed come in an errMsg of their own, which is not tagged.
type importCompletedMsg struct {
	created   int
	updated   int
	unchanged int
	skipped   int
	failed    int
	// noCategory lists the categories that rows named but that are not on
	// file: those rows went in with no category.
	noCategory []imexport.UnknownCategory
	// notTransfers lists the transfer accounts that rows named but that are
	// not on file: those rows went in as plain rows.
	notTransfers []imexport.UnknownCategory
	fileOf
}

// buildImportOptionsDialog creates the first-step dialog asking for file
// path, target account, format, and duplicate handling.
func buildImportOptionsDialog(accounts []*account.Account, defaultAccountID types.ID) (*dialog.Dialog, []types.ID) {
	d := dialog.NewDialog("Import Transactions")
	d.SetWidth(64)

	pathField := d.AddTextField("File", "", "Path to .csv, .qif, .ofx or .qfx file", 0)
	pathField.Required = true

	options := make([]string, 0, len(accounts))
	ids := make([]types.ID, 0, len(accounts))
	selected := 0
	for i, a := range accounts {
		options = append(options, a.Name)
		ids = append(ids, a.ID)
		if !defaultAccountID.IsNil() && a.ID == defaultAccountID {
			selected = i
		}
	}
	if len(options) == 0 {
		options = []string{"(no accounts)"}
	}
	d.AddComboField("Account", options, selected)

	d.AddSelectField("Format", importFormatOptions, 0)
	d.AddSelectField("Duplicates", importDuplicateOptions, 0)

	d.SetButtons([]dialog.DialogButton{
		{Label: "Preview", Primary: true},
		{Label: "Cancel"},
	})
	d.SetVisible(true)
	return d, ids
}

// buildImportSourcePickerDialog creates the dialog shown when the file
// contains rows for more than one source account. The user picks exactly
// one source to import in this pass.
func buildImportSourcePickerDialog(sources []string, target string) *dialog.Dialog {
	d := dialog.NewDialog("Pick Source Account")
	d.SetWidth(64)

	d.AddTextField("Importing into", target, "", 0)
	d.AddTextField("File contains", fmt.Sprintf("%d accounts — pick one", len(sources)), "", 0)
	d.AddComboField("Source account", sources, 0)

	d.SetButtons([]dialog.DialogButton{
		{Label: "Continue", Primary: true},
		{Label: "Cancel"},
	})
	d.SetVisible(true)
	return d
}

// buildImportConfirmDialog creates the second-step dialog showing the
// import preview summary and asking the user to confirm or cancel.
//
// The summary is composed of plain text fields. They are technically
// editable but no submit handler reads them — only state.preview is used
// when the user confirms. Default focus is on the primary button so a
// single Enter confirms.
func buildImportConfirmDialog(state *importDialogState) *dialog.Dialog {
	d := dialog.NewDialog("Confirm Import")
	d.SetWidth(64)

	r := state.preview
	d.AddTextField("File", state.filePath, "", 0)
	if state.sourceAccount != "" {
		d.AddTextField("Source", state.sourceAccount, "", 0)
	}
	d.AddTextField("Target account", state.accountName, "", 0)

	parsed := len(r.Rows)
	dateRange := "(none)"
	if parsed > 0 {
		dateRange = fmt.Sprintf("%s to %s", r.DateFrom.String(), r.DateTo.String())
	}
	d.AddTextField("Parsed", fmt.Sprintf("%d transactions", parsed), "", 0)
	d.AddTextField("Will create", fmt.Sprintf("%d new", r.NewCount()), "", 0)
	d.AddTextField("Will update", fmt.Sprintf("%d matched", r.MatchCount()), "", 0)
	d.AddTextField("Will skip", fmt.Sprintf("%d duplicates", r.SkipCount()), "", 0)
	if r.ReviewCount() > 0 {
		d.AddTextField("Needs review", fmt.Sprintf("%d (will be created)", r.ReviewCount()), "", 0)
	}
	if refusals := r.Refusals(); len(refusals) > 0 {
		d.AddTextField("Will refuse", fmt.Sprintf("%d (will not be imported)", len(refusals)), "", 0)
		d.SetMessage(importRefusalsMessage(refusals))
	}
	if n := len(r.NewPayees()); n > 0 {
		d.AddTextField("New payees", fmt.Sprintf("%d (will be created)", n), "", 0)
	}
	if unknown := r.UnknownCategories(); len(unknown) > 0 {
		d.AddTextField("No category", "not on file: "+imexport.UnknownCategoriesText(unknown), "", 0)
	}
	if unknown := r.UnknownTransferAccounts(); len(unknown) > 0 {
		d.AddTextField("Not transfers", "account not on file: "+imexport.UnknownCategoriesText(unknown), "", 0)
	}
	d.AddTextField("Date range", dateRange, "", 0)
	if total := r.TotalAmount(); !total.IsZero() {
		d.AddTextField("Net amount", total.String(), "", 0)
	}
	if len(r.Errors) > 0 {
		d.AddTextField("Parse errors", fmt.Sprintf("%d encountered", len(r.Errors)), "", 0)
		maxN := min(5, len(r.Errors))
		errPreview := strings.Join(r.Errors[:maxN], "; ")
		if len(r.Errors) > maxN {
			errPreview += " …"
		}
		d.AddTextField("First errors", errPreview, "", 0)
	}

	primary := "Import"
	if parsed == 0 {
		primary = "Close"
	}
	d.SetButtons([]dialog.DialogButton{
		{Label: primary, Primary: true},
		{Label: "Cancel"},
	})
	// Focus the primary button so Enter immediately confirms.
	d.SetFocusIndex(len(d.Fields()))
	d.SetVisible(true)
	return d
}

// importRefusalsMessage lists the first rows that the import will refuse. It
// is the message of the dialog, which wraps, as a reason is longer than a
// field.
func importRefusalsMessage(refusals []string) string {
	lines := []string{"These rows will not be imported:"}
	if len(refusals) == 1 {
		lines[0] = "This row will not be imported:"
	}
	shown := min(5, len(refusals))
	lines = append(lines, refusals[:shown]...)
	if more := len(refusals) - shown; more > 0 {
		lines = append(lines, fmt.Sprintf("… and %d more", more))
	}
	return strings.Join(lines, "\n")
}

// importFormatFromIndex maps a select-field index to the corresponding
// imexport.Format. Index 0 means auto-detect, in which case the empty
// format is returned and the caller should call imexport.DetectFormat.
func importFormatFromIndex(idx int) imexport.Format {
	switch idx {
	case 1:
		return imexport.FormatCSV
	case 2:
		return imexport.FormatQIF
	case 3:
		return imexport.FormatOFX
	default:
		return ""
	}
}

// importDuplicateFromIndex maps a select-field index to the corresponding
// duplicate handling mode.
func importDuplicateFromIndex(idx int) imexport.DuplicateHandling {
	switch idx {
	case 1:
		return imexport.DuplicateHandlingSkip
	case 2:
		return imexport.DuplicateHandlingUpdate
	default:
		return imexport.DuplicateHandlingNone
	}
}

// startImport opens the import options dialog populated from the current
// account list. Called from the File menu action handler.
func (a *App) startImport() tea.Cmd {
	svc := a.services
	var defaultID types.ID
	if a.sidebar != nil {
		defaultID = a.sidebar.SelectedAccountID()
	}
	file, load := a.fileOfOpen(), a.opening.tag()
	return load.failing(asLoad(file, func(ctx context.Context) tea.Msg {
		if svc.Account == nil {
			return errMsg{err: fmt.Errorf("account service not available"), fileOf: file}
		}
		accounts, err := svc.Account.List(ctx, true)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to list accounts: %w", err), fileOf: file}
		}
		return importDialogOpenMsg{accounts: accounts, defaultAccountID: defaultID, fileOf: file, loadOf: load}
	}))
}

// importDialogOpenMsg carries the loaded account list back to the Update
// loop so the dialog can be built on the main goroutine.
type importDialogOpenMsg struct {
	accounts         []*account.Account
	defaultAccountID types.ID
	fileOf
	loadOf
}

// importSurface is the import workflow's state. One dialog handle serves all
// three steps; state carries the parse and preview results between them.
//
// previews numbers the previews (see loadOf): only the newest one moves the
// dialog to its next step, and never one of a dialog that is closed or that
// moved on. App.opening cannot do this, because the dialog stays open while a
// preview runs.
type importSurface struct {
	modalSurface
	state    *importDialogState
	previews loadSeq
}

// IsVisible must be declared here rather than promoted from modalSurface — see
// the note on modalSurface.
func (s *importSurface) IsVisible() bool { return s != nil && s.dlg.IsVisible() }

// showOptions opens the workflow at its first step, the options form. Each of
// the three steps replaces the whole surface rather than editing it in place,
// so no field of the previous step can survive into the next one.
func (s *importSurface) showOptions(accounts []*account.Account, defaultAccountID types.ID) {
	d, ids := buildImportOptionsDialog(accounts, defaultAccountID)
	*s = importSurface{
		dlg:   d,
		state: &importDialogState{step: importStepOptions, accountIDs: ids},
	}
}

// showSourcePicker moves to the source picker, the step a multi-source file
// inserts before the preview.
func (s *importSurface) showSourcePicker(state *importDialogState, sources []string) {
	state.step = importStepSourcePicker
	state.sourceOptions = sources
	*s = importSurface{
		dlg:   buildImportSourcePickerDialog(sources, state.accountName),
		state: state,
	}
}

// showConfirm moves to the final step, the preview of what the import will do.
func (s *importSurface) showConfirm(state *importDialogState, result *imexport.ImportResult) {
	state.preview = result
	state.step = importStepConfirm
	*s = importSurface{
		dlg:   buildImportConfirmDialog(state),
		state: state,
	}
}

// closeImportDialog clears the import dialog state.
func (a *App) closeImportDialog() {
	a.importer = importSurface{}
}

// handleImportDialogKey routes keys to the import dialog and dispatches
// the appropriate submit handler based on which step the dialog is on.
func (a *App) handleImportDialogKey(msg tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	if a.importer.dlg == nil {
		return a, nil
	}
	return a.importDialogAction(a.importer.dlg.HandleKey(msg))
}

// importDialogAction dispatches a DialogAction for the import dialog, from either input path.
func (a *App) importDialogAction(action dialog.DialogAction) (tea.Model, tea.Cmd) {
	switch action {
	case dialog.DialogActionCancel:
		a.closeImportDialog()
		return a, nil
	case dialog.DialogActionSubmit:
		return a.submitImportDialog()
	}
	return a, nil
}

// submitImportDialog dispatches the right submit handler based on the
// current step of the import workflow.
func (a *App) submitImportDialog() (tea.Model, tea.Cmd) {
	if a.importer.dlg == nil || a.importer.state == nil {
		return a, nil
	}
	switch a.importer.state.step {
	case importStepOptions:
		return a.submitImportOptions()
	case importStepSourcePicker:
		return a.submitImportSourcePicker()
	case importStepConfirm:
		return a.submitImportConfirm()
	}
	return a, nil
}

// submitImportSourcePicker captures the user's source-account choice and
// re-runs the preview filtered to that account.
func (a *App) submitImportSourcePicker() (tea.Model, tea.Cmd) {
	state := a.importer.state
	d := a.importer.dlg
	if state == nil || d == nil {
		return a, nil
	}
	d.ClearErrors()
	fields := d.Fields()
	if len(fields) < 3 {
		return a, nil
	}
	picked := fields[2].SelectedOption()
	if picked == "" {
		d.SetErrorMsg("Pick a source account.")
		return a, nil
	}
	next := *state
	next.sourceAccount = picked
	return a, a.runImportPreview(next)
}

// submitImportOptions validates the options dialog inputs, captures them
// onto importDialogState, and kicks off the preview command.
func (a *App) submitImportOptions() (tea.Model, tea.Cmd) {
	d := a.importer.dlg
	state := a.importer.state
	d.ClearErrors()

	fields := d.Fields()
	if len(fields) < 4 {
		return a, nil
	}

	path := strings.TrimSpace(fields[0].Value)
	if path == "" {
		fields[0].Error = "File path is required"
		return a, nil
	}
	// A leading "~" is the home folder, as in File > Open; the os does not
	// expand it, so the preview could not open "~/statement.qif".
	path, err := db.ExpandHome(path)
	if err != nil {
		fields[0].Error = err.Error()
		return a, nil
	}

	if len(state.accountIDs) == 0 {
		d.SetErrorMsg("No accounts available; create one before importing.")
		return a, nil
	}
	accountIdx := fields[1].SelectedIndex
	if accountIdx < 0 || accountIdx >= len(state.accountIDs) {
		d.SetErrorMsg("Select a target account.")
		return a, nil
	}

	next := *state
	next.filePath = path
	next.accountID = state.accountIDs[accountIdx]
	next.accountName = fields[1].SelectedOption()
	next.format = importFormatFromIndex(fields[2].SelectedIndex)
	next.duplicateHandling = importDuplicateFromIndex(fields[3].SelectedIndex)

	// Don't dismiss the dialog here — leave it on screen until the preview
	// returns so the user has visual feedback that something is happening.
	return a, a.runImportPreview(next)
}

// runImportPreview reads, parses, and matches the import file.
//
// If the file contains rows for more than one source account *and* the
// user hasn't already picked one (state.sourceAccount empty), it returns
// importNeedsSourceMsg so the picker dialog opens. Once the user has
// chosen, this re-runs filtered to that source.
// The services are copied before the closure so a later switchDatabase
// cannot retarget a command already in flight. Never call app.NewServices
// here: the constructor heals data as a side effect.
//
// state is a copy, and the command gives it back in its message, with the
// format that it detected. The dialog stays on screen while the preview
// runs, so the Update loop can write the dialog's own state at the same
// time (a second Enter); a preview that wrote that state, or read it, raced
// with it. A preview that fails changes nothing that the dialog holds: the
// Update loop takes the state from the message only on success (HIGH-37).
func (a *App) runImportPreview(state importDialogState) tea.Cmd {
	database := a.db
	svc := a.services
	file, load := a.fileOfOpen(), a.importer.previews.tag()
	return load.failing(asFileLoad(file, func(ctx context.Context) tea.Msg {
		format := state.format
		if format == "" {
			detected, err := imexport.DetectFormat(state.filePath)
			if err != nil {
				return errMsg{err: fmt.Errorf("cannot detect format: %w (use the Format dropdown to choose)", err), fileOf: file}
			}
			format = detected
			state.format = detected
		}

		f, err := os.Open(state.filePath)
		if err != nil {
			return errMsg{err: fmt.Errorf("failed to open file: %w", err), fileOf: file}
		}
		defer f.Close()

		importSvc, err := newImportService(database, svc)
		if err != nil {
			return errMsg{err: err, fileOf: file}
		}

		parseResult, err := importSvc.Parse(f, format)
		if err != nil {
			return errMsg{err: fmt.Errorf("import parse failed: %w", err), fileOf: file}
		}

		sources := imexport.DistinctAccounts(parseResult)
		if len(sources) > 1 && state.sourceAccount == "" {
			return importNeedsSourceMsg{state: &state, sources: sources, fileOf: file, loadOf: load}
		}
		if state.sourceAccount != "" {
			parseResult = imexport.FilterByAccount(parseResult, state.sourceAccount)
		}

		result, err := importSvc.PreviewRecords(ctx, parseResult, state.accountID, imexport.ImportOptions{
			Format:            format,
			DuplicateHandling: state.duplicateHandling,
		})
		if err != nil {
			return errMsg{err: fmt.Errorf("import preview failed: %w", err), fileOf: file}
		}
		return importPreviewedMsg{state: &state, result: result, fileOf: file, loadOf: load}
	}))
}

// submitImportConfirm executes the import after the user has reviewed the
// preview summary.
func (a *App) submitImportConfirm() (tea.Model, tea.Cmd) {
	state := a.importer.state
	if state == nil || state.preview == nil {
		a.closeImportDialog()
		return a, nil
	}
	// If nothing was parsed there's nothing to do — just close.
	if len(state.preview.Rows) == 0 {
		a.closeImportDialog()
		return a, nil
	}
	return a, a.saveOpenDialog(a.runImportExecute(state))
}

// runImportExecute applies the import to the database. Execute writes the
// result of each row into its ImportResult, on the command's goroutine, so it
// gets a copy: the dialog stays open with state while the command runs.
//
// Each row commits on its own. When some rows went in and others failed, the
// command gives two messages, as the auto-post of the open does: the summary
// in importCompletedMsg, tagged with its file, and the failed rows in an
// errMsg, which is not tagged, so that they show also after a File > Open. The
// dialog closes then: a second Import would write the rows that went in again.
// When every row failed, the file did not change, so the command gives the
// errMsg alone, which leaves the dialog open.
func (a *App) runImportExecute(state *importDialogState) tea.Cmd {
	database := a.db
	svc := a.services
	file := a.fileOfOpen()
	preview, accountID := *state.preview, state.accountID
	preview.Rows = slices.Clone(preview.Rows)
	preview.Errors = slices.Clone(preview.Errors)
	return asWrite(file, func(ctx context.Context) tea.Msg {
		importSvc, err := newImportService(database, svc)
		if err != nil {
			return errMsg{err: err}
		}
		// A row that fails does not stop the next rows, so failed rows still
		// report the rows that went in, and the views reload to show them.
		err = importSvc.Execute(ctx, &preview, accountID)
		if _, rowsFailed := errors.AsType[*imexport.RowsFailedError](err); err != nil && !rowsFailed {
			return errMsg{err: fmt.Errorf("import execution failed: %w", err)}
		}
		completed := importCompletedMsg{
			created:      preview.Created,
			updated:      preview.Updated,
			unchanged:    preview.Unchanged,
			skipped:      preview.Skipped,
			failed:       preview.Failed,
			noCategory:   preview.UnknownCategories(),
			notTransfers: preview.UnknownTransferAccounts(),
			fileOf:       file,
		}
		rowErrs := preview.Errors
		if len(rowErrs) == 0 {
			return completed
		}
		failed := errMsg{err: fmt.Errorf("import completed with %d errors:\n%s",
			len(rowErrs), strings.Join(rowErrs, "\n"))}
		if completed.failed > 0 && completed.created+completed.updated == 0 {
			return failed
		}
		return tea.BatchMsg{
			func() tea.Msg { return completed },
			func() tea.Msg { return failed },
		}
	})
}

// applyImportResult reports what the import did and reloads the sidebar,
// dashboard and open register, so the new transactions appear without the user
// having to navigate away and back. The rows that failed come in an errMsg of
// their own (runImportExecute); the rows that did import still count.
func (a *App) applyImportResult(msg importCompletedMsg) tea.Cmd {
	summary := fmt.Sprintf("Imported: %d created, %d updated, %d unchanged, %d skipped",
		msg.created, msg.updated, msg.unchanged, msg.skipped)
	level := widget.NotificationInfo
	if msg.failed > 0 {
		summary += fmt.Sprintf(", %d failed", msg.failed)
		level = widget.NotificationAlert
	}
	if len(msg.noCategory) > 0 {
		summary += "; no category (not on file): " + imexport.UnknownCategoriesText(msg.noCategory)
		level = widget.NotificationAlert
	}
	if len(msg.notTransfers) > 0 {
		summary += "; not a transfer (account not on file): " + imexport.UnknownCategoriesText(msg.notTransfers)
		level = widget.NotificationAlert
	}
	a.statusbar.AddNotification(summary, level)
	return a.reloadAfterAccountWrite()
}

// newImportService assembles the import pipeline over the database and the
// services App holds, and reports an error rather than building a registry
// when they are absent. The database is for Execute: it creates a new payee in
// one transaction with its row.
func newImportService(database *db.DB, svc app.Services) (*imexport.ImportService, error) {
	if database == nil || svc.Account == nil || svc.Category == nil || svc.Payee == nil ||
		svc.Transaction == nil || svc.Transfer == nil {
		return nil, fmt.Errorf("services not available")
	}
	return imexport.NewImportService(
		imexport.NewServiceAccountResolver(svc.Account),
		imexport.NewServiceCategoryResolver(svc.Category),
		imexport.NewServicePayeeFinder(svc.Payee),
		imexport.NewServiceTransactionStore(svc.Transaction, svc.Payee),
		imexport.NewServiceTransactionCreator(database, svc.Transaction, svc.Payee, svc.Transfer),
	), nil
}
