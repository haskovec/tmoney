package tui

import (
	"testing"

	"github.com/haskovec/tmoney/internal/app"
	"github.com/haskovec/tmoney/internal/category"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/security"
	"github.com/haskovec/tmoney/internal/tui/widget"
	"github.com/haskovec/tmoney/internal/undo"
)

// The two panics found while rebasing the surface structs, pinned so they
// cannot come back: a save that reads its surface after it closed, and an
// applier that reaches through a surface the user may already have closed.

// TestSecurityEditSubmit_UsesTheCapturedEditID: submitSecurityDialog must read
// the surface's mode and edit target before its command runs, because Esc can
// close the dialog while the save runs. Driving a real edit through to the
// database is what proves the captured id reached the update.
func TestSecurityEditSubmit_UsesTheCapturedEditID(t *testing.T) {
	database := dbtest.New(t)
	svc := security.NewService(security.NewRepository(database), database)

	sec := security.NewSecurity("AAPL", "Apple Inc.", security.TypeStock)
	if err := svc.Create(t.Context(), sec); err != nil {
		t.Fatalf("create security: %v", err)
	}

	app := &App{statusbar: widget.NewStatusBar(), services: app.Services{Security: svc}, db: database, undoManager: undo.NewManager()}
	d := buildEditSecurityDialog(sec)
	d.SetVisible(true)
	app.security = securitySurface{dlg: d, mode: securityDialogModeEdit, editID: sec.ID}
	d.Fields()[1].Value = "Apple Incorporated"

	_, cmd := app.submitSecurityDialog()
	if cmd == nil {
		t.Fatal("submit must return the update command")
	}
	app.security = securitySurface{}
	msg := savedReply(cmd())
	if _, ok := msg.(securityUpdatedMsg); !ok {
		t.Fatalf("update command returned %T, want securityUpdatedMsg", msg)
	}

	got, err := svc.GetByID(t.Context(), sec.ID)
	if err != nil {
		t.Fatalf("reload security: %v", err)
	}
	if got.Name != "Apple Incorporated" {
		t.Errorf("name after edit = %q, want %q (the update did not reach the captured edit id)", got.Name, "Apple Incorporated")
	}
}

// TestApplyCreatedCategoryToLoan_ToleratesAClosedWizard: the category persist is
// asynchronous, so the wizard can be gone by the time the applier runs. It must
// clear the sub-dialog and return, not dereference the nil surface.
func TestApplyCreatedCategoryToLoan_ToleratesAClosedWizard(t *testing.T) {
	app := &App{
		createCat: createCatSurface{origin: createCatOrigin{surface: createCatSourceLoanWizard,
			loanField: 3},

			modalSurface: modalSurface{dlg: buildCreateCategoryDialog("Escrow", "", nil, category.TypeExpense)}},
	}
	app.loan = loanSurface{}

	newCat := category.NewCategory("Escrow", category.TypeExpense)
	app.applyCreatedCategoryToLoan(newCat, []*category.Category{newCat})

	if app.createCat.dlg != nil {
		t.Error("the applier must clear the create-category sub-dialog when the wizard is gone")
	}
	if app.createCat.origin.loanField != -1 {
		t.Errorf("createCatLoanField = %d, want -1 after the applier gives up", app.createCat.origin.loanField)
	}
}

// The three submit entry points that read the loan surface, and the import and
// link-transfers ones, must be no-ops on a nil surface rather than panics. The
// dispatcher only reaches them while the surface is visible, so this is the
// contract for the next async or test caller, not a production path today.
func TestSubmitPaths_AreNoOpsOnANilSurface(t *testing.T) {
	app := &App{statusbar: widget.NewStatusBar()}
	for name, fn := range map[string]func() (any, any){
		"loan.submit":               func() (any, any) { return app.loan.submit(app.loanDeps()), nil },
		"loan.submitNew":            func() (any, any) { return app.loan.submitNew(app.loanDeps()), nil },
		"loan.submitEdit":           func() (any, any) { return app.loan.submitEdit(app.loanDeps()), nil },
		"submitImportDialog":        func() (any, any) { return app.submitImportDialog() },
		"submitLinkTransfersDialog": func() (any, any) { return app.submitLinkTransfersDialog() },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if r := recover(); r != nil {
					t.Fatalf("%s panicked on a nil surface: %v", name, r)
				}
			}()
			fn()
		})
	}
}
