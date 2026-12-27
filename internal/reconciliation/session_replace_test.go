package reconciliation

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/types"
)

// MED-12: an account has at most one session in progress. A start replaces
// the session in progress in the transaction that makes the new one, after
// each check, so a refused start keeps the session. A reopen (the undo of a
// finish) refuses while another session is in progress, and refuses an
// account that a start refuses. A refusal writes nothing.

// fileSession is a session as the file holds it.
type fileSession struct {
	ID        types.ID
	Status    SessionStatus
	Date      string
	Balance   string
	Completed bool
}

// sessionsOnFile gives every session of the account, sorted by ID, so that two
// reads of an unchanged table are equal.
func sessionsOnFile(t *testing.T, svc *Service, accountID types.ID) []fileSession {
	t.Helper()
	sessions, err := svc.reconRepo.ListByAccountID(t.Context(), accountID)
	if err != nil {
		t.Fatalf("ListByAccountID: %v", err)
	}
	rows := make([]fileSession, len(sessions))
	for i, s := range sessions {
		rows[i] = fileSession{
			ID:        s.ID,
			Status:    s.Status,
			Date:      s.StatementDate.String(),
			Balance:   s.StatementBalance.String(),
			Completed: s.CompletedAt.Valid,
		}
	}
	slices.SortFunc(rows, func(a, b fileSession) int { return strings.Compare(a.ID.String(), b.ID.String()) })
	return rows
}

// inProgressOnFile gives the IDs of the sessions in progress of the account.
func inProgressOnFile(t *testing.T, svc *Service, accountID types.ID) []types.ID {
	t.Helper()
	var ids []types.ID
	for _, s := range sessionsOnFile(t, svc, accountID) {
		if s.Status == SessionStatusInProgress {
			ids = append(ids, s.ID)
		}
	}
	return ids
}

// requireSameSessions fails when the sessions on file are not before.
func requireSameSessions(t *testing.T, step string, svc *Service, accountID types.ID, before []fileSession) {
	t.Helper()
	if after := sessionsOnFile(t, svc, accountID); !slices.Equal(after, before) {
		t.Fatalf("%s: the sessions changed:\nbefore %+v\nafter  %+v", step, before, after)
	}
}

// statusOf reads the status of a row.
func statusOf(t *testing.T, svc *Service, id types.ID) transaction.Status {
	t.Helper()
	txn, err := svc.txnRepo.GetByID(t.Context(), id)
	if err != nil {
		t.Fatalf("GetByID(%s): %v", id, err)
	}
	return txn.Status
}

// addClearedRow adds a cleared row to the account.
func addClearedRow(t *testing.T, txnSvc *transaction.Service, accountID types.ID, date types.Date, amount string) types.ID {
	t.Helper()
	txn := transaction.NewTransaction(accountID, date, types.MustNewMoney(amount))
	txn.SetStatus(transaction.StatusCleared)
	if err := txnSvc.Create(t.Context(), txn); err != nil {
		t.Fatalf("Create: %v", err)
	}
	return txn.ID
}

// TestStartReconciliation_RefusedStartKeepsTheSession starts a session and
// then a start that is refused. Before MED-12 the start deleted the session in
// progress before it checked the new one, and outside a transaction: a
// statement date of zero failed Session.Validate after the delete, and a
// statement balance that the column cannot hold failed the insert after the
// delete had committed. Each lost the session in progress.
func TestStartReconciliation_RefusedStartKeepsTheSession(t *testing.T) {
	svc, txnSvc, accountRepo := createTestReconciliationService(t)
	acct := createTestCheckingAccount(t, accountRepo, "Refusal Checking", "1000.00")
	addClearedRow(t, txnSvc, acct.ID, types.NewDate(2024, 1, 10), "-100.00")

	first, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("900.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}

	tests := []struct {
		name    string
		date    types.Date
		balance types.Money
		wantErr func(error) bool
	}{
		{
			name:    "statement date of zero",
			date:    types.Date{},
			balance: types.MustNewMoney("900.00"),
			wantErr: func(err error) bool { return errors.As(err, new(*types.ServiceValidationError)) },
		},
		{
			name:    "statement date in the future",
			date:    types.Today().AddDays(2),
			balance: types.MustNewMoney("900.00"),
			wantErr: func(err error) bool { return errors.As(err, new(*StatementDateFutureError)) },
		},
		{
			// DECIMAL(19, 4) holds 15 digits before the point.
			name:    "statement balance that the column cannot hold",
			date:    types.NewDate(2024, 2, 29),
			balance: types.MustNewMoney("10000000000000000.00"),
			wantErr: func(err error) bool { return err != nil },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := sessionsOnFile(t, svc, acct.ID)
			_, err := svc.StartReconciliation(t.Context(), acct.ID, tt.date, tt.balance)
			if !tt.wantErr(err) {
				t.Fatalf("StartReconciliation error = %v, want a refusal", err)
			}
			requireSameSessions(t, tt.name, svc, acct.ID, before)
			active, err := svc.GetActiveSession(t.Context(), acct.ID)
			if err != nil {
				t.Fatalf("GetActiveSession: %v", err)
			}
			if active == nil || active.ID != first.ID {
				t.Fatalf("active session = %v, want the first session %s", active, first.ID)
			}
		})
	}
}

