package tui

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/dbtest"
	"github.com/haskovec/tmoney/internal/tui/dialog"
	"github.com/haskovec/tmoney/internal/tui/sidebar"
	"github.com/haskovec/tmoney/internal/tui/widget"
)

// =============================================================================
// Pure Function Tests - buildNewFileDialog
// =============================================================================

func TestBuildNewFileDialog(t *testing.T) {
	t.Run("creates dialog with correct title", func(t *testing.T) {
		d := buildNewFileDialog()
		if d.Title() != "New File" {
			t.Errorf("title = %q, want 'New File'", d.Title())
		}
	})

	t.Run("is visible after creation", func(t *testing.T) {
		d := buildNewFileDialog()
		if !d.IsVisible() {
			t.Error("dialog should be visible")
		}
	})

	t.Run("has one field", func(t *testing.T) {
		d := buildNewFileDialog()
		fields := d.Fields()
		if len(fields) != 1 {
			t.Fatalf("expected 1 field, got %d", len(fields))
		}
	})

	t.Run("path field has correct label", func(t *testing.T) {
		d := buildNewFileDialog()
		fields := d.Fields()
		if fields[fileFieldPath].Label != "Path" {
			t.Errorf("label = %q, want 'Path'", fields[fileFieldPath].Label)
		}
	})

	t.Run("path field is required", func(t *testing.T) {
		d := buildNewFileDialog()
		fields := d.Fields()
		if !fields[fileFieldPath].Required {
			t.Error("Path field should be required")
		}
	})

	t.Run("path field defaults to default directory with new.tdb", func(t *testing.T) {
		d := buildNewFileDialog()
		fields := d.Fields()

		expected := filepath.Join(db.DefaultDirectory(), "new.tdb")
		if fields[fileFieldPath].Value != expected {
			t.Errorf("path default = %q, want %q", fields[fileFieldPath].Value, expected)
		}
	})

	t.Run("path field is text type", func(t *testing.T) {
		d := buildNewFileDialog()
		fields := d.Fields()
		if fields[fileFieldPath].Type != dialog.FieldText {
			t.Errorf("field type = %v, want dialog.FieldText", fields[fileFieldPath].Type)
		}
	})
}

// =============================================================================
// Pure Function Tests - buildOpenRecentDialog
// =============================================================================

func TestBuildOpenRecentDialog(t *testing.T) {
	t.Run("creates dialog with correct title", func(t *testing.T) {
		d := buildOpenRecentDialog(nil)
		if d.Title() != "Open Recent" {
			t.Errorf("title = %q, want 'Open Recent'", d.Title())
		}
	})

	t.Run("is visible after creation", func(t *testing.T) {
		d := buildOpenRecentDialog(nil)
		if !d.IsVisible() {
			t.Error("dialog should be visible")
		}
	})

	t.Run("shows no recent files message when nil", func(t *testing.T) {
		d := buildOpenRecentDialog(nil)
		fields := d.Fields()
		if len(fields) != 1 {
			t.Fatalf("expected 1 field, got %d", len(fields))
		}
		if fields[0].Type != dialog.FieldSelect {
			t.Errorf("field type = %v, want dialog.FieldSelect", fields[0].Type)
		}
		if len(fields[0].Options) != 1 {
			t.Fatalf("expected 1 option, got %d", len(fields[0].Options))
		}
		if fields[0].Options[0] != "(no recent files)" {
			t.Errorf("option = %q, want '(no recent files)'", fields[0].Options[0])
		}
	})

	t.Run("shows no recent files for empty slice", func(t *testing.T) {
		d := buildOpenRecentDialog([]string{})
		fields := d.Fields()
		if len(fields[0].Options) != 1 || fields[0].Options[0] != "(no recent files)" {
			t.Errorf("expected '(no recent files)', got %v", fields[0].Options)
		}
	})

	t.Run("populates recent files", func(t *testing.T) {
		files := []string{"/path/to/file1.tdb", "/path/to/file2.tdb", "/path/to/file3.tdb"}
		d := buildOpenRecentDialog(files)
		fields := d.Fields()

		if len(fields[0].Options) != 3 {
			t.Fatalf("expected 3 options, got %d", len(fields[0].Options))
		}
		for i, file := range files {
			if fields[0].Options[i] != file {
				t.Errorf("option[%d] = %q, want %q", i, fields[0].Options[i], file)
			}
		}
	})

	t.Run("defaults to first file selected", func(t *testing.T) {
		files := []string{"/path/to/file1.tdb", "/path/to/file2.tdb"}
		d := buildOpenRecentDialog(files)
		fields := d.Fields()

		if fields[0].SelectedIndex != 0 {
			t.Errorf("selectedIndex = %d, want 0", fields[0].SelectedIndex)
		}
	})
}

