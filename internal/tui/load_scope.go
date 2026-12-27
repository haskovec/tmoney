package tui

import (
	"context"
	"sync"

	tea "charm.land/bubbletea/v2"
)

// A command of the TUI gets its context from the func that makes it:
//   - A load (asLoad) stops when the user leaves the view, or the file. A load
//     that is not of one view (asFileLoad) stops when the user leaves the file.
//   - A write (asWrite), and what Update does itself (uncancelled), runs to its
//     end. The user asked for the change, so it must not end halfway.
//
// The quit stops the loads as well (App.shutdown).

// uncancelled is the root of every context of the TUI, and the context of the
// work that a cancel must not stop.
func uncancelled() context.Context { return context.Background() }

// newLoadContext makes the context of a load. A test replaces it to put a
// cancel at a known place in the load.
var newLoadContext = context.WithCancel

// loadScope holds the cancel of each load of an App that runs now. Its zero
// value has no load.
type loadScope struct {
	mu      sync.Mutex
	last    int // the number of the newest load
	running map[int]runningLoad
}

type runningLoad struct {
	cancel context.CancelFunc
	ofView bool // the load stops when the user leaves the view
}

// start returns the context of a new load, and the func to call when the load
// ends. A nil scope gives a context that nothing cancels.
func (s *loadScope) start(ofView bool) (context.Context, func()) {
	if s == nil {
		return uncancelled(), func() {}
	}
	ctx, cancel := newLoadContext(uncancelled())
	s.mu.Lock()
	defer s.mu.Unlock()
	s.last++
	n := s.last
	if s.running == nil {
		s.running = map[int]runningLoad{}
	}
	s.running[n] = runningLoad{cancel: cancel, ofView: ofView}
	return ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		delete(s.running, n)
		cancel()
	}
}

// newest returns the number of the newest load, for leaveView.
func (s *loadScope) newest() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.last
}

// leaveView cancels the loads of the view that the user left: those up to
// number upTo. A later load is of the new view.
func (s *loadScope) leaveView(upTo int) {
	s.cancel(func(n int, l runningLoad) bool { return l.ofView && n <= upTo })
}

// leaveFile cancels every load.
func (s *loadScope) leaveFile() {
	s.cancel(func(int, runningLoad) bool { return true })
}

func (s *loadScope) cancel(match func(n int, l runningLoad) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for n, l := range s.running {
		if match(n, l) {
			l.cancel()
			delete(s.running, n)
		}
	}
}

// asLoad marks cmd as a load of file for the view on display. When the user
// leaves the view or the file, ctx is cancelled and the load gives no message:
// the view that asked for it is gone, and the next visit loads again. Make the
// call in Update, when the command is made, as for asWrite.
func asLoad(file fileOf, cmd func(ctx context.Context) tea.Msg) func() tea.Msg {
	return cancelableLoad(file, true, cmd)
}

// asFileLoad is asLoad for a load that also counts after a view switch: one
// for the sidebar or the status bar, or one that an open dialog waits for.
func asFileLoad(file fileOf, cmd func(ctx context.Context) tea.Msg) func() tea.Msg {
	return cancelableLoad(file, false, cmd)
}

func cancelableLoad(file fileOf, ofView bool, cmd func(ctx context.Context) tea.Msg) func() tea.Msg {
	ctx, end := file.loads.start(ofView)
	return func() tea.Msg {
		defer end()
		msg := cmd(ctx)
		// The failure of a write that the load made always shows (see errMsg).
		if e, ok := msg.(errMsg); ok && e.wrote.loadedFrom() != nil {
			return msg
		}
		if ctx.Err() != nil {
			return nil
		}
		return msg
	}
}
