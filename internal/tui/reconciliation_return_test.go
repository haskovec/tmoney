package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/haskovec/tmoney/internal/tui/widget"
)

// The user starts a reconciliation, goes to another view before its rows are
// there, and comes back with Esc. The switch stopped the load, so the view
// loads the rows of the same session again.
func TestReconciliationLoadsAgainOnEsc(t *testing.T) {
	f := newRaceFixture(t)
	a, acct := f.app, f.checking[0]
	_, first := a.Update(reconciliationStartedMsg{session: f.session, account: acct, fileOf: a.fileOfOpen()})
	pickMenu(t, a, widget.MenuActionNetWorth)
	for _, msg := range runBatch(first) {
		if _, ok := msg.(reconciliationLoadedMsg); ok {
			t.Fatal("the switch to another view did not stop the load")
		}
	}

	_, back := a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
	if a.currentView != ViewReconciliation {
		t.Fatalf("Esc opened %v", a.currentView)
	}
	runCmds(t, a, back, 3, false)
	if d := a.reconciliation.data; d == nil || d.session.ID != f.session.ID {
		t.Error("the view has no session after Esc")
	}
}

// After the end of a session, Esc does not come back to the session.
func TestEscDoesNotOpenAnEndedReconciliation(t *testing.T) {
	for name, end := range map[string]func(a *App) tea.Cmd{
		"finish": func(a *App) tea.Cmd {
			_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEnter})
			_, next := a.Update(cmd())
			return next
		},
		"cancel": func(a *App) tea.Cmd {
			_, cmd := a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			_, next := a.Update(cmd())
			return next
		},
		"not loaded": func(a *App) tea.Cmd {
			a.reconciliation.data, a.reconciliation.table = nil, nil
			_, next := a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			return next
		},
	} {
		t.Run(name, func(t *testing.T) {
			env := newReconReloadEnv(t)
			a := env.a
			a.sidebar.SelectAccount(env.acct.ID)
			a.reconciliation.opening.session, a.reconciliation.opening.account = a.reconciliation.data.session, env.acct
			env.checkBoth()
			a.reconciliation.data.clearedTotal = a.reconciliation.data.session.StatementBalance

			if end(a); a.currentView != ViewRegister {
				t.Fatalf("the end of the session opened %v", a.currentView)
			}
			notes := len(a.statusbar.Notifications())
			_, back := a.Update(tea.KeyPressMsg{Code: tea.KeyEscape})
			runCmds(t, a, back, 3, false)
			if a.currentView != ViewDashboard || a.reconciliation.data != nil {
				t.Errorf("Esc opened %v, session %v; want the Dashboard", a.currentView, a.reconciliation.data)
			}
			if got := a.statusbar.Notifications()[notes:]; len(got) > 0 {
				t.Errorf("Esc after the end gave notes: %v", got)
			}
			if strings.Contains(a.View().Content, "Loading reconciliation") {
				t.Error("the screen waits for a session that is over")
			}
		})
	}
}