// =============================================================================
// App Integration Tests - File dialog.Dialog
// =============================================================================

func TestApp_CloseFileDialog(t *testing.T) {
	app := &App{
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := dialog.NewDialog("New File")
			d.SetVisible(true)
			return d
		}()},

			mode: fileDialogModeNew},
	}

	app.closeFileDialog()

	if app.file.dlg != nil {
		t.Error("dialog should be nil after close")
	}
}

func TestApp_HandleFileDialogKey_Cancel(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := buildNewFileDialog()
			return d
		}()},

			mode: fileDialogModeNew},
	}

	escKey := tea.KeyPressMsg{Code: tea.KeyEsc}
	model, _ := app.Update(escKey)
	updatedApp := model.(*App)

	if updatedApp.file.dlg != nil {
		t.Error("file dialog should be nil after cancel")
	}
}

func TestApp_HandleFileDialogKey_NilDialog(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	model, cmd := app.handleFileDialogKey(tea.KeyPressMsg{Code: tea.KeyEnter})
	if model != app {
		t.Error("should return same app")
	}
	if cmd != nil {
		t.Error("should return nil cmd")
	}
}

func TestApp_SubmitFileDialog_NilDialog(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	model, cmd := app.submitFileDialog()
	if model != app {
		t.Error("should return same app")
	}
	if cmd != nil {
		t.Error("should return nil cmd")
	}
}

func TestApp_SubmitFileDialog_NewFile_EmptyPath(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := buildNewFileDialog()
			d.Fields()[fileFieldPath].Value = ""
			return d
		}()},

			mode: fileDialogModeNew},
	}

	_, cmd := app.submitFileDialog()
	if cmd != nil {
		t.Error("empty path should not return a cmd")
	}
	if app.file.dlg == nil {
		t.Fatal("dialog should remain open after validation failure")
	}
	if app.file.dlg.Fields()[fileFieldPath].Error == "" {
		t.Error("path field should have error")
	}
}

func TestApp_SubmitFileDialog_NewFile_WhitespacePath(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := buildNewFileDialog()
			d.Fields()[fileFieldPath].Value = "   "
			return d
		}()},

			mode: fileDialogModeNew},
	}

	_, cmd := app.submitFileDialog()
	if cmd != nil {
		t.Error("whitespace path should not return a cmd")
	}
	if app.file.dlg == nil {
		t.Fatal("dialog should remain open")
	}
	if app.file.dlg.Fields()[fileFieldPath].Error == "" {
		t.Error("path field should have error for whitespace-only path")
	}
}

func TestApp_SubmitFileDialog_NewFile_ValidPath(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := buildNewFileDialog()
			d.Fields()[fileFieldPath].Value = "/tmp/test-tmoney.tdb"
			return d
		}()},

			mode: fileDialogModeNew},
	}

	_, cmd := app.submitFileDialog()
	if cmd == nil {
		t.Error("valid new file path should return a non-nil cmd")
	}
	if app.saving.dialog != "file" {
		t.Error("the dialog does not wait for its save")
	}
}

func TestApp_SubmitFileDialog_OpenRecent_NoRecentFiles(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := buildOpenRecentDialog(nil)
			return d
		}()},

			mode: fileDialogModeOpenRecent},
	}

	_, cmd := app.submitFileDialog()
	if cmd != nil {
		t.Error("selecting '(no recent files)' should not return a cmd")
	}
}