// TestReopenSession_RefusedWhileAnotherSessionIsInProgress finishes a session,
// starts the next one and undoes the finish. Before MED-12 the reopen made a
// second session in progress for the account, and each read of the active
// session then gave one of the two.
func TestReopenSession_RefusedWhileAnotherSessionIsInProgress(t *testing.T) {
	svc, txnSvc, accountRepo := createTestReconciliationService(t)
	acct := createTestCheckingAccount(t, accountRepo, "Reopen Checking", "1000.00")
	row := addClearedRow(t, txnSvc, acct.ID, types.NewDate(2024, 1, 10), "-100.00")

	first, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.MustNewMoney("900.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}
	if err := svc.FinishReconciliation(t.Context(), acct.ID, []types.ID{row}, false); err != nil {
		t.Fatalf("FinishReconciliation: %v", err)
	}
	second, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 2, 29), types.MustNewMoney("900.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}

	before := sessionsOnFile(t, svc, acct.ID)
	prev := map[types.ID]transaction.Status{row: transaction.StatusCleared}
	for name, call := range map[string]func() error{
		"UndoFinish":    func() error { return svc.UndoFinish(t.Context(), first.ID, prev) },
		"ReopenSession": func() error { return svc.ReopenSession(t.Context(), first.ID) },
	} {
		err := call()
		var inProgress *SessionInProgressError
		if !errors.As(err, &inProgress) {
			t.Fatalf("%s error = %v, want SessionInProgressError", name, err)
		}
		if inProgress.SessionID != second.ID.String() || inProgress.AccountID != acct.ID.String() {
			t.Errorf("%s error names session %s of account %s, want session %s of account %s",
				name, inProgress.SessionID, inProgress.AccountID, second.ID, acct.ID)
		}
		requireSameSessions(t, name, svc, acct.ID, before)
		if got := statusOf(t, svc, row); got != transaction.StatusReconciled {
			t.Fatalf("%s: row status = %s, want reconciled (a refusal writes nothing)", name, got)
		}
	}

	// When the session in progress is cancelled, the undo works.
	if err := svc.CancelReconciliation(t.Context(), acct.ID); err != nil {
		t.Fatalf("CancelReconciliation: %v", err)
	}
	if err := svc.UndoFinish(t.Context(), first.ID, prev); err != nil {
		t.Fatalf("UndoFinish after the cancel: %v", err)
	}
	if got := inProgressOnFile(t, svc, acct.ID); !slices.Equal(got, []types.ID{first.ID}) {
		t.Fatalf("sessions in progress = %v, want only the reopened session %s", got, first.ID)
	}
	if got := statusOf(t, svc, row); got != transaction.StatusCleared {
		t.Fatalf("row status = %s, want cleared after the undo", got)
	}
}

// TestReopenSession_RefusedOnAnAccountThatStartRefuses finishes a session and
// then makes the account one that a start refuses. Before MED-12 the undo of
// the finish reopened the session there anyway, and it changed the status of
// the rows of a closed account. A session in progress on an investment
// account cannot be finished or cancelled from the reconcile view (HIGH-10).
func TestReopenSession_RefusedOnAnAccountThatStartRefuses(t *testing.T) {
	tests := []struct {
		name    string
		rows    []string
		change  func(acct *account.Account)
		wantErr func(error) bool
	}{
		{
			name:    "closed account",
			rows:    []string{"100.00", "-100.00"},
			change:  func(acct *account.Account) { acct.Close(types.NewDate(2024, 2, 15)) },
			wantErr: func(err error) bool { return errors.As(err, new(*account.AccountClosedError)) },
		},
		{
			name:    "account changed to an investment type",
			change:  func(acct *account.Account) { acct.Type = account.TypeInvestment },
			wantErr: func(err error) bool { return errors.As(err, new(*InvestmentAccountError)) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc, txnSvc, accountRepo := createTestReconciliationService(t)
			acct := createTestCheckingAccount(t, accountRepo, "Changed Checking", "0.00")
			var rows []types.ID
			prev := map[types.ID]transaction.Status{}
			for _, amount := range tt.rows {
				id := addClearedRow(t, txnSvc, acct.ID, types.NewDate(2024, 1, 10), amount)
				rows = append(rows, id)
				prev[id] = transaction.StatusCleared
			}
			session, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 1, 31), types.ZeroMoney)
			if err != nil {
				t.Fatalf("StartReconciliation: %v", err)
			}
			if err := svc.FinishReconciliation(t.Context(), acct.ID, rows, false); err != nil {
				t.Fatalf("FinishReconciliation: %v", err)
			}
			tt.change(acct)
			if err := accountRepo.Update(t.Context(), acct); err != nil {
				t.Fatalf("account Update: %v", err)
			}

			before := sessionsOnFile(t, svc, acct.ID)
			if err := svc.UndoFinish(t.Context(), session.ID, prev); !tt.wantErr(err) {
				t.Fatalf("UndoFinish error = %v, want a refusal", err)
			}
			requireSameSessions(t, "UndoFinish", svc, acct.ID, before)
			for _, id := range rows {
				if got := statusOf(t, svc, id); got != transaction.StatusReconciled {
					t.Fatalf("row status = %s, want reconciled (a refusal writes nothing)", got)
				}
			}
		})
	}
}

