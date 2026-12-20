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
// The failure of a load (errMsg) is not tagged: a failure shows also when a
// later load replaced the load that failed.
type loadOf struct {
	seq *loadSeq
	n   loadSeq
}

// loadSeq is the number of the newest load of one kind that a view has made,
// or 0 when it has made none since it was last emptied.
type loadSeq uint64

// loadCount numbers the loads of all views. A view state belongs to one App,
// and a test can make many Apps, so the count is atomic.
var loadCount atomic.Uint64

// tag numbers a new load and returns the tag for its message. From now on, the
// result of each load made before it is superseded.
func (s *loadSeq) tag() loadOf {
	*s = loadSeq(loadCount.Add(1))
	return loadOf{seq: s, n: *s}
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