func TestApp_SubmitFileDialog_OpenRecent_ValidSelection(t *testing.T) {
	files := []string{"/path/to/file1.tdb", "/path/to/file2.tdb"}
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		file: fileSurface{modalSurface: modalSurface{dlg: func() *dialog.Dialog {
			d := buildOpenRecentDialog(files)
			return d
		}()},

			mode: fileDialogModeOpenRecent},
	}

	_, cmd := app.submitFileDialog()
	if cmd == nil {
		t.Error("valid recent file selection should return a non-nil cmd")
	}
	if app.saving.dialog != "file" {
		t.Error("the dialog does not wait for its save")
	}
}

func TestApp_RenderLayout_WithFileDialog(t *testing.T) {
	styles := widget.NewStyles()
	styles.Resize(100, 30)
	app := &App{
		currentView: ViewDashboard,
		width:       100,
		height:      30,
		ready:       true,
		styles:      styles,
		sidebar:     sidebar.New(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		keys:        defaultKeyMap(),
		file:        fileSurface{modalSurface: modalSurface{dlg: buildNewFileDialog()}},
	}

	output := app.renderLayout()
	if !strings.Contains(output, "New File") {
		t.Error("renderLayout() should contain 'New File' when file dialog is visible")
	}
}

func TestApp_HandleMenuAction_NewFile(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	app.handleMenuAction(widget.MenuActionNewFile, "")

	if app.file.dlg == nil {
		t.Error("widget.MenuActionNewFile should open the file dialog")
	}
	if app.file.mode != fileDialogModeNew {
		t.Errorf("fileDialogMode = %d, want fileDialogModeNew", app.file.mode)
	}
}

func TestApp_HandleMenuAction_OpenFile(t *testing.T) {
	home := t.TempDir() // never the real home: its folders differ by machine
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	app.handleMenuAction(widget.MenuActionOpenFile, "")

	if app.file.dlg == nil {
		t.Error("widget.MenuActionOpenFile should open the file dialog")
	}
	if app.file.mode != fileDialogModeBrowse {
		t.Errorf("fileDialogMode = %d, want fileDialogModeBrowse", app.file.mode)
	}
}

func TestApp_HandleMenuAction_OpenRecent(t *testing.T) {
	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	app.handleMenuAction(widget.MenuActionOpenRecent, "")

	if app.file.dlg == nil {
		t.Error("widget.MenuActionOpenRecent should open the file dialog")
	}
	if app.file.mode != fileDialogModeOpenRecent {
		t.Errorf("fileDialogMode = %d, want fileDialogModeOpenRecent", app.file.mode)
	}
}

// =============================================================================
// Button Label Tests
// =============================================================================

func TestBuildNewFileDialog_ButtonLabel(t *testing.T) {
	d := buildNewFileDialog()
	buttons := d.Buttons()
	if len(buttons) < 2 {
		t.Fatalf("expected at least 2 buttons, got %d", len(buttons))
	}
	if buttons[0].Label != "Create" {
		t.Errorf("primary button label = %q, want 'Create'", buttons[0].Label)
	}
}

func TestBuildOpenRecentDialog_ButtonLabel(t *testing.T) {
	d := buildOpenRecentDialog([]string{"/a.tdb"})
	buttons := d.Buttons()
	if len(buttons) < 2 {
		t.Fatalf("expected at least 2 buttons, got %d", len(buttons))
	}
	if buttons[0].Label != "Open" {
		t.Errorf("primary button label = %q, want 'Open'", buttons[0].Label)
	}
}

// =============================================================================
// listDirectoryEntries Tests
// =============================================================================

func TestListDirectoryEntries(t *testing.T) {
	dir := t.TempDir()

	// Create .tdb files
	os.WriteFile(filepath.Join(dir, "finances.tdb"), []byte{}, 0644)
	os.WriteFile(filepath.Join(dir, "personal.tdb"), []byte{}, 0644)

	// Create non-.tdb files (should be excluded)
	os.WriteFile(filepath.Join(dir, "notes.txt"), []byte{}, 0644)
	os.WriteFile(filepath.Join(dir, "data.csv"), []byte{}, 0644)

	// Create subdirectory
	os.Mkdir(filepath.Join(dir, "backups"), 0755)

	entries, err := listDirectoryEntries(dir)
	if err != nil {
		t.Fatalf("listDirectoryEntries() error: %v", err)
	}

	// Expected: ../, backups/, finances.tdb, personal.tdb
	if len(entries) != 4 {
		t.Fatalf("expected 4 entries, got %d: %v", len(entries), entries)
	}
	if entries[0] != "../" {
		t.Errorf("entries[0] = %q, want '../'", entries[0])
	}
	if entries[1] != "backups/" {
		t.Errorf("entries[1] = %q, want 'backups/'", entries[1])
	}
	if entries[2] != "finances.tdb" {
		t.Errorf("entries[2] = %q, want 'finances.tdb'", entries[2])
	}
	if entries[3] != "personal.tdb" {
		t.Errorf("entries[3] = %q, want 'personal.tdb'", entries[3])
	}
}

func TestListDirectoryEntries_Empty(t *testing.T) {
	dir := t.TempDir()

	entries, err := listDirectoryEntries(dir)
	if err != nil {
		t.Fatalf("listDirectoryEntries() error: %v", err)
	}
	if want := []string{"../", browseEmpty}; !slices.Equal(entries, want) {
		t.Errorf("listDirectoryEntries() = %v, want %v: \"../\" is the way out", entries, want)
	}
}

func TestListDirectoryEntries_HiddenFiles(t *testing.T) {
	dir := t.TempDir()

	os.WriteFile(filepath.Join(dir, ".hidden.tdb"), []byte{}, 0644)
	os.Mkdir(filepath.Join(dir, ".hidden_dir"), 0755)
	os.WriteFile(filepath.Join(dir, "visible.tdb"), []byte{}, 0644)

	entries, err := listDirectoryEntries(dir)
	if err != nil {
		t.Fatalf("listDirectoryEntries() error: %v", err)
	}

	// Should have: ../, visible.tdb (hidden entries excluded)
	if len(entries) != 2 {
		t.Fatalf("expected 2 entries, got %d: %v", len(entries), entries)
	}
	if entries[0] != "../" {
		t.Errorf("entries[0] = %q, want '../'", entries[0])
	}
	if entries[1] != "visible.tdb" {
		t.Errorf("entries[1] = %q, want 'visible.tdb'", entries[1])
	}
}

// =============================================================================
// Browse dialog.Dialog Tests
// =============================================================================

func TestBuildBrowseDialog(t *testing.T) {
	entries := []string{"../", "backups/", "default.tdb", "personal.tdb"}
	d := buildBrowseDialog("/tmp/test", entries)

	if !strings.Contains(d.Title(), "Open File") {
		t.Errorf("title = %q, should contain 'Open File'", d.Title())
	}

	fields := d.Fields()
	if len(fields) != 1 {
		t.Fatalf("expected 1 field, got %d", len(fields))
	}
	if fields[0].Type != dialog.FieldList {
		t.Errorf("field type = %v, want dialog.FieldList", fields[0].Type)
	}
	if len(fields[0].Options) != 4 {
		t.Errorf("expected 4 options, got %d", len(fields[0].Options))
	}

	buttons := d.Buttons()
	if buttons[0].Label != "Open" {
		t.Errorf("primary button = %q, want 'Open'", buttons[0].Label)
	}
}

// TestApp_HandleMenuAction_OpenFile_AlwaysStartsInDefaultDir asserts that File>Open
// starts in db.DefaultDirectory() regardless of which file is currently open. The
// previous behavior used filepath.Dir(a.db.Path()), which left users stranded in
// temp directories when tests had run earlier.
func TestApp_HandleMenuAction_OpenFile_AlwaysStartsInDefaultDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	defaultDir := db.DefaultDirectory()
	if err := os.MkdirAll(defaultDir, 0o755); err != nil {
		t.Fatalf("setup: mkdir default dir: %v", err)
	}

	// Open a real DB in some other location so a.db is non-nil and points elsewhere.
	database := dbtest.New(t)

	app := &App{
		db:          database,
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}

	app.handleMenuAction(widget.MenuActionOpenFile, "")

	if app.file.browseDir != defaultDir {
		t.Errorf("browseDir = %q, want %q (Open File should start in DefaultDirectory, not the current file's directory)",
			app.file.browseDir, defaultDir)
	}
}

