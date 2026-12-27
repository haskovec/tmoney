package transfer

import (
	"cmp"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/dberrors"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// The tests in this file walk every state in a small, finite space (the four
// shapes, each set of closed accounts, each pair of leg statuses, each kind of
// restore snapshot) rather than sampling it, so each property holds for the
// whole space. The cases share one database. A test that closes accounts gives
// each case its own two accounts; the status test, which closes none, gives
// each starting state its own transfer.

// getTransfer reads a transfer, or stops the test.
func getTransfer(t *testing.T, h *harness, transferID types.ID) *Transfer {
	t.Helper()
	got, err := h.svc.Get(t.Context(), transferID)
	if err != nil {
		t.Fatalf("Get(%s): %v", transferID, err)
	}
	return got
}

// render writes out both legs of a transfer, so a test can tell whether a verb
// wrote anything.
func render(tr *Transfer) string {
	var b strings.Builder
	for _, leg := range tr.Legs() {
		fmt.Fprintf(&b, "[%s %s %s %s %q %s %v] ",
			leg.RowID, leg.AccountID, leg.Date, leg.Amount.String(), leg.Memo, leg.Status, leg.CategoryID)
	}
	return b.String()
}

// legStates reads a transfer and renders both its legs.
func legStates(t *testing.T, h *harness, transferID types.ID) string {
	t.Helper()
	return render(getTransfer(t, h, transferID))
}

// freshPair creates two new open accounts of the shape's From and To types, so
// that closing them affects one case only.
func (sc shapeCase) freshPair(h *harness, n int) (from, to *account.Account) {
	h.t.Helper()
	open := types.NewDate(2000, 1, 1)
	from = h.newAccount(fmt.Sprintf("From %d", n), sc.fromOf(h).Type, "1000.00", open)
	to = h.newAccount(fmt.Sprintf("To %d", n), sc.toOf(h).Type, "1000.00", open)
	return from, to
}

func (h *harness) createBetween(from, to *account.Account, amount string) *Result {
	h.t.Helper()
	res, err := h.svc.Create(h.t.Context(), Spec{
		FromAccountID: from.ID,
		ToAccountID:   to.ID,
		Date:          testDate(),
		Amount:        types.MustNewMoney(amount),
		Memo:          "frozen?",
	})
	if err != nil {
		h.t.Fatalf("setup: create transfer: %v", err)
	}
	return res
}

// restoreSnapshots captures a transfer's legs in the form Restore takes, as
// VoidTransferCommand does.
func restoreSnapshots(tr *Transfer) []RestoreLeg {
	snaps := make([]RestoreLeg, 0, 2)
	for _, leg := range tr.Legs() {
		snaps = append(snaps, RestoreLeg{
			RowID:  leg.RowID,
			Amount: leg.Amount,
			Memo:   nullableMemo(leg.Memo),
			Status: leg.Status,
		})
	}
	return snaps
}

// TestVerbs_ClosedAccount_Property checks the closed-account freeze (HIGH-02)
// for every verb that writes an existing transfer, in the four shapes, with
// each set of closed accounts: none, From, To, both.
//
// A verb that writes a row of a closed account is refused with
// *account.AccountClosedError and writes nothing. That is every verb but
// SetLegStatus, which writes one leg only and so is refused only when that
// leg's own account is closed: the open side of a transfer to a closed account
// must still clear, or the open account could not be reconciled. A verb that
// writes no closed account's row runs as it does with both accounts open.
func TestVerbs_ClosedAccount_Property(t *testing.T) {
	t.Parallel()
	type verb struct {
		name string
		// regOnly marks the verbs that need a void, which only a bank↔bank
		// transfer can have.
		regOnly bool
		// voidFirst voids the transfer before the accounts close.
		voidFirst bool
		run       func(h *harness, res *Result, snaps []RestoreLeg) error
		// writes reports which of the two accounts the verb writes rows of.
		writesFrom, writesTo bool
	}
	verbs := []verb{
		{name: "Update", writesFrom: true, writesTo: true, run: func(h *harness, res *Result, _ []RestoreLeg) error {
			return errOf(h.svc.Update(h.t.Context(), res.TransferID, Edit{Date: testDate(), Amount: types.MustNewMoney("26.00"), Memo: "edited"}))
		}},
		{name: "Delete", writesFrom: true, writesTo: true, run: func(h *harness, res *Result, _ []RestoreLeg) error {
			return errOf(h.svc.Delete(h.t.Context(), res.TransferID))
		}},
		{name: "Void", regOnly: true, writesFrom: true, writesTo: true, run: func(h *harness, res *Result, _ []RestoreLeg) error {
			return errOf(h.svc.Void(h.t.Context(), res.TransferID))
		}},
		{name: "Restore", regOnly: true, voidFirst: true, writesFrom: true, writesTo: true, run: func(h *harness, res *Result, snaps []RestoreLeg) error {
			return errOf(h.svc.Restore(h.t.Context(), res.TransferID, snaps))
		}},
		{name: "SetLegStatus(From)", writesFrom: true, run: func(h *harness, res *Result, _ []RestoreLeg) error {
			return errOf(h.svc.SetLegStatus(h.t.Context(), res.From.RowID, transaction.StatusCleared))
		}},
		{name: "SetLegStatus(To)", writesTo: true, run: func(h *harness, res *Result, _ []RestoreLeg) error {
			return errOf(h.svc.SetLegStatus(h.t.Context(), res.To.RowID, transaction.StatusCleared))
		}},
	}
	closedSets := []struct {
		name     string
		from, to bool
	}{
		{"none", false, false},
		{"from", true, false},
		{"to", false, true},
		{"both", true, true},
	}

	h := newHarness(t)
	n := 0
	for _, sc := range allShapes() {
		for _, v := range verbs {
			if v.regOnly && sc.wantKind != KindRegToReg {
				continue
			}
			for _, closed := range closedSets {
				n++
				t.Run(sc.name+"/"+v.name+"/closed="+closed.name, func(t *testing.T) {
					defer h.bind(t)()
					from, to := sc.freshPair(h, n)
					res := h.createBetween(from, to, "25.00")
					live, err := h.svc.Get(t.Context(), res.TransferID)
					if err != nil {
						t.Fatalf("Get: %v", err)
					}
					snaps := restoreSnapshots(live)
					if v.voidFirst {
						if _, err := h.svc.Void(t.Context(), res.TransferID); err != nil {
							t.Fatalf("setup: Void: %v", err)
						}
					}
					if closed.from {
						h.closeAccount(from)
					}
					if closed.to {
						h.closeAccount(to)
					}
					before := legStates(t, h, res.TransferID)

					err = v.run(h, res, snaps)

					frozen := (closed.from && v.writesFrom) || (closed.to && v.writesTo)
					if frozen {
						if _, ok := errors.AsType[*account.AccountClosedError](err); !ok {
							t.Fatalf("error = %T (%v), want *account.AccountClosedError", err, err)
						}
						if after := legStates(t, h, res.TransferID); after != before {
							t.Errorf("a refused %s wrote the legs:\nbefore %s\n after %s", v.name, before, after)
						}
						return
					}
					if err != nil {
						t.Fatalf("%s error = %v, want nil: no account it writes is closed", v.name, err)
					}
					if _, gerr := h.svc.Get(t.Context(), res.TransferID); v.name == "Delete" {
						if _, ok := errors.AsType[*dberrors.NotFoundError](gerr); !ok {
							t.Errorf("Get after Delete error = %v, want NotFoundError", gerr)
						}
					} else if after := legStates(t, h, res.TransferID); after == before {
						t.Errorf("%s returned nil but wrote nothing: %s", v.name, after)
					}
				})
			}
		}
	}
}

// TestSetLegStatus_StatusMachine_Property checks the status rules of
// SetLegStatus (HIGH-02) for each shape, each pair of leg statuses the shape
// can have, each leg, and each status asked for.
//
// SetLegStatus writes the asked-for status on the one leg exactly when the
// status is cleared or uncleared, that leg is not reconciled and neither leg is
// void. Otherwise it is refused with the error of the first rule broken, in
// that order, and writes nothing. In no case does it change the number of void
// legs: it used to give one leg of a voided $0 pair a live status, which left
// the pair half void.
func TestSetLegStatus_StatusMachine_Property(t *testing.T) {
	t.Parallel()
	asked := []transaction.Status{
		transaction.StatusUncleared, transaction.StatusCleared,
		transaction.StatusReconciled, transaction.StatusVoid, "posted",
	}

	h := newHarness(t)
	for _, sc := range allShapes() {
		// This test closes no account, so the fixture pair of each shape serves
		// every case.
		from, to := sc.fromOf(h), sc.toOf(h)
		for _, fromStatus := range legStatuses(sc) {
			for _, toStatus := range legStatuses(sc) {
				// One transfer per starting state. SetLegStatus writes the status
				// column only, so after a call that succeeds, putting the old
				// status back gives the starting state again.
				res := h.createBetween(from, to, "40.00")
				// A void leg is made the way Void makes it: both legs at $0.
				// The half-void pairs are what SetLegStatus used to leave.
				if fromStatus == transaction.StatusVoid || toStatus == transaction.StatusVoid {
					if _, err := h.svc.Void(t.Context(), res.TransferID); err != nil {
						t.Fatalf("setup: Void: %v", err)
					}
				}
				h.forceLegStatus(res.From.Ledger, res.From.RowID, fromStatus)
				h.forceLegStatus(res.To.Ledger, res.To.RowID, toStatus)

				for _, side := range []string{"From", "To"} {
					target, targetStatus, other := res.From, fromStatus, res.To
					if side == "To" {
						target, targetStatus, other = res.To, toStatus, res.From
					}
					for _, want := range asked {
						name := fmt.Sprintf("%s/%s+%s/%s→%s", sc.name, fromStatus, toStatus, side, want)
						t.Run(name, func(t *testing.T) {
							before := getTransfer(t, h, res.TransferID)

							_, err := h.svc.SetLegStatus(t.Context(), target.RowID, want)

							after := getTransfer(t, h, res.TransferID)

							var wantErr string
							var isWantErr func(error) bool
							switch {
							case want != transaction.StatusCleared && want != transaction.StatusUncleared:
								wantErr, isWantErr = "*LegStatusError", isA[*LegStatusError]
							case targetStatus == transaction.StatusReconciled:
								wantErr, isWantErr = "*ReconciledLegError", isA[*ReconciledLegError]
							case fromStatus == transaction.StatusVoid || toStatus == transaction.StatusVoid:
								wantErr, isWantErr = "*VoidLegError", isA[*VoidLegError]
							}

							if voidLegs(after) != voidLegs(before) {
								t.Errorf("void legs: %d before, %d after", voidLegs(before), voidLegs(after))
							}
							if isWantErr != nil {
								if !isWantErr(err) {
									t.Fatalf("error = %T (%v), want %s", err, err, wantErr)
								}
								if render(after) != render(before) {
									t.Errorf("a refused SetLegStatus wrote the legs:\nbefore %s\n after %s", render(before), render(after))
								}
								return
							}
							if err != nil {
								t.Fatalf("error = %v, want nil", err)
							}
							if got := statusOf(t, after, target.RowID); got != want {
								t.Errorf("target leg status = %q, want %q", got, want)
							}
							if got, was := statusOf(t, after, other.RowID), statusOf(t, before, other.RowID); got != was {
								t.Errorf("other leg status = %q, want %q (unchanged)", got, was)
							}
						})
						h.forceLegStatus(target.Ledger, target.RowID, targetStatus)
					}
				}
			}
		}
	}
}

// legStatuses lists the statuses a leg of the shape can have. Only a bank↔bank
// transfer can be voided, so only its legs can be void.
func legStatuses(sc shapeCase) []transaction.Status {
	s := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared, transaction.StatusReconciled}
	if sc.wantKind == KindRegToReg {
		s = append(s, transaction.StatusVoid)
	}
	return s
}

