package undo_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/haskovec/tmoney/internal/account"
	"github.com/haskovec/tmoney/internal/transaction"
	"github.com/haskovec/tmoney/internal/transfer"
	"github.com/haskovec/tmoney/internal/types"
	"github.com/haskovec/tmoney/internal/undo"
)

// TestVoidTransferCommand_UndoRedo_Property builds a ledger of random
// transfers of the four shapes (bank↔bank, bank→investment,
// investment→bank, investment↔investment), each with a random amount and with
// a random memo and status on each leg, and voids each of them in turn through a Manager.
//
// Void refuses a transfer with an investment leg: the command must give a
// VoidNotSupportedError, write nothing and not land on the stack. A bank↔bank
// void is undone and redone a random number of times: each undo gives the
// ledger as it was, each redo gives the ledger as the void left it.
//
// HIGH-34: Execute appended the legs it voided to the command's snapshots and
// never cleared them, so a redo left four snapshots for two legs, and the next
// undo failed ("restore needs exactly 2 leg snapshots, got 4") with the
// transfer void.
func TestVoidTransferCommand_UndoRedo_Property(t *testing.T) {
	t.Parallel()
	seeds := uint64(12)
	if testing.Short() {
		seeds = 3
	}
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
			t.Parallel()
			runVoidTransferUndoRedo(t, seed)
		})
	}
}

func runVoidTransferUndoRedo(t *testing.T, seed uint64) {
	rng := rand.New(rand.NewPCG(seed, 0x766f6964))
	env := createScheduledTestEnv(t)

	bank := []*account.Account{
		createTestAccountOfType(t, env.accountRepo, "Checking", account.TypeChecking),
		createTestAccountOfType(t, env.accountRepo, "Savings", account.TypeSavings),
	}
	inv := []*account.Account{
		createTestAccountOfType(t, env.accountRepo, "Brokerage", account.TypeInvestment),
		createTestAccountOfType(t, env.accountRepo, "Retirement", account.TypeInvestment),
	}
	shapes := []struct {
		name     string
		from, to *account.Account
		voidable bool
	}{
		{"bank↔bank", bank[0], bank[1], true},
		{"bank→inv", bank[0], inv[0], false},
		{"inv→bank", inv[0], bank[1], false},
		{"inv↔inv", inv[0], inv[1], false},
	}
	statuses := []transaction.Status{transaction.StatusUncleared, transaction.StatusCleared}

	type seeded struct {
		id       types.ID
		shape    string
		voidable bool
	}
	var transfers []seeded
	for i := range 2 + rng.IntN(4) {
		// The first transfer is bank↔bank, so each seed has a void to undo.
		sh := shapes[0]
		if i > 0 {
			sh = shapes[rng.IntN(len(shapes))]
		}
		res, err := env.transferSvc.Create(t.Context(), transfer.Spec{
			FromAccountID: sh.from.ID,
			ToAccountID:   sh.to.ID,
			Date:          pastDate(),
			Amount:        randomOutflow(rng).Neg(),
		})
		if err != nil {
			t.Fatalf("setup: create %s transfer: %v", sh.name, err)
		}
		for _, leg := range []types.ID{res.From.RowID, res.To.RowID} {
			if _, err := env.transferSvc.SetLegStatus(t.Context(), leg, statuses[rng.IntN(len(statuses))]); err != nil {
				t.Fatalf("setup: set status of leg %s: %v", leg, err)
			}
			// Each leg has a memo of its own, or none: the legs of a linked
			// pair can differ, and the void replaces both.
			if rng.IntN(3) > 0 {
				setLegMemo(t, env, leg, fmt.Sprintf("memo %d of %s", i, leg))
			}
		}
		transfers = append(transfers, seeded{id: res.TransferID, shape: sh.name, voidable: sh.voidable})
	}

	for _, target := range transfers {
		voidUndoRedo(t, rng, env, target.id, target.shape, target.voidable)
	}
}

// setLegMemo writes the memo of one leg's row, in whichever ledger has it.
func setLegMemo(t *testing.T, env *scheduledTestEnv, rowID types.ID, memo string) {
	t.Helper()
	var written int64
	for _, table := range []string{"transactions", "investment_transactions"} {
		res, err := env.database.Conn().ExecContext(t.Context(),
			`UPDATE `+table+` SET memo = ? WHERE id = CAST(? AS UUID)`, memo, rowID.String())
		if err != nil {
			t.Fatalf("setup: set memo of leg %s in %s: %v", rowID, table, err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			t.Fatalf("setup: rows affected in %s: %v", table, err)
		}
		written += n
	}
	if written != 1 {
		t.Fatalf("setup: memo of leg %s written to %d rows, want 1", rowID, written)
	}
}

// voidUndoRedo voids one transfer through a Manager. A void that is refused
// must write nothing and not land on the stack. Any other void is undone and
// redone one to four times, and undone at the end, so the ledger is as it was
// for the next transfer.
func voidUndoRedo(t *testing.T, rng *rand.Rand, env *scheduledTestEnv, id types.ID, shape string, voidable bool) {
	t.Helper()
	before := ledgerTables(t, env.database)
	mgr := undo.NewManager()
	cmd := undo.NewVoidTransferCommand(env.transferSvc, id)

	if !voidable {
		err := mgr.Execute(t.Context(), cmd)
		if _, ok := errors.AsType[*transfer.VoidNotSupportedError](err); !ok {
			t.Fatalf("void of a %s transfer: err = %v, want a VoidNotSupportedError", shape, err)
		}
		assertLedgerTables(t, env.database, before, "after the refused void of a "+shape+" transfer")
		if mgr.CanUndo() {
			t.Fatalf("the refused void of a %s transfer is on the undo stack", shape)
		}
		return
	}

	if err := mgr.Execute(t.Context(), cmd); err != nil {
		t.Fatalf("void of a %s transfer: %v", shape, err)
	}
	voided, err := env.transferSvc.Get(t.Context(), id)
	if err != nil {
		t.Fatalf("Get after the void: %v", err)
	}
	for _, leg := range voided.Legs() {
		if leg.Status != transaction.StatusVoid || !leg.Amount.IsZero() || leg.Memo != transaction.VoidMemo {
			t.Fatalf("leg %s after the void: status %s, amount %s, memo %q; want void, 0 and %q",
				leg.RowID, leg.Status, leg.Amount, leg.Memo, transaction.VoidMemo)
		}
	}
	afterVoid := ledgerTables(t, env.database)

	cycles := 1 + rng.IntN(4)
	for cycle := range cycles {
		if _, err := mgr.Undo(t.Context()); err != nil {
			t.Fatalf("%s transfer: undo %d of %d: %v", shape, cycle+1, cycles, err)
		}
		assertLedgerTables(t, env.database, before, fmt.Sprintf("%s transfer: after undo %d", shape, cycle+1))
		if _, err := mgr.Redo(t.Context()); err != nil {
			t.Fatalf("%s transfer: redo %d of %d: %v", shape, cycle+1, cycles, err)
		}
		assertLedgerTables(t, env.database, afterVoid, fmt.Sprintf("%s transfer: after redo %d", shape, cycle+1))
	}
	if _, err := mgr.Undo(t.Context()); err != nil {
		t.Fatalf("%s transfer: last undo: %v", shape, err)
	}
	assertLedgerTables(t, env.database, before, shape+" transfer: after the last undo")
}