// TestApp_BrowseDialog_DoubleClickOnDotDot_NavigatesUp asserts that a double-click
// on the "../" list entry in the Open File browse dialog navigates to the parent
// directory without requiring a separate Open button press.
func TestApp_BrowseDialog_DoubleClickOnDotDot_NavigatesUp(t *testing.T) {
	parent := t.TempDir()
	child := filepath.Join(parent, "child")
	if err := os.Mkdir(child, 0o755); err != nil {
		t.Fatalf("setup: mkdir child: %v", err)
	}
	if err := os.WriteFile(filepath.Join(child, "stub.tdb"), []byte{}, 0o644); err != nil {
		t.Fatalf("setup: write stub: %v", err)
	}

	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		width:       100,
		height:      40,
	}
	app.styles.Resize(100, 40)

	app.openBrowseDialog(child)
	if app.file.dlg == nil {
		t.Fatal("setup: openBrowseDialog did not set fileDialog")
	}
	if app.file.browseDir != child {
		t.Fatalf("setup: browseDir = %q, want %q", app.file.browseDir, child)
	}

	now := time.Unix(0, 0)
	app.file.clicks = widget.NewClickTracker(400 * time.Millisecond)
	app.file.clicks.SetNowFn(func() time.Time { return now })

	d := app.file.dlg
	startCol, startRow, _, _ := d.DialogBounds(app.width, app.height)
	contentWidth := d.Width() - dialog.DialogHorizontalOverhead

	// Locate the screen row of the first list item ("../").
	dotDotY := -1
	for y := 0; y < d.ContentHeight(); y++ {
		hit := d.HitTestContent(5, y, contentWidth)
		if hit.Zone == dialog.DialogHitField && hit.ListItemIndex == 0 {
			dotDotY = y
			break
		}
	}
	if dotDotY < 0 {
		t.Fatal("setup: could not locate ../ list row in browse dialog")
	}
	clickMsg := tea.MouseClickMsg{
		X:      startCol + 3 + 5,
		Y:      startRow + 2 + dotDotY,
		Button: tea.MouseLeft,
	}

	// First click: selects only, does not navigate.
	if _, cmd := app.Update(clickMsg); cmd != nil {
		t.Fatal("first click should not return a navigation command")
	}
	if app.file.browseDir != child {
		t.Fatalf("after first click, browseDir = %q, want %q (no navigation yet)", app.file.browseDir, child)
	}

	// Second click within threshold: triggers navigation up.
	now = now.Add(100 * time.Millisecond)
	app.Update(clickMsg)

	if app.file.browseDir != parent {
		t.Errorf("after double-click on ../, browseDir = %q, want %q", app.file.browseDir, parent)
	}
}