// addInProgressSession writes a session in progress with no check, as the
// reopen of a finish did before MED-12, so a file can hold two.
func addInProgressSession(t *testing.T, svc *Service, accountID types.ID, createdAt time.Time) *Session {
	t.Helper()
	s := NewSession(accountID, types.NewDate(2024, 1, 31), types.MustNewMoney("900.00"))
	s.CreatedAt = types.NewTimestamp(createdAt)
	s.UpdatedAt = s.CreatedAt
	if err := svc.reconRepo.Create(t.Context(), s); err != nil {
		t.Fatalf("Create session: %v", err)
	}
	return s
}

// TestStartAndCancel_ClearEverySessionInProgress gives a file with two
// sessions in progress for one account, which a reopen made before MED-12.
// The active session is the newest. A start leaves only its new session, and
// a cancel leaves none. Before MED-12 each removed one of the two.
func TestStartAndCancel_ClearEverySessionInProgress(t *testing.T) {
	svc, _, accountRepo := createTestReconciliationService(t)
	acct := createTestCheckingAccount(t, accountRepo, "Twice Checking", "1000.00")

	base := time.Date(2024, 2, 1, 12, 0, 0, 0, time.UTC)
	addInProgressSession(t, svc, acct.ID, base)
	newest := addInProgressSession(t, svc, acct.ID, base.Add(time.Hour))
	addInProgressSession(t, svc, acct.ID, base.Add(time.Minute))

	active, err := svc.GetActiveSession(t.Context(), acct.ID)
	if err != nil {
		t.Fatalf("GetActiveSession: %v", err)
	}
	if active == nil || active.ID != newest.ID {
		t.Fatalf("active session = %v, want the newest session %s", active, newest.ID)
	}

	started, err := svc.StartReconciliation(t.Context(), acct.ID, types.NewDate(2024, 2, 29), types.MustNewMoney("1000.00"))
	if err != nil {
		t.Fatalf("StartReconciliation: %v", err)
	}
	if got := inProgressOnFile(t, svc, acct.ID); !slices.Equal(got, []types.ID{started.ID}) {
		t.Fatalf("sessions in progress after the start = %v, want only %s", got, started.ID)
	}

	addInProgressSession(t, svc, acct.ID, base)
	if err := svc.CancelReconciliation(t.Context(), acct.ID); err != nil {
		t.Fatalf("CancelReconciliation: %v", err)
	}
	if got := inProgressOnFile(t, svc, acct.ID); len(got) != 0 {
		t.Fatalf("sessions in progress after the cancel = %v, want none", got)
	}
}

