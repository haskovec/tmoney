package tui

import (
	"context"
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
	"github.com/haskovec/tmoney/internal/wiring"
)

// withNewPayee returns the command that saves a row or a schedule with the
// payee that the user typed by name. The payee is found, or created when it is
// not on file, in the transaction of the write (undo.PrepareCommand), and set
// gives its ID to the row or the schedule that cmd writes. So a write that is
// refused (a date before the account's opening date, a closed account) leaves
// no new payee; before, the dialog created the payee first, in a transaction
// of its own.
//
// An empty name, or no payee service (an App that a test built without
// services), gives cmd as it is: the row has no payee.
//
// A nil cmd, or a nil set with a name to set, gives a command whose Execute
// returns an error, not a panic, and writes nothing.
func withNewPayee(database *db.DB, payees *payee.Service, name string, set func(types.ID), cmd undo.Joinable) undo.Command {
	if err := wiring.Check("withNewPayee", map[string]any{"command": cmd}); err != nil {
		return refusedSave{err: err}
	}
	if name == "" || payees == nil {
		return cmd
	}
	if err := wiring.Check("withNewPayee", map[string]any{"payee setter": set}); err != nil {
		return refusedSave{err: err}
	}
	return undo.NewPrepareCommand(database, func(ctx context.Context, tx db.Queryer) (undo.Joinable, error) {
		py, _, err := payees.InTx(tx).GetOrCreate(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("failed to create payee: %w", err)
		}
		set(py.ID)
		return cmd, nil
	})
}

// refusedSave is a save that withNewPayee cannot build. Its Execute and its
// Undo return err and write nothing, so the undo manager does not keep it.
type refusedSave struct{ err error }

func (r refusedSave) Execute(_ context.Context) error { return r.err }
func (r refusedSave) Undo(_ context.Context) error    { return r.err }
func (r refusedSave) Description() string             { return "Save" }