// TestApp_BrowseDialog_DoubleClickOnSubdir_NavigatesIn asserts double-clicking
// a subdirectory list row drills into it without a separate Open press.
func TestApp_BrowseDialog_DoubleClickOnSubdir_NavigatesIn(t *testing.T) {
	parent := t.TempDir()
	subdir := filepath.Join(parent, "sub")
	if err := os.Mkdir(subdir, 0o755); err != nil {
		t.Fatalf("setup: mkdir sub: %v", err)
	}

	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		width:       100,
		height:      40,
	}
	app.styles.Resize(100, 40)

	app.openBrowseDialog(parent)

	// Entries: ["../", "sub/"] — sub/ is index 1.
	now := time.Unix(0, 0)
	app.file.clicks = widget.NewClickTracker(400 * time.Millisecond)
	app.file.clicks.SetNowFn(func() time.Time { return now })

	d := app.file.dlg
	startCol, startRow, _, _ := d.DialogBounds(app.width, app.height)
	contentWidth := d.Width() - dialog.DialogHorizontalOverhead

	subY := -1
	for y := 0; y < d.ContentHeight(); y++ {
		hit := d.HitTestContent(5, y, contentWidth)
		if hit.Zone == dialog.DialogHitField && hit.ListItemIndex == 1 {
			subY = y
			break
		}
	}
	if subY < 0 {
		t.Fatal("setup: could not locate sub/ list row")
	}
	clickMsg := tea.MouseClickMsg{
		X:      startCol + 3 + 5,
		Y:      startRow + 2 + subY,
		Button: tea.MouseLeft,
	}

	app.Update(clickMsg)
	now = now.Add(100 * time.Millisecond)
	app.Update(clickMsg)

	if app.file.browseDir != subdir {
		t.Errorf("after double-click on sub/, browseDir = %q, want %q", app.file.browseDir, subdir)
	}
}

