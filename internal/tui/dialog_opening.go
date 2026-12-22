package tui

import "github.com/haskovec/tmoney/internal/types"

// Most dialogs open in two steps: a key or a click starts a load of the lists
// that the form needs, and the dialog opens when the load lands. Until then the
// view still takes input, so the user can press the key again, open another
// dialog, or go to another screen or account. A load that landed after that
// replaced an open dialog and the values typed in it, opened under or over
// another dialog, or opened for an account that is no longer on screen.
//
// So the loads of all these dialogs take their tags from one loadSeq,
// App.opening. A later load of any of them supersedes the one before, and
// cancelStaleOpening cancels a load that waits when what the user asked for it
// from is gone. A new dialog that opens from a load must tag it too.

// openingPlace is where the user is: the view, and the account selected in the
// sidebar. waits is the load of a dialog that waits there, 0 for none.
type openingPlace struct {
	view    View
	account types.ID
	waits   loadSeq
}

func (a *App) place() openingPlace {
	p := openingPlace{view: a.currentView, waits: a.opening}
	if a.sidebar != nil {
		p.account = a.sidebar.SelectedAccountID()
	}
	return p
}

// cancelStaleOpening cancels the load of a dialog that waited at the place at,
// where the last message found the App, when a dialog or an overlay is now
// open, or when the user left that place. Update calls it after each message.
//
// A load that the message itself started stays. The first selection of an
// account, when the sidebar gets its accounts, is not a move.
func (a *App) cancelStaleOpening(at openingPlace) {
	if at.waits == 0 || a.opening != at.waits {
		return
	}
	now := a.place()
	moved := now.view != at.view || (now.account != at.account && !at.account.IsNil())
	if moved || a.frontmostModal() != nil {
		a.opening = 0
	}
}
