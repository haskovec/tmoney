package tui

import (
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
)

// loadOf tags the message of a load with its place among the loads of its
// view. Each load runs in its own goroutine, so two loads of one view that
// are in flight at once can come back in either order: the register of one
// account and then of another, or a reload after one save and another after
// the next. The view must show the result of the load that was asked for
// last. So Update drops the message of a load when its view has made a later
// load since (see supersededLoad), whatever the order in which they come back.
// A message that is not tagged applies as it is.
//
// A view state holds a loadSeq for each kind of load that it makes. A load
// takes its tag from it when Update makes the command (loadSeq.tag), never
// when the command runs, and embeds the tag in its message. The command only
// copies the tag; only Update reads the loadSeq that the tag points to.
//
// The numbers come from one count for the whole program, so no two loads get
// the same number. A view state that is set to its zero value (an empty view)
// therefore drops every load that it made before, as none of them is numbered
// 0, and no load that it makes after can have the number of one of them. So
// emptying the view states at a restore, which keeps the handle and with it
// the fileOf, also drops the loads of the file's old contents.
//
// A view whose reload loads what is on screen (the account of its data, for
// example) must drop that data when it loads something else, or a reload made
// while the new load is in flight would be the newest and show the old data
// again (see investmentRegisterViewState.load). A view that keeps its data on
// screen until the new load lands reloads what it asked for last instead
// (see reportsViewState.asked and priceViewState.asked).
//
// The failure of a load (errMsg) is not dropped: a failure shows also when a
// later load replaced the load that failed. The loads that open a dialog are
// the exception (see cancelledOpening). But a view with no data shows that
// it loads until its data lands, and a failed load never lands. So a load
// that the view waits for tags its failure with itself (loadOf.failing), and
// Update marks the newest load of the view as failed (loadSeq.fail); the view
// then says that it could not load (loadingText), not that it loads.
type loadOf struct {
	seq *loadSeq
	n   loadSeq
}

// loadSeq is the number of the newest load of one kind that a view has made,
// or 0 when it has made none since it was last emptied. Its top bit is set
// when that load failed (see fail); the next load clears it.
type loadSeq uint64

// loadFailed is the bit of a loadSeq that marks its newest load as failed.
// The count of loads never reaches it.
const loadFailed loadSeq = 1 << 63

// loadCount numbers the loads of all views. A view state belongs to one App,
// and a test can make many Apps, so the count is atomic.
var loadCount atomic.Uint64

// tag numbers a new load and returns the tag for its message. From now on, the
// result of each load made before it is superseded.
func (s *loadSeq) tag() loadOf {
	*s = loadSeq(loadCount.Add(1))
	return loadOf{seq: s, n: *s}
}

// fail marks the load numbered n as failed, when it is the newest load of
// the view. The failure of a load that a later load replaced changes nothing:
// the later load still runs.
func (s *loadSeq) fail(n loadSeq) {
	if *s == n {
		*s |= loadFailed
	}
}

// failed reports whether the newest load of the view failed.
func (s loadSeq) failed() bool { return s&loadFailed != 0 }

// failing returns cmd with its failure tagged with this load: when cmd gives
// an errMsg, Update marks the load as failed (loadSeq.fail), so a view that
// waits for its data stops saying that it loads (loadingText).
func (l loadOf) failing(cmd tea.Cmd) tea.Cmd {
	return func() tea.Msg {
		msg := cmd()
		if e, ok := msg.(errMsg); ok {
			e.load = l
			return e
		}
		return msg
	}
}

// loadingText is the text of a view, or of a part of one, that has no data to
// show yet: that its newest load runs, or that it failed. what names the data.
// The error of a failure shows on its own.
func loadingText(s loadSeq, what string) string {
	if s.failed() {
		return "Could not load " + what + "."
	}
	return "Loading " + what + "..."
}

// superseded reports whether the view made a later load of the same kind
// after the load that sent the message. It is false for a message that is not
// tagged.
func (l loadOf) superseded() bool { return l.seq != nil && *l.seq != l.n }

// ofLoad is a message that can carry the tag of its load.
type ofLoad interface{ superseded() bool }

// supersededLoad reports whether msg is the result of a load that a later
// load of its view replaced.
func supersededLoad(msg tea.Msg) bool {
	m, ok := msg.(ofLoad)
	return ok && m.superseded()
}