// The browse title counts cells, not bytes: a non-ASCII path must not be cut
// inside a character, a path that fits must not be cut, and a long path keeps
// its end in view.
func TestBuildBrowseDialog_TitleFitsInCells(t *testing.T) {
	const maxTitle = 60 - dialog.DialogHorizontalOverhead - 4 // gap + [x]
	tests := []struct {
		dir     string
		wantCut bool
	}{
		{"/Users/demo/Bücher/Finanzen/Haushalt/2026/Steuern1", true},
		{"/Users/demo/Documents/TMoney/Archive/2026", true},
		{"/Users/demo/Documents/TMoney/Archiv", false}, // 35 cells: the title is 47
		{"/Users/démo/Bücher/Café/Ünïcödé", false},     // short in cells, long in bytes
		{"/Users/demo/" + strings.Repeat("東京", 12), true},
	}
	for _, tt := range tests {
		title := buildBrowseDialog(tt.dir, []string{"a.tdb"}).Title()
		if !utf8.ValidString(title) {
			t.Errorf("dir %q: title %q is not valid UTF-8", tt.dir, title)
		}
		if w := lipgloss.Width(title); w > maxTitle {
			t.Errorf("dir %q: title is %d cells, want at most %d", tt.dir, w, maxTitle)
		}
		if cut := strings.Contains(title, "…"); cut != tt.wantCut {
			t.Errorf("dir %q: title %q cut = %v, want %v", tt.dir, title, cut, tt.wantCut)
		}
		if r := []rune(tt.dir); !strings.HasSuffix(title, string(r[len(r)-6:])) {
			t.Errorf("dir %q: title %q lost the end of the path", tt.dir, title)
		}
	}
}

// A tab or a line break in a folder name is drawn as a space, so the title is
// measured as drawn and stays one row.
func TestBuildBrowseDialog_ControlCharsInPath(t *testing.T) {
	const maxTitle = 60 - dialog.DialogHorizontalOverhead - 4
	title := buildBrowseDialog("/Users/demo/Tax\tReturns/2026\nDrafts/Final\tCopies/Q4", []string{"a.tdb"}).Title()
	if strings.ContainsAny(title, "\t\n\r") {
		t.Errorf("title %q holds a control character", title)
	}
	if w := lipgloss.Width(title); w > maxTitle {
		t.Errorf("title is %d cells, want at most %d", w, maxTitle)
	}
}

// A new install has no ~/Documents/TMoney yet: Open File opens the browser at
// the nearest folder that exists, not the error page. The default folder
// stays the start when it exists (see ..._AlwaysStartsInDefaultDir).
func TestApp_HandleMenuAction_OpenFile_MissingDefaultDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	if err := os.Mkdir(filepath.Join(home, "Documents"), 0o755); err != nil {
		t.Fatalf("setup: %v", err)
	}

	app := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
	}
	app.handleMenuAction(widget.MenuActionOpenFile, "")

	if app.err != nil {
		t.Fatalf("Open File showed an error: %v", app.err)
	}
	if app.file.dlg == nil || app.file.mode != fileDialogModeBrowse {
		t.Fatal("Open File should open the browse dialog")
	}
	if want := filepath.Join(home, "Documents"); app.file.browseDir != want {
		t.Errorf("browseDir = %q, want the nearest folder that exists, %q", app.file.browseDir, want)
	}
}

// browseApp returns an App with only what the file browser needs.
func browseApp() *App {
	a := &App{
		currentView: ViewDashboard,
		keys:        defaultKeyMap(),
		menubar:     widget.NewMenuBar(),
		statusbar:   widget.NewStatusBar(),
		sidebar:     sidebar.New(),
		width:       100,
		height:      40,
	}
	a.styles.Resize(100, 40)
	return a
}

// openSelected presses Enter twice, as a user does: the first moves from the
// list to the Open button, and the second presses it.
func openSelected(a *App) {
	a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
	a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
}

