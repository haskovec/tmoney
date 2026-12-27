package tui

import (
	"context"

	tea "charm.land/bubbletea/v2"
)

// uncancelled is the root of every context of the TUI, and the context of the
// work that a cancel must not stop.
func uncancelled() context.Context { return context.Background() }

// asLoad marks cmd as a load of file for the view on display.
func asLoad(_ fileOf, cmd func(ctx context.Context) tea.Msg) func() tea.Msg {
	return func() tea.Msg { return cmd(uncancelled()) }
}

// asFileLoad is asLoad for a load that also counts after a view switch: one
// for the sidebar or the status bar, or one that an open dialog waits for.
func asFileLoad(file fileOf, cmd func(ctx context.Context) tea.Msg) func() tea.Msg {
	return asLoad(file, cmd)
}