// TestFinishReconciliation_ClearsAnOlderSessionInProgress finishes the active
// session of a file with two sessions in progress, which a reopen made before
// MED-12. The finish completes the newest and removes the older one, so no
// session stays in progress, and the undo of the finish reopens the newest.
// Before the fix the older session stayed in progress, and it blocked that
// undo (SessionInProgressError).
func TestFinishReconciliation_ClearsAnOlderSessionInProgress(t *testing.T) {
	svc, txnSvc, accountRepo := createTestReconciliationService(t)
	acct := createTestCheckingAccount(t, accountRepo, "Legacy Checking", "1000.00")
	row := addClearedRow(t, txnSvc, acct.ID, types.NewDate(2024, 1, 10), "-100.00")

	base := time.Date(2024, 2, 1, 12, 0, 0, 0, time.UTC)
	addInProgressSession(t, svc, acct.ID, base)
	newest := addInProgressSession(t, svc, acct.ID, base.Add(time.Hour))

	done, err := svc.FinishReconciliationUndoable(t.Context(), acct.ID, []types.ID{row}, false)
	if err != nil {
		t.Fatalf("FinishReconciliationUndoable: %v", err)
	}
	if done.SessionID != newest.ID {
		t.Fatalf("finished session %s, want the newest session %s", done.SessionID, newest.ID)
	}
	if got := inProgressOnFile(t, svc, acct.ID); len(got) != 0 {
		t.Fatalf("sessions in progress after the finish = %v, want none", got)
	}

	if err := svc.UndoFinish(t.Context(), done.SessionID, done.PreviousStatuses); err != nil {
		t.Fatalf("UndoFinish: %v", err)
	}
	if got := inProgressOnFile(t, svc, acct.ID); !slices.Equal(got, []types.ID{newest.ID}) {
		t.Fatalf("sessions in progress after the undo = %v, want only %s", got, newest.ID)
	}
	if got := statusOf(t, svc, row); got != transaction.StatusCleared {
		t.Fatalf("row status = %s after the undo, want cleared", got)
	}
}

// lifecycleFinish is a finish that the model can undo: the session that it
// completed and the status that each row had before it.
type lifecycleFinish struct {
	sessionID types.ID
	prev      map[types.ID]transaction.Status
}