// isA reports whether err is, or wraps, an error of type T.
func isA[T error](err error) bool {
	_, ok := errors.AsType[T](err)
	return ok
}

func voidLegs(tr *Transfer) int {
	n := 0
	for _, leg := range tr.Legs() {
		if leg.Status == transaction.StatusVoid {
			n++
		}
	}
	return n
}

func statusOf(t *testing.T, tr *Transfer, rowID types.ID) transaction.Status {
	t.Helper()
	for _, leg := range tr.Legs() {
		if leg.RowID == rowID {
			return leg.Status
		}
	}
	t.Fatalf("row %s is not a leg of transfer %s", rowID, tr.TransferID)
	return ""
}

// TestRestore_Property checks what Restore accepts (HIGH-02), for each state a
// bank↔bank transfer can be in, each kind of snapshot set, and each set of
// closed accounts.
//
// Restore writes the snapshots exactly when both legs are void, both accounts
// are open, and the snapshots are the two legs' pre-void values: two of them,
// on two different legs, non-zero, equal and opposite, each status cleared or
// uncleared. In every other case it is refused and writes nothing. It used to
// write over a live or a reconciled leg, or write the same row twice and leave
// the other leg void.
func TestRestore_Property(t *testing.T) {
	t.Parallel()
	type state struct {
		name  string
		setup func(h *harness, res *Result)
		void  bool // both legs void: the only state Restore accepts
	}
	states := []state{
		{name: "void", void: true, setup: func(h *harness, res *Result) {
			if _, err := h.svc.Void(h.t.Context(), res.TransferID); err != nil {
				h.t.Fatalf("setup: Void: %v", err)
			}
		}},
		{name: "live", setup: func(*harness, *Result) {}},
		{name: "cleared", setup: func(h *harness, res *Result) {
			h.forceLegStatus(res.From.Ledger, res.From.RowID, transaction.StatusCleared)
			h.forceLegStatus(res.To.Ledger, res.To.RowID, transaction.StatusCleared)
		}},
		{name: "reconciled leg", setup: func(h *harness, res *Result) {
			h.forceLegStatus(res.From.Ledger, res.From.RowID, transaction.StatusReconciled)
		}},
		{name: "half void", setup: func(h *harness, res *Result) {
			if _, err := h.svc.Void(h.t.Context(), res.TransferID); err != nil {
				h.t.Fatalf("setup: Void: %v", err)
			}
			h.forceLegStatus(res.From.Ledger, res.From.RowID, transaction.StatusCleared)
		}},
	}

	type snapshotSet struct {
		name  string
		make  func(genuine []RestoreLeg) []RestoreLeg
		valid bool
	}
	edit := func(genuine []RestoreLeg, f func(s []RestoreLeg)) []RestoreLeg {
		s := append([]RestoreLeg(nil), genuine...)
		f(s)
		return s
	}
	snapshotSets := []snapshotSet{
		{name: "genuine", valid: true, make: func(g []RestoreLeg) []RestoreLeg { return g }},
		{name: "cleared", valid: true, make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) {
				s[0].Status, s[1].Status = transaction.StatusCleared, transaction.StatusCleared
			})
		}},
		{name: "one", make: func(g []RestoreLeg) []RestoreLeg { return g[:1] }},
		{name: "three", make: func(g []RestoreLeg) []RestoreLeg { return append(edit(g, func([]RestoreLeg) {}), g[0]) }},
		{name: "same row twice", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[1].RowID = s[0].RowID })
		}},
		{name: "foreign row", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[1].RowID = types.NewID() })
		}},
		{name: "zero", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[0].Amount, s[1].Amount = types.ZeroMoney, types.ZeroMoney })
		}},
		{name: "not opposite", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[1].Amount = s[1].Amount.Add(types.MustNewMoney("0.01")) })
		}},
		{name: "void status", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[0].Status = transaction.StatusVoid })
		}},
		{name: "reconciled status", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[1].Status = transaction.StatusReconciled })
		}},
		{name: "invalid status", make: func(g []RestoreLeg) []RestoreLeg {
			return edit(g, func(s []RestoreLeg) { s[0].Status = "posted" })
		}},
	}
	closedSets := []string{"none", "from", "to"}

	h := newHarness(t)
	sc := allShapes()[0] // reg→reg: the only shape that can be voided
	n := 0
	for _, st := range states {
		for _, ss := range snapshotSets {
			for _, closed := range closedSets {
				n++
				t.Run(st.name+"/"+ss.name+"/closed="+closed, func(t *testing.T) {
					defer h.bind(t)()
					from, to := sc.freshPair(h, n)
					res := h.createBetween(from, to, "75.00")
					live, err := h.svc.Get(t.Context(), res.TransferID)
					if err != nil {
						t.Fatalf("Get: %v", err)
					}
					snaps := ss.make(restoreSnapshots(live))
					st.setup(h, res)
					switch closed {
					case "from":
						h.closeAccount(from)
					case "to":
						h.closeAccount(to)
					}
					before := legStates(t, h, res.TransferID)

					_, err = h.svc.Restore(t.Context(), res.TransferID, snaps)

					if !st.void || !ss.valid || closed != "none" {
						if err == nil {
							t.Fatal("Restore returned nil, want a refusal")
						}
						if after := legStates(t, h, res.TransferID); after != before {
							t.Errorf("a refused Restore wrote the legs:\nbefore %s\n after %s", before, after)
						}
						return
					}
					if err != nil {
						t.Fatalf("Restore error = %v, want nil", err)
					}
					got, err := h.svc.Get(t.Context(), res.TransferID)
					if err != nil {
						t.Fatalf("Get after Restore: %v", err)
					}
					for _, snap := range snaps {
						for _, leg := range got.Legs() {
							if leg.RowID != snap.RowID {
								continue
							}
							if !leg.Amount.Equal(snap.Amount) || leg.Status != snap.Status || nullableMemo(leg.Memo) != snap.Memo {
								t.Errorf("leg %s = (%s, %s, %q), want (%s, %s, %q)", leg.RowID,
									leg.Amount, leg.Status, leg.Memo, snap.Amount, snap.Status, snap.Memo.String)
							}
						}
					}
				})
			}
		}
	}
}