// An empty directory showed only "(empty directory)", which names nothing:
// the user could not go back, only close the browser. Now the first row goes to
// the parent.
func TestBrowse_AnEmptyDirectoryHasAWayOut(t *testing.T) {
	dir := t.TempDir()
	a := browseApp()
	a.openBrowseDialog(dir)
	openSelected(a)
	if want := filepath.Dir(dir); a.file.browseDir != want {
		t.Errorf("after Open in an empty directory, browseDir = %q, want the parent %q", a.file.browseDir, want)
	}
}

// Open on the placeholder row does nothing: it opened a file of that name.
func TestBrowse_ThePlaceholderRowsOpenNothing(t *testing.T) {
	for _, row := range []string{browseEmpty, browseUnreadable} {
		a := browseApp()
		a.file.mode, a.file.browseDir = fileDialogModeBrowse, t.TempDir()
		a.file.dlg = buildBrowseDialog(a.file.browseDir, []string{row})
		a.file.dlg.SetErrorMsg("fictional reason")
		if _, cmd := a.submitFileDialog(); cmd != nil || len(a.filesInFlight) != 0 || !a.file.IsVisible() {
			t.Errorf("Open on %q started a file operation or closed the browser", row)
		} else if a.file.dlg.ErrorMsg() == "" {
			t.Errorf("Open on %q removed the reason from the browser", row)
		}
	}
}

// A directory that cannot be read showed the error page. When it was the
// default directory, the browser never opened, so Open File was no use at all.
// Now the browser opens there, says why, and "../" leads out.
func TestBrowse_AnUnreadableDirectoryHasAWayOut(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs a directory that this user cannot read")
	}
	parent := t.TempDir()
	for name, mode := range map[string]os.FileMode{"no read": 0o300, "no access": 0} {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(parent, name)
			sub := filepath.Join(dir, "sub")
			if err := os.MkdirAll(sub, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(dir, mode); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })

			a := browseApp()
			a.openBrowseDialog(dir)
			if a.err != nil || !a.file.IsVisible() || a.file.browseDir != dir {
				t.Fatalf("err = %v, browser open = %v in %q; want the browser in %q", a.err, a.file.IsVisible(), a.file.browseDir, dir)
			}
			if got := a.file.dlg.ErrorMsg(); !strings.Contains(got, "permission denied") {
				t.Errorf("the browser says %q, want the reason", got)
			}
			openSelected(a)
			if a.file.browseDir != parent || a.file.dlg.ErrorMsg() != "" {
				t.Errorf("after Open, browseDir = %q with error %q, want the parent %q and none", a.file.browseDir, a.file.dlg.ErrorMsg(), parent)
			}
			if mode == 0 {
				// Its content cannot be looked at either. It must not show
				// the parent in its place, as if Open did nothing.
				a.openBrowseDialog(sub)
				if a.file.browseDir != sub || a.file.dlg.ErrorMsg() == "" {
					t.Errorf("below a closed directory, browseDir = %q with error %q", a.file.browseDir, a.file.dlg.ErrorMsg())
				}
			}
		})
	}
}

// The default directory is relative without a HOME. Its last parent is ".",
// which must lead out as each other directory does.
func TestBrowse_ARelativeDirectoryHasAWayOut(t *testing.T) {
	cwd := t.TempDir()
	t.Chdir(cwd)
	a := browseApp()
	a.openBrowseDialog(filepath.Join("fictional", "folder"))
	openSelected(a)
	if want := filepath.Dir(cwd); !sameFile(a.file.browseDir, want) {
		t.Errorf("after Open, browseDir = %q, want the parent %q", a.file.browseDir, want)
	}
}

// The filesystem root has no parent: a "../" there leads nowhere.
func TestBrowse_TheRootHasNoParentRow(t *testing.T) {
	root := filepath.VolumeName(t.TempDir()) + string(filepath.Separator)
	entries, err := listDirectoryEntries(root)
	if err != nil {
		t.Skipf("cannot read %s: %v", root, err)
	}
	if slices.Contains(entries, "../") {
		t.Errorf("the browser shows ../ in %s", root)
	}
}