// TestSessionLifecycle_Property runs random starts (some of them refused),
// finishes, undos of a finish, cancels, and closes and reopens of the account.
// After each step the account has at most one session in progress, and it is
// the one that the model expects; a refused step changes no session and no
// row.
func TestSessionLifecycle_Property(t *testing.T) {
	seen := map[string]int{}
	for seed := range uint64(30) {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, 0x0d12))
			svc, txnSvc, accountRepo := createTestReconciliationService(t)
			acct := createTestCheckingAccount(t, accountRepo, "Lifecycle Checking", "500.00")
			var rows []types.ID
			for i := range 4 {
				rows = append(rows, addClearedRow(t, txnSvc, acct.ID, types.NewDate(2024, 1, 2+i), "-10.00"))
			}

			var (
				active   types.ID // the model's session in progress, or NilID
				finishes []lifecycleFinish
				closed   bool
			)
			snapshot := func() ([]fileSession, map[types.ID]transaction.Status) {
				st := map[types.ID]transaction.Status{}
				for _, id := range rows {
					st[id] = statusOf(t, svc, id)
				}
				return sessionsOnFile(t, svc, acct.ID), st
			}
			refused := func(step string, err error, wantErr func(error) bool, beforeS []fileSession, beforeR map[types.ID]transaction.Status) {
				t.Helper()
				if !wantErr(err) {
					t.Fatalf("%s: error = %v, want a refusal", step, err)
				}
				requireSameSessions(t, step, svc, acct.ID, beforeS)
				_, afterR := snapshot()
				for id, st := range beforeR {
					if afterR[id] != st {
						t.Fatalf("%s: row %s status %s -> %s, want no change", step, id, st, afterR[id])
					}
				}
			}
			isClosed := func(err error) bool { return errors.As(err, new(*account.AccountClosedError)) }

			for step := range 15 + rng.IntN(10) {
				name := fmt.Sprintf("step %d", step)
				beforeS, beforeR := snapshot()
				op := rng.IntN(13)
				if closed && rng.IntN(5) == 0 {
					op = 12 // a closed account is soon reopened, so most steps run on an open one
				}
				switch {
				case op < 4: // start
					date := types.NewDate(2024, 1, 31)
					balance := types.MustNewMoney(fmt.Sprintf("%d.00", 460+rng.IntN(41)))
					kind := "ok"
					switch rng.IntN(5) {
					case 0:
						date, kind = types.Date{}, "zero-date"
					case 1:
						balance, kind = types.MustNewMoney("10000000000000000.00"), "overflow"
					}
					if closed {
						kind = "closed"
					}
					s, err := svc.StartReconciliation(t.Context(), acct.ID, date, balance)
					name += " start:" + kind
					seen["start:"+kind]++
					if kind != "ok" {
						refused(name, err, func(err error) bool {
							if kind == "closed" {
								return isClosed(err)
							}
							return err != nil
						}, beforeS, beforeR)
						break
					}
					if err != nil {
						t.Fatalf("%s: %v", name, err)
					}
					active = s.ID
				case op < 7: // finish with force
					var ids []types.ID
					prev := map[types.ID]transaction.Status{}
					for _, id := range rows {
						if beforeR[id] != transaction.StatusReconciled && rng.IntN(2) == 0 {
							ids = append(ids, id)
							prev[id] = beforeR[id]
						}
					}
					err := svc.FinishReconciliation(t.Context(), acct.ID, ids, true)
					switch {
					case active == types.NilID:
						name += " finish:no-session"
						refused(name, err, func(err error) bool { return errors.As(err, new(*NoActiveError)) }, beforeS, beforeR)
					case closed:
						name += " finish:closed"
						refused(name, err, isClosed, beforeS, beforeR)
					default:
						name += " finish:ok"
						if err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						finishes = append(finishes, lifecycleFinish{sessionID: active, prev: prev})
						active = types.NilID
					}
					seen[name[strings.Index(name, "finish"):]]++
				case op < 10: // undo the last finish
					if len(finishes) == 0 {
						continue
					}
					last := finishes[len(finishes)-1]
					err := svc.UndoFinish(t.Context(), last.sessionID, last.prev)
					switch {
					case closed:
						name += " undo:closed"
						refused(name, err, isClosed, beforeS, beforeR)
					case active != types.NilID:
						name += " undo:in-progress"
						refused(name, err, func(err error) bool { return errors.As(err, new(*SessionInProgressError)) }, beforeS, beforeR)
					default:
						name += " undo:ok"
						if err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						finishes = finishes[:len(finishes)-1]
						active = last.sessionID
					}
					seen[name[strings.Index(name, "undo"):]]++
				case op < 12: // cancel
					err := svc.CancelReconciliation(t.Context(), acct.ID)
					if active == types.NilID {
						name += " cancel:no-session"
						refused(name, err, func(err error) bool { return errors.As(err, new(*NoActiveError)) }, beforeS, beforeR)
					} else {
						name += " cancel:ok"
						if err != nil {
							t.Fatalf("%s: %v", name, err)
						}
						active = types.NilID
					}
					seen[name[strings.Index(name, "cancel"):]]++
				default: // close or reopen the account (the rows need not sum to zero here)
					if closed {
						acct.Reopen()
					} else {
						acct.Close(types.NewDate(2024, 2, 1))
					}
					if err := accountRepo.Update(t.Context(), acct); err != nil {
						t.Fatalf("%s: account Update: %v", name, err)
					}
					closed = !closed
					name += " close/reopen"
				}

				got := inProgressOnFile(t, svc, acct.ID)
				var want []types.ID
				if active != types.NilID {
					want = append(want, active)
				}
				if !slices.Equal(got, want) {
					t.Fatalf("%s: sessions in progress = %v, want %v", name, got, want)
				}
			}
		})
	}

	t.Logf("outcomes: %v", seen)
	for _, kind := range []string{
		"start:ok", "start:zero-date", "start:overflow", "start:closed",
		"finish:ok", "finish:no-session", "finish:closed",
		"undo:ok", "undo:in-progress", "undo:closed",
		"cancel:ok", "cancel:no-session",
	} {
		if seen[kind] == 0 {
			t.Errorf("outcome %s never came up", kind)
		}
	}
}