// TestCreate_StatusGuard_Property checks the status rule of Create in the four
// shapes: it writes both legs as cleared or uncleared (no status means
// uncleared). Void belongs to Void, and reconciled to a reconciliation; every
// other status is refused with *LegStatusError and writes nothing. Create used
// to accept reconciled, and a transfer written so could not be edited back,
// because the guards refuse a reconciled leg.
func TestCreate_StatusGuard_Property(t *testing.T) {
	t.Parallel()
	asked := []transaction.Status{
		"", transaction.StatusUncleared, transaction.StatusCleared,
		transaction.StatusReconciled, transaction.StatusVoid, "posted",
	}
	// written is the status both legs get, or "" when the call is refused.
	written := func(s transaction.Status) transaction.Status {
		switch s {
		case "", transaction.StatusUncleared:
			return transaction.StatusUncleared
		case transaction.StatusCleared:
			return transaction.StatusCleared
		}
		return ""
	}

	h := newHarness(t)
	for _, sc := range allShapes() {
		from, to := sc.fromOf(h), sc.toOf(h)
		for _, status := range asked {
			want := written(status)
			t.Run(fmt.Sprintf("%s/%q", sc.name, status), func(t *testing.T) {
				defer h.bind(t)()
				rowsBefore := h.rowsIn(from) + h.rowsIn(to)

				res, err := h.svc.Create(t.Context(), Spec{
					FromAccountID: from.ID, ToAccountID: to.ID, Date: testDate(),
					Amount: types.MustNewMoney("15.00"), Memo: "status", Status: status,
				})

				if want == "" {
					if !isA[*LegStatusError](err) {
						t.Fatalf("error = %T (%v), want *LegStatusError", err, err)
					}
					if rows := h.rowsIn(from) + h.rowsIn(to); rows != rowsBefore {
						t.Errorf("a refused Create wrote rows: %d before, %d after", rowsBefore, rows)
					}
					return
				}
				if err != nil {
					t.Fatalf("error = %v, want nil", err)
				}
				for _, leg := range getTransfer(t, h, res.TransferID).Legs() {
					if leg.Status != want {
						t.Errorf("leg %s status = %q, want %q", leg.RowID, leg.Status, want)
					}
				}
			})
		}
	}
}

