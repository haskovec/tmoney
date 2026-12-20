package tui

import (
	"fmt"

	"github.com/haskovec/tmoney/internal/db"
	"github.com/haskovec/tmoney/internal/payee"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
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
func withNewPayee(database *db.DB, payees *payee.Service, name string, set func(types.ID), cmd undo.Joinable) undo.Command {
	if name == "" || payees == nil {
		return cmd
	}
	return undo.NewPrepareCommand(database, func(tx db.Queryer) (undo.Joinable, error) {
		py, _, err := payees.InTx(tx).GetOrCreate(name)
		if err != nil {
			return nil, fmt.Errorf("failed to create payee: %w", err)
		}
		set(py.ID)
		return cmd, nil
	})
}