// TestUpdate_LegStatus_Property checks that Update sets each leg's status on
// its own, for the four shapes, each pair of live leg statuses, and each pair
// of statuses asked for. Edit.FromStatus sets the From leg and Edit.ToStatus
// the To leg; an empty one keeps that leg's status. A status other than
// cleared or uncleared, on either side, is refused with *LegStatusError and
// writes nothing.
//
// Update used to take one status for the pair, so an edit wrote the From leg's
// status over the To leg: editing the memo of a transfer cleared on one side
// cleared or un-cleared the other side too.
func TestUpdate_LegStatus_Property(t *testing.T) {
	t.Parallel()
	live := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared}
	type ask struct{ from, to transaction.Status }
	var asks []ask
	for _, f := range []transaction.Status{"", transaction.StatusUncleared, transaction.StatusCleared} {
		for _, to := range []transaction.Status{"", transaction.StatusUncleared, transaction.StatusCleared} {
			asks = append(asks, ask{f, to})
		}
	}
	for _, bad := range []transaction.Status{transaction.StatusReconciled, transaction.StatusVoid, "posted"} {
		asks = append(asks, ask{bad, ""}, ask{"", bad})
	}
	valid := func(s transaction.Status) bool {
		return s == "" || s == transaction.StatusUncleared || s == transaction.StatusCleared
	}

	h := newHarness(t)
	for _, sc := range allShapes() {
		// This test closes no account, so the fixture pair of each shape serves
		// every case.
		from, to := sc.fromOf(h), sc.toOf(h)
		for _, fromStatus := range live {
			for _, toStatus := range live {
				// One transfer per starting state. After each call the parent
				// loop puts the starting statuses back.
				res := h.createBetween(from, to, "40.00")
				h.forceLegStatus(res.From.Ledger, res.From.RowID, fromStatus)
				h.forceLegStatus(res.To.Ledger, res.To.RowID, toStatus)

				for _, a := range asks {
					name := fmt.Sprintf("%s/%s+%s/ask %q+%q", sc.name, fromStatus, toStatus, a.from, a.to)
					t.Run(name, func(t *testing.T) {
						before := getTransfer(t, h, res.TransferID)

						_, err := h.svc.Update(t.Context(), res.TransferID, Edit{
							Date: testDate(), Amount: types.MustNewMoney("41.00"), Memo: "edited",
							FromStatus: a.from, ToStatus: a.to,
						})

						after := getTransfer(t, h, res.TransferID)
						if !valid(a.from) || !valid(a.to) {
							if !isA[*LegStatusError](err) {
								t.Fatalf("error = %T (%v), want *LegStatusError", err, err)
							}
							if render(after) != render(before) {
								t.Errorf("a refused Update wrote the legs:\nbefore %s\n after %s", render(before), render(after))
							}
							return
						}
						if err != nil {
							t.Fatalf("error = %v, want nil", err)
						}
						if got, want := after.From.Status, cmp.Or(a.from, fromStatus); got != want {
							t.Errorf("From leg status = %q, want %q", got, want)
						}
						if got, want := after.To.Status, cmp.Or(a.to, toStatus); got != want {
							t.Errorf("To leg status = %q, want %q", got, want)
						}
					})
					h.forceLegStatus(res.From.Ledger, res.From.RowID, fromStatus)
					h.forceLegStatus(res.To.Ledger, res.To.RowID, toStatus)
				}
			}
		}
	}
}

// TestDelete_UndoableWhenAllowed_Property checks that Delete accepts exactly
// the transfers that its undo can write back, for each pair of leg statuses
// that each shape can have. Delete refuses a reconciled leg
// (*ReconciledLegError) or a void leg (*VoidLegError) and writes nothing. It
// deletes every other transfer, and Recreate (the undo of DeleteTransferCommand)
// then gives it back as it was: the same rows, amounts, memos and statuses.
// Delete used to accept a void transfer, and Recreate then refused its $0 legs,
// so the undo failed.
func TestDelete_UndoableWhenAllowed_Property(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	for _, sc := range allShapes() {
		// This test closes no account, so the fixture pair of each shape serves
		// every case.
		from, to := sc.fromOf(h), sc.toOf(h)
		for _, fromStatus := range legStatuses(sc) {
			for _, toStatus := range legStatuses(sc) {
				t.Run(fmt.Sprintf("%s/%s+%s", sc.name, fromStatus, toStatus), func(t *testing.T) {
					defer h.bind(t)()
					voided := fromStatus == transaction.StatusVoid || toStatus == transaction.StatusVoid
					res := h.createBetween(from, to, "40.00")
					// A void leg is made the way Void makes it: both legs at $0.
					if voided {
						if _, err := h.svc.Void(t.Context(), res.TransferID); err != nil {
							t.Fatalf("setup: Void: %v", err)
						}
					}
					h.forceLegStatus(res.From.Ledger, res.From.RowID, fromStatus)
					h.forceLegStatus(res.To.Ledger, res.To.RowID, toStatus)
					before := getTransfer(t, h, res.TransferID)

					del, err := h.svc.Delete(t.Context(), res.TransferID)

					var wantErr string
					var isWantErr func(error) bool
					switch {
					case fromStatus == transaction.StatusReconciled || toStatus == transaction.StatusReconciled:
						wantErr, isWantErr = "*ReconciledLegError", isA[*ReconciledLegError]
					case voided:
						wantErr, isWantErr = "*VoidLegError", isA[*VoidLegError]
					}
					if isWantErr != nil {
						if !isWantErr(err) {
							t.Fatalf("error = %T (%v), want %s", err, err, wantErr)
						}
						if after := legStates(t, h, res.TransferID); after != render(before) {
							t.Errorf("a refused Delete wrote the legs:\nbefore %s\n after %s", render(before), after)
						}
						return
					}
					if err != nil {
						t.Fatalf("Delete error = %v, want nil", err)
					}
					if _, gerr := h.svc.Get(t.Context(), res.TransferID); !isA[*dberrors.NotFoundError](gerr) {
						t.Fatalf("Get after Delete error = %v, want NotFoundError", gerr)
					}

					if _, err := h.svc.Recreate(t.Context(), del.Before); err != nil {
						t.Fatalf("Recreate (the undo of Delete) error = %v, want nil", err)
					}
					if after := legStates(t, h, res.TransferID); after != render(before) {
						t.Errorf("Recreate did not give back the deleted transfer:\nbefore %s\n after %s", render(before), after)
					}
				})
			}
		}
	}
}

// rowsIn counts the rows of an account's own ledger.
func (h *harness) rowsIn(acct *account.Account) int {
	h.t.Helper()
	if LedgerFor(acct.Type) == LedgerInvestment {
		return h.invCount(acct.ID)
	}
	return h.regCount(acct.ID)
}
